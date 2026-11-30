mod command_handlers;
pub(crate) mod favicon;
mod types;

pub use types::*;

use crate::drive::commands::ManagerCommand;
use crate::drive::local::LocalFileInfo;
use crate::drive::mounts::{Credentials, DriveConfig, Mount, not_uploaded, unregister_folder};
use crate::drive::sync_folder::{self, SYNC_FOLDER_ID};
use crate::EventBroadcaster;
use crate::inventory::InventoryDb;
use crate::tasks::TaskProgress;
use anyhow::{Context, Result};
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;
use std::{fs, thread};
use tokio::sync::{Mutex, RwLock, mpsc};

pub struct DriveManager {
    pub(super) drives: Arc<RwLock<HashMap<String, Arc<Mount>>>>,
    config_dir: PathBuf,
    /// Fylvo: drives that could not be started, tried again (`retry_unavailable`).
    unavailable: Mutex<HashMap<String, DriveConfig>>,
    /// Fylvo: one drive at a time is started again or removed.
    changing: Mutex<()>,
    pub(super) inventory: Arc<InventoryDb>,
    pub(super) command_tx: mpsc::UnboundedSender<ManagerCommand>,
    pub(super) command_rx: Arc<Mutex<Option<mpsc::UnboundedReceiver<ManagerCommand>>>>,
    pub(super) processor_handle: Arc<Mutex<Option<tokio::task::JoinHandle<()>>>>,
    pub(super) event_broadcaster: Arc<EventBroadcaster>,
}

impl DriveManager {
    /// Create a new DriveManager instance
    pub fn new(event_broadcaster: Arc<EventBroadcaster>) -> Result<Self> {
        let config_dir = Self::get_config_dir()?;

        // Ensure config directory exists
        if !config_dir.exists() {
            fs::create_dir_all(&config_dir)
                .context("Failed to create .fylvo config directory")?;
        }

        let (command_tx, command_rx) = mpsc::unbounded_channel();
        let inventory = Arc::new(InventoryDb::new().context("Failed to create inventory database")?);
        // Fylvo: on Linux the local state of synced files is read from the inventory.
        #[cfg(target_os = "linux")]
        crate::drive::local_linux::set_inventory(inventory.clone());

        Ok(Self {
            config_dir,
            unavailable: Mutex::new(HashMap::new()),
            changing: Mutex::new(()),
            drives: Arc::new(RwLock::new(HashMap::new())),
            inventory,
            command_tx,
            command_rx: Arc::new(Mutex::new(Some(command_rx))),
            processor_handle: Arc::new(Mutex::new(None)),
            event_broadcaster: event_broadcaster,
        })
    }

    pub fn get_inventory(&self) -> Arc<InventoryDb> {
        self.inventory.clone()
    }

    /// Get the .fylvo config directory path
    fn get_config_dir() -> Result<PathBuf> {
        let home_dir = dirs::home_dir().context("Failed to get user home directory")?;
        Ok(home_dir.join(crate::DATA_DIR))
    }

    /// Get the config file path
    fn get_config_file(&self) -> PathBuf {
        self.config_dir.join("drives.json")
    }

    /// Load drive configurations from disk
    pub async fn load(self: &Arc<Self>) -> Result<()> {
        let config_file = self.get_config_file();

        if !config_file.exists() {
            tracing::info!(target: "drive", "No existing drive config found, starting fresh");
            self.event_broadcaster.no_drive();
            return Ok(());
        }

        tracing::debug!(target: "drive", path = %config_file.display(), "Loading drive configurations");

        let content =
            fs::read_to_string(&config_file).context("Failed to read drive config file")?;

        let state: DriveState =
            serde_json::from_str(&content).context("Failed to parse drive config")?;

        {
            let mut waiting = self.unavailable.lock().await;
            waiting.extend(state.drives.into_iter().map(|config| (config.id.clone(), config)));
        }
        let _ = self.inventory.delete_expired_upload_sessions();
        self.retry_unavailable(true).await;
        if self.unavailable.lock().await.is_empty() && self.drives.read().await.is_empty() {
            self.event_broadcaster.no_drive();
        }

        let manager = Arc::downgrade(self);
        tokio::spawn(async move {
            loop {
                tokio::time::sleep(Duration::from_secs(30)).await;
                let Some(manager) = manager.upgrade() else { return };
                manager.retry_unavailable(false).await;
            }
        });
        Ok(())
    }

    /// Fylvo: start the drives that could not be started. A sync folder only if it is the one it
    /// was before: another one at its path (the disk is not mounted yet, a copy was put there) is
    /// never synced by itself. Older versions did not note which one it is (see
    /// `recognise_sync_folder`).
    async fn retry_unavailable(&self, at_start: bool) {
        let waiting: Vec<DriveConfig> = self.unavailable.lock().await.values().cloned().collect();
        let mut noted = false;
        for mut config in waiting {
            let _changing = self.changing.lock().await;
            if !self.unavailable.lock().await.contains_key(&config.id) {
                continue; // removed meanwhile
            }
            if let Some(known) = self.recognise_sync_folder(&config) {
                config = known;
                self.unavailable.lock().await.insert(config.id.clone(), config.clone());
                noted = true;
            }
            if !at_start && !same_sync_folder(&config) {
                continue;
            }
            match self.start_drive(config.clone()).await {
                Ok(_) => {
                    self.unavailable.lock().await.remove(&config.id);
                }
                Err(e) => {
                    tracing::warn!(target: "drive", drive_id = %config.id, error = ?e, "Drive unavailable");
                    if at_start {
                        crate::utils::toast::send_warning_toast(
                            &t!("driveLoadFailed"),
                            &t!("driveWillRetry", "name" => config.name),
                        );
                    }
                }
            }
        }
        if noted {
            if let Err(e) = self.persist().await {
                tracing::warn!(target: "drive", error = ?e, "Failed to persist the drives");
            }
        }
    }

    /// Fylvo: the configuration with the folder that is at the sync path noted, if what the drive
    /// knows tells that it is its own. Only when none is noted, or just another file system
    /// number. (In this order: another folder may come to the path meanwhile.)
    fn recognise_sync_folder(&self, config: &DriveConfig) -> Option<DriveConfig> {
        let renumbered = match config.sync_folder_id() {
            Some(id) if !sync_folder::is_renumbered(&config.sync_path, id) => return None,
            id => id.is_some(),
        };
        let mut known = config.clone();
        known.extra.remove(SYNC_FOLDER_ID);
        remember_sync_folder(&mut known);
        // (None: no folder is there, or a virtual drive.)
        known.sync_folder_id()?;
        let own = match self.holds_known_files(config) {
            Ok(Some(own)) => own,
            // Nothing can count as deleted, and the server lets nothing be overwritten.
            Ok(None) => !renumbered,
            Err(_) => false,
        };
        (own && same_sync_folder(&known)).then_some(known)
    }

    /// Fylvo: whether the sync folder holds the very files the drive synced there (not copies of
    /// them). On Linux most of those looked at still have the inode, size and write time they
    /// were synced with: single inodes can be the same on two disks. (Folders have only an inode.
    /// They count where the drive knows no file.) On Windows a copy is no placeholder.
    /// `None`: the drive knows nothing.
    fn holds_known_files(&self, config: &DriveConfig) -> Result<Option<bool>> {
        const LOOK_AT: i64 = 1000;
        let mut rows = self.inventory.some_paths(&config.id, LOOK_AT)?;
        rows.retain(|(path, _)| Path::new(path) != config.sync_path);
        if rows.is_empty() {
            return Ok(None);
        }
        if cfg!(not(windows)) {
            let only_folders = rows.iter().all(|(_, is_folder)| *is_folder);
            rows.retain(|(_, is_folder)| *is_folder == only_folders);
        }
        let same = rows.iter().filter(|(path, _)| {
            LocalFileInfo::from_path(Path::new(path))
                .is_ok_and(|info| info.is_placeholder() && (cfg!(windows) || info.in_sync()))
        });
        Ok(Some(same.count() > if cfg!(windows) { 0 } else { rows.len() / 2 }))
    }

    /// Fylvo: the drives that could not be started. One that just started can be in both lists.
    async fn not_started(&self) -> Vec<DriveConfig> {
        let waiting: Vec<DriveConfig> = self.unavailable.lock().await.values().cloned().collect();
        let drives = self.drives.read().await;
        waiting.into_iter().filter(|config| !drives.contains_key(&config.id)).collect()
    }

    /// Persist drive configurations to disk
    pub async fn persist(&self) -> Result<()> {
        let config_file = self.get_config_file();
        let waiting = self.unavailable.lock().await;
        let write_guard = self.drives.write().await;
        let not_started = waiting.values().filter(|config| !write_guard.contains_key(&config.id));

        tracing::debug!(target: "drive", path = %config_file.display(), count = write_guard.len(), "Persisting drive configurations");

        let mut new_state = DriveState { drives: not_started.cloned().collect() };

        // Update drive states from underlying mounts
        for (_, mount) in write_guard.iter() {
            let config = mount.get_config().await;
            new_state.drives.push(config);
        }

        let content =
            serde_json::to_string_pretty(&new_state).context("Failed to serialize drive state")?;
        // Fylvo: in one step (temp file + rename), so a stop in the middle keeps the old file.
        let tmp_file = config_file.with_extension("json.tmp");
        fs::write(&tmp_file, content).context("Failed to write drive config file")?;
        fs::rename(&tmp_file, &config_file).context("Failed to write drive config file")?;

        tracing::info!(target: "drive", count = new_state.drives.len(), "Persisted drive(s) to config");

        Ok(())
    }

    /// Register a callback to be invoked when status UI changes
    /// This is a dummy implementation that calls the callback every 30 seconds
    pub fn register_on_status_ui_changed<F>(&self, fnc: F) -> Result<()>
    where
        F: Fn() + Send + 'static,
    {
        thread::spawn(move || {
            loop {
                thread::sleep(Duration::from_secs(30));
                tracing::trace!(target: "drive::manager", "Register_on_status_ui_changed: Invoking status UI changed callback");
                fnc();
            }
        });
        Ok(())
    }

    /// Add a new drive
    pub async fn add_drive(&self, mut config: DriveConfig) -> Result<String> {
        remember_sync_folder(&mut config);
        self.start_drive(config).await
    }

    async fn start_drive(&self, mut config: DriveConfig) -> Result<String> {
        // Fylvo: a missing folder would count as everything deleted, another one as changed.
        anyhow::ensure!(same_sync_folder(&config), "{}", t!("syncFolderUnavailable"));
        // Fetch favicon if icon_path is not set or doesn't exist
        if config.icon_path.is_none()
            || !config
                .icon_path
                .as_ref()
                .map(|p| std::path::Path::new(p).exists())
                .unwrap_or(false)
        {
            match favicon::fetch_and_save_favicon(&config.instance_url).await {
                Ok(result) => {
                    tracing::info!(target: "drive", ico_path = %result.ico_path, raw_path = %result.raw_path, "Favicon fetched successfully");
                    config.icon_path = Some(result.ico_path);
                    config.raw_icon_path = Some(result.raw_path);
                }
                Err(e) => {
                    tracing::warn!(target: "drive", error = %e, "Failed to fetch favicon, continuing without icon");
                }
            }
        }

        let mut write_guard = self.drives.write().await;
        // Again: the icon may have taken a while.
        anyhow::ensure!(same_sync_folder(&config), "{}", t!("syncFolderUnavailable"));
        let mut mount = Mount::new(
            config.clone(),
            self.inventory.clone(),
            self.command_tx.clone(),
        )
        .await;
        if let Err(e) = mount.start().await {
            tracing::error!(target: "drive", error = ?e, "Failed to start drive");
            mount.shutdown().await;
            mount.task_queue.shutdown().await;
            return Err(e).context("Failed to start drive");
        }

        if let Err(err) = mount.task_queue.resume_incomplete_tasks().await {
            tracing::warn!(target: "drive", drive_id = %mount.id, error = %err, "Failed to resume pending tasks");
        }
        let mount_arc = Arc::new(mount);
        mount_arc.spawn_command_processor(mount_arc.clone()).await;
        // Fylvo: a virtual drive follows server events itself (`vfs`).
        if !mount_arc.is_virtual() {
            mount_arc
                .spawn_remote_event_processor(mount_arc.clone())
                .await;
        }
        mount_arc.spawn_props_refresh_task().await;
        mount_arc.spawn_drive_letter_task().await;
        let id = mount_arc.id.clone();
        write_guard.insert(id.clone(), mount_arc);
        Ok(id)
    }

    // Search drive by child file path.
    // Child path can be up to the sync root path.
    pub async fn search_drive_by_child_path(&self, path: &str) -> Option<Arc<Mount>> {
        let read_guard = self.drives.read().await;

        // Fylvo (Linux): a virtual drive is matched by its path only; `canonicalize` would
        // enter the mount and wait for the server.
        #[cfg(target_os = "linux")]
        for mount in read_guard.values() {
            if let Some(vfs) = &mount.vfs {
                if vfs.relative(Path::new(path)).is_some() {
                    return Some(mount.clone());
                }
            }
        }

        // Convert the input path to an absolute PathBuf for comparison
        let target_path = PathBuf::from(path);
        let target_path = match target_path.canonicalize() {
            Ok(p) => p,
            Err(_) => {
                // If canonicalize fails (e.g., path doesn't exist), try to work with the original path
                target_path
            }
        };

        // Iterate through all drives and check if the target path is under their sync root
        for (_, mount) in read_guard.iter() {
            let sync_path = mount.get_sync_path().await;

            // Normalize the sync path
            let sync_path = match sync_path.canonicalize() {
                Ok(p) => p,
                Err(_) => sync_path,
            };

            // Check if target_path starts with sync_path (is a child of sync_path)
            if target_path.starts_with(&sync_path) {
                return Some(mount.clone());
            }
        }

        None
    }

    /// Remove a drive by ID
    ///
    /// This will:
    /// 1. Wait for its uploads. If files did not reach the server, they are returned and nothing
    ///    is removed. With `force` (the user's answer to that) it does not wait or ask.
    /// 2. Stop and delete the mount (unregister sync root, cleanup inventory)
    /// 3. Remove the drive from the manager's drive map
    ///
    /// Note: The caller is responsible for calling `persist()` after this to save the config.
    pub async fn remove_drive(&self, id: &str, force: bool) -> Result<Vec<String>> {
        // Fylvo: counted for the updater until the drive is cleaned up (activity.rs).
        let _busy = crate::activity::enter().await;
        // Not under the lock: the user may remove the drive without waiting any longer.
        let waited = match self.get_drive(id).await.filter(|_| !force) {
            Some(mount) => mount.finish_uploads().await,
            None => Ok(Vec::new()),
        };

        let _changing = self.changing.lock().await;
        // Under it: while the drive is removed that way, there is nothing to ask about.
        if self.get_drive(id).await.is_some() {
            let open = waited?;
            if !open.is_empty() {
                return Ok(open);
            }
        }
        let not_started = self.not_started().await.into_iter().find(|config| config.id == id);
        if let Some(config) = not_started {
            let open = self.clean_up_unavailable(&config, force)?;
            if !open.is_empty() {
                return Ok(open);
            }
            self.unavailable.lock().await.remove(id);
        } else if let Some(mount) = self.get_drive(id).await {
            #[cfg(target_os = "linux")]
            if let Some(vfs) = &mount.vfs {
                self.save_unsent(&mount, vfs, force).await?;
            }
            let removed = mount.delete(force).await.context("Failed to delete mount");
            // Stopped half way: started again like any drive that could not be started.
            if removed.is_err() {
                let config = mount.get_config().await;
                self.unavailable.lock().await.insert(id.to_string(), config);
            }
            self.drives.write().await.remove(id);
            removed?;
        } else {
            return Ok(Vec::new());
        }

        // Broadcast no_drive event if no drives remain
        if self.unavailable.lock().await.is_empty() && self.drives.read().await.is_empty() {
            self.event_broadcaster.no_drive();
        }

        tracing::info!(target: "drive::manager", drive_id = %id, "Drive removed successfully");

        Ok(Vec::new())
    }

    /// Fylvo: what `Mount::delete` does, for a drive that is not started. Returns the files that
    /// did not reach the server, then nothing is cleaned up (unless `force`).
    fn clean_up_unavailable(&self, config: &DriveConfig, force: bool) -> Result<Vec<String>> {
        #[cfg(target_os = "linux")]
        if config.mode == crate::DriveMode::Drive {
            let drive = crate::vfs::UnmountedDrive::open(crate::vfs::data_dir(&config.id))
                .and_then(|drive| drive.map(|drive| Ok((drive.unsent()?, drive))).transpose());
            match drive {
                Ok(None) => {}
                Ok(Some((unsent, drive))) => {
                    if !unsent.is_empty() {
                        if !force {
                            return Ok(unsent);
                        }
                        let target = unsent_folder(&config.name);
                        let saved = drive.export_unsent(&target, true)?;
                        tell_unsent_saved(saved, &target);
                    }
                    drive.delete_data(&config.sync_path);
                }
                // Not readable: its folder stays as it is.
                Err(e) if force => {
                    tracing::error!(target: "drive::manager", drive_id = %config.id, error = ?e, "The store of the removed drive stays");
                }
                Err(e) => return Err(e),
            }
        }
        if !force && config.mode == crate::DriveMode::Sync {
            let open = not_uploaded(&self.inventory, &config.id)?;
            if !open.is_empty() {
                return Ok(open);
            }
        }
        unregister_folder(config, force)?;
        self.inventory.nuke_drive(&config.id)?;
        Ok(Vec::new())
    }

    /// Fylvo (Linux): a virtual drive keeps the changes that never reached the server. It stays
    /// registered until they are saved; if that fails, removing can be tried again.
    #[cfg(target_os = "linux")]
    async fn save_unsent(&self, mount: &Mount, vfs: &crate::vfs::VirtualDrive, force: bool) -> Result<()> {
        // While still mounted: complete changed files (fails offline, nothing removed).
        if let Err(e) = vfs.prepare_removal().await {
            if !force {
                return Err(e);
            }
            tracing::warn!(target: "drive::manager", error = %e, "Saving changed files as far as they are here");
        }
        // Unmount (no write after this), let running uploads finish, then save the rest.
        vfs.stop();
        vfs.wait_idle().await;
        if vfs.unsent_count()? > 0 {
            let target = unsent_folder(&mount.get_config().await.name);
            let saved = vfs.export_unsent(&target, force).map_err(|e| {
                tracing::error!(target: "drive::manager", error = %e, "Failed to save changes not uploaded");
                anyhow::anyhow!(
                    "the changes not uploaded yet could not be saved ({e}); the drive is unmounted until the app starts again"
                )
            })?;
            tell_unsent_saved(saved, &target);
        }
        Ok(())
    }

    /// Fylvo: whether `path` lies inside the folder of a drive or contains one (a new drive
    /// there would sync or mount into another). Compared by path components only.
    pub async fn path_overlaps(&self, path: &Path) -> bool {
        // Also through a symlinked folder: the nearest existing folder is resolved.
        let resolved = resolve_existing(path);
        if self
            .not_started()
            .await
            .iter()
            .any(|other| paths_overlap(&resolved, &resolve_existing(&other.sync_path)))
        {
            return true;
        }
        let drives = self.drives.read().await;
        for mount in drives.values() {
            let other = mount.get_sync_path().await;
            // A sync folder is resolved too; a mounted drive never (that would enter it).
            let other_resolved = if mount.is_virtual() { other.clone() } else { resolve_existing(&other) };
            if [&other, &other_resolved].iter().any(|o| paths_overlap(path, o) || paths_overlap(&resolved, o)) {
                return true;
            }
        }
        false
    }

    /// Fylvo (Linux): keep a folder or file of a virtual drive on this computer ("always
    /// offline"), or stop that and free its space.
    #[cfg(target_os = "linux")]
    pub async fn set_pinned(&self, path: &Path, pinned: bool) -> Result<()> {
        let drives = self.drives.read().await;
        for mount in drives.values() {
            let Some(vfs) = &mount.vfs else { continue };
            let Some(relative) = vfs.relative(path) else { continue };
            return if pinned { vfs.pin(&relative) } else { vfs.unpin(&relative) };
        }
        anyhow::bail!("{} is not in a Fylvo drive", path.display())
    }

    /// Fylvo (Linux): drop the cached content of a virtual drive.
    #[cfg(target_os = "linux")]
    pub async fn free_drive_space(&self, id: &str) -> Result<()> {
        let mount = self.get_drive(id).await.context("no such drive")?;
        mount.vfs.as_ref().context("not a virtual drive")?.free_space(None);
        Ok(())
    }

    /// Fylvo (Linux): stop keeping a pinned folder (relative path) of a virtual drive.
    #[cfg(target_os = "linux")]
    pub async fn unpin_drive_path(&self, id: &str, relative: &str) -> Result<()> {
        let mount = self.get_drive(id).await.context("no such drive")?;
        mount.vfs.as_ref().context("not a virtual drive")?.unpin(relative)
    }

    /// Get a drive by ID
    pub async fn get_drive(&self, id: &str) -> Option<Arc<Mount>> {
        let read_guard = self.drives.read().await;
        read_guard.get(id).cloned()
    }

    /// Fylvo: all mounted drives (`list_drives` below is an empty stub of the original).
    pub async fn mounts(&self) -> Vec<Arc<Mount>> {
        self.drives.read().await.values().cloned().collect()
    }

    /// List all drives
    pub async fn list_drives(&self) -> Vec<DriveConfig> {
        // let read_guard = self.drives.read().await;
        // read_guard
        //     .values()
        //     .map(|mount| mount.get_config())
        //     .collect()
        Vec::new()
    }

    /// Update drive configuration
    pub async fn update_drive(&self, _id: &str, _config: DriveConfig) -> Result<()> {
        // let mut write_guard = self.drives.write().await;
        // if write_guard.contains_key(id) {
        //     // write_guard.insert(id.to_string(), Mount::new(config.clone()));
        //     Ok(())
        // } else {
        //     anyhow::bail!("Drive not found: {}", id)
        // }
        Err(anyhow::anyhow!("Not implemented"))
    }

    /// Update drive credentials for reauthorization.
    ///
    /// This updates the name, instance_url, and credentials for an existing drive.
    /// It also clears and re-fetches the site icon.
    ///
    /// # Arguments
    /// * `id` - The drive ID to update
    /// * `name` - New drive name
    /// * `instance_url` - New instance URL
    /// * `credentials` - New credentials
    /// * `user_id` - The user ID from the new authorization (must match original)
    ///
    /// # Errors
    /// Returns an error if:
    /// - Drive is not found
    /// - The user_id doesn't match the original drive's user_id
    pub async fn update_drive_credentials(
        &self,
        id: &str,
        name: String,
        instance_url: String,
        credentials: Credentials,
        user_id: &str,
    ) -> Result<()> {
        let read_guard = self.drives.read().await;
        let mount = read_guard
            .get(id)
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;

        // Check if user_id matches
        {
            let config = mount.config.read().await;
            if config.user_id != user_id {
                return Err(anyhow::anyhow!(t!("userIdMismatch")));
            }
        }

        // Update the config
        let mut config = mount.config.write().await;

        // Clear old icon files if they exist
        if let Some(ref ico_path) = config.icon_path {
            if std::path::Path::new(ico_path).exists() {
                if let Err(e) = std::fs::remove_file(ico_path) {
                    tracing::warn!(target: "drive::manager", drive_id = %id, error = %e, "Failed to remove old ICO file");
                }
            }
        }
        if let Some(ref raw_path) = config.raw_icon_path {
            if std::path::Path::new(raw_path).exists() {
                if let Err(e) = std::fs::remove_file(raw_path) {
                    tracing::warn!(target: "drive::manager", drive_id = %id, error = %e, "Failed to remove old raw icon file");
                }
            }
        }

        // Update fields
        config.name = name;
        config.instance_url = instance_url.clone();
        config.credentials = credentials.clone();

        // Clear icon paths - will be re-fetched
        config.icon_path = None;
        config.raw_icon_path = None;

        // Fetch new favicon
        match favicon::fetch_and_save_favicon(&instance_url).await {
            Ok(result) => {
                tracing::info!(target: "drive::manager", drive_id = %id, ico_path = %result.ico_path, raw_path = %result.raw_path, "Favicon re-fetched successfully");
                config.icon_path = Some(result.ico_path);
                config.raw_icon_path = Some(result.raw_path);
            }
            Err(e) => {
                tracing::warn!(target: "drive::manager", drive_id = %id, error = %e, "Failed to re-fetch favicon, continuing without icon");
            }
        }

        drop(config);

        // Update the client's tokens
        mount
            .cr_client
            .set_tokens_with_expiry(&cloudreve_api::models::user::Token {
                access_token: credentials.access_token.clone().unwrap_or_default(),
                refresh_token: credentials.refresh_token.clone(),
                access_expires: credentials.access_expires.clone().unwrap_or_default(),
                refresh_expires: credentials.refresh_expires.clone(),
            })
            .await?;

        // Clear the credential expired flag since we got new credentials
        mount.set_credential_expired(false).await;

        if !mount.is_virtual() {
            use crate::drive::{commands::MountCommand, sync::SyncMode};
            let root = mount.get_sync_path().await;
            crate::tasks::upload::reset_upload_failures(&root, false);
            let _ = mount.command_tx.send(MountCommand::Sync {
                local_paths: vec![root],
                mode: SyncMode::FullHierarchy,
                user_initiated: false,
            });
        }

        tracing::info!(target: "drive::manager", drive_id = %id, "Drive credentials updated successfully");

        Ok(())
    }

    /// Get the ignore patterns for a drive
    pub async fn get_ignore_patterns(&self, id: &str) -> Result<Vec<String>> {
        let read_guard = self.drives.read().await;
        let mount = read_guard
            .get(id)
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;
        let config = mount.config.read().await;
        Ok(config.ignore_patterns.clone())
    }

    /// Update the ignore patterns for a drive.
    ///
    /// Validates patterns, updates the config, and rebuilds the `IgnoreMatcher`.
    pub async fn update_ignore_patterns(&self, id: &str, patterns: Vec<String>) -> Result<()> {
        let read_guard = self.drives.read().await;
        let mount = read_guard
            .get(id)
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;
        mount.update_ignore_patterns(patterns).await
    }

    /// Fylvo: the user's answer to a held mass deletion.
    pub async fn resolve_held_deletion(
        &self,
        id: &str,
        side: crate::drive::guard::DeletionSide,
        version: u64,
        confirm: bool,
    ) -> Result<()> {
        let mount = self
            .get_drive(id)
            .await
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;
        mount.resolve_held_deletion(side, version, confirm).await
    }

    /// Fylvo: switch a drive's letter on (with `letter` or the first free one) or off.
    pub async fn set_drive_letter(
        &self,
        id: &str,
        enabled: bool,
        letter: Option<char>,
    ) -> Result<crate::drive::drive_letter::LetterState> {
        let mount = self
            .get_drive(id)
            .await
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;
        let state = mount.set_drive_letter(enabled, letter).await?;
        self.persist().await?;
        Ok(state)
    }

    /// Fylvo: letters the drive may use for its drive letter.
    pub async fn free_drive_letters(&self, id: &str) -> Result<Vec<char>> {
        let mount = self
            .get_drive(id)
            .await
            .ok_or_else(|| anyhow::anyhow!("Drive not found: {}", id))?;
        Ok(mount.free_drive_letters().await)
    }

    /// Enable/disable a drive
    pub async fn set_drive_enabled(&self, _id: &str, _enabled: bool) -> Result<()> {
        Err(anyhow::anyhow!("Not implemented"))
    }

    /// Placeholder: Start syncing a drive
    pub async fn start_sync(&self, _id: &str) -> Result<()> {
        Err(anyhow::anyhow!("Not implemented"))
    }

    /// Placeholder: Stop syncing a drive
    pub async fn stop_sync(&self, _id: &str) -> Result<()> {
        Err(anyhow::anyhow!("Not implemented"))
    }

    /// Placeholder: Get sync status for a drive
    pub async fn get_sync_status(&self, id: &str) -> Result<serde_json::Value> {
        // TODO: Implement actual status retrieval
        tracing::debug!(target: "drive::sync", drive_id = %id, "Getting sync status");
        Ok(serde_json::json!({
            "drive_id": id,
            "status": "idle",
            "last_sync": null,
            "files_synced": 0,
        }))
    }

    /// Get a summary of the current status including all drives and recent tasks.
    ///
    /// # Arguments
    /// * `drive_id` - Optional drive ID to filter tasks. If None, returns tasks from all drives.
    ///                Note: drives list always returns all drives regardless of this filter.
    pub async fn get_status_summary(&self, drive_id: Option<&str>) -> Result<StatusSummary> {
        let drives = self.get_drives_info().await?;
        let read_guard = self.drives.read().await;

        // Query recent tasks from inventory (filtered by drive_id if provided)
        let recent_tasks = self
            .inventory
            .query_recent_tasks(drive_id)
            .context("Failed to query recent tasks")?;

        // Collect running task progress from all task queues
        // Build a map of task_id -> TaskProgress for quick lookup
        let mut progress_map: HashMap<String, TaskProgress> = HashMap::new();

        if let Some(drive_filter) = drive_id {
            // If filtering by drive, only get progress from that drive's task queue
            if let Some(mount) = read_guard.get(drive_filter) {
                for progress in mount.task_queue.ongoing_progress().await {
                    progress_map.insert(progress.task_id.clone(), progress);
                }
            }
        } else {
            // Get progress from all drives
            for mount in read_guard.values() {
                for progress in mount.task_queue.ongoing_progress().await {
                    progress_map.insert(progress.task_id.clone(), progress);
                }
            }
        }

        // Merge progress info into active tasks
        let active_tasks: Vec<TaskWithProgress> = recent_tasks
            .active
            .into_iter()
            .map(|task| {
                let progress = progress_map.remove(&task.id);
                TaskWithProgress { task, live_progress: progress }
            })
            .collect();

        let mut failed = Vec::new();
        for mount in read_guard.values().filter(|mount| drive_id.is_none_or(|id| mount.id == id)) {
            failed.extend(mount.unresolved_failures()?);
        }
        let failed_task = failed.into_iter().max_by_key(|task| task.updated_at);

        Ok(StatusSummary {
            drives,
            active_tasks,
            finished_tasks: recent_tasks.finished,
            failed_task,
        })
    }

    /// Get drive status by sync root ID (CFAPI ID) for the Windows Shell Status UI.
    ///
    /// # Arguments
    /// * `syncroot_id` - The sync root ID string (e.g., "cloudreve<hash>!S-1-5-21-xxx!user_id")
    ///
    /// # Returns
    /// * `Ok(Some(DriveStatusUI))` - Drive status if found
    /// * `Ok(None)` - No drive found with the given sync root ID
    /// * `Err` - An error occurred
    pub async fn get_drive_status_by_syncroot_id(
        &self,
        syncroot_id: &str,
    ) -> Result<Option<DriveStatusUI>> {
        let read_guard = self.drives.read().await;

        // Find the drive with matching sync root ID
        #[cfg_attr(not(windows), allow(unused_mut))]
        let mut found_mount: Option<&Arc<Mount>> = None;
        for mount in read_guard.values() {
            #[cfg_attr(not(windows), allow(unused_variables))]
            let config = mount.config.read().await;
            // Fylvo: the Explorer status UI asks by Windows sync root ID; Linux has none.
            #[cfg(windows)]
            if let Some(ref sync_root) = config.sync_root_id {
                let sync_root_str = sync_root.to_os_string().to_string_lossy().to_string();
                if sync_root_str == syncroot_id {
                    drop(config);
                    found_mount = Some(mount);
                    break;
                }
            }
        }

        let mount = match found_mount {
            Some(m) => m,
            None => {
                tracing::debug!(target: "drive::manager", syncroot_id = %syncroot_id, "No drive found for sync root ID");
                return Ok(None);
            }
        };

        let config = mount.get_config().await;
        let drive_id = &config.id;

        let capacity = Self::get_capacity_summary(mount, drive_id, &config.remote_path);

        // Build profile URL: siteURL/profile/<user_id>?user_hint=<user_id>
        let profile_url = format!(
            "{}/profile/{}?user_hint={}",
            config.instance_url.trim_end_matches('/'),
            config.user_id,
            config.user_id
        );

        // Build settings URL: siteURL/settings?user_hint=<user_id>
        let settings_url = format!(
            "{}/settings?user_hint={}",
            config.instance_url.trim_end_matches('/'),
            config.user_id
        );

        let storage_url = format!(
            "{}/settings?tab=storage&user_hint={}",
            config.instance_url.trim_end_matches('/'),
            config.user_id
        );

        // Determine sync status based on active tasks
        let active_task_count = self.get_active_task_count(drive_id);

        let sync_status = if active_task_count > 0 {
            SyncStatus::Syncing
        } else {
            SyncStatus::InSync
        };

        Ok(Some(DriveStatusUI {
            name: config.name.clone(),
            raw_icon_path: config.raw_icon_path.clone(),
            capacity,
            profile_url,
            settings_url,
            storage_url,
            sync_status,
            active_task_count,
        }))
    }

    /// Get all drives with their status information for the settings UI.
    pub async fn get_drives_info(&self) -> Result<Vec<DriveInfo>> {
        let not_started = self.not_started().await;
        let read_guard = self.drives.read().await;
        let mut drives_info = Vec::with_capacity(read_guard.len());

        for mount in read_guard.values() {
            let config = mount.get_config().await;
            let drive_id = &config.id;

            let capacity = Self::get_capacity_summary(mount, drive_id, &config.remote_path);

            let drive_state = mount.get_status_flags().await;

            // Determine drive status
            let status = if !mount.is_virtual() && !mount.sync_folder_available() {
                DriveInfoStatus::Unavailable
            } else if drive_state.is_credential_expired() {
                DriveInfoStatus::CredentialExpired
            } else {
                // Fylvo: a virtual drive follows server events itself.
                if !drive_state.is_event_push_subscribed() && !mount.is_virtual() {
                    DriveInfoStatus::EventPushLost
                } else {
                    DriveInfoStatus::Active
                }
            };

            drives_info.push(DriveInfo {
                id: config.id.clone(),
                name: config.name.clone(),
                instance_url: config.instance_url.clone(),
                sync_path: config.sync_path.to_string_lossy().to_string(),
                icon_path: config.icon_path.clone(),
                remote_path: config.remote_path.clone(),
                raw_icon_path: config.raw_icon_path.clone(),
                enabled: config.enabled,
                user_id: config.user_id.clone(),
                status,
                capacity,
                read_only: mount.is_read_only(),
                held_deletions: mount.held_deletions(),
                drive_letter: config
                    .drive_letter
                    .filter(|l| crate::drive::drive_letter::is_usable(*l)),
                drive_letter_state: mount.drive_letter_state(),
                mode: config.mode,
                #[cfg(target_os = "linux")]
                vfs: mount.vfs.as_ref().map(|v| v.status()),
                #[cfg(not(target_os = "linux"))]
                vfs: None,
            });
        }

        for config in not_started {
            drives_info.push(DriveInfo {
                id: config.id.clone(),
                name: config.name.clone(),
                instance_url: config.instance_url.clone(),
                sync_path: config.sync_path.to_string_lossy().to_string(),
                icon_path: config.icon_path.clone(),
                remote_path: config.remote_path.clone(),
                raw_icon_path: config.raw_icon_path.clone(),
                enabled: config.enabled,
                user_id: config.user_id.clone(),
                status: DriveInfoStatus::Unavailable,
                capacity: None,
                read_only: false,
                held_deletions: Vec::new(),
                drive_letter: config.drive_letter,
                drive_letter_state: Default::default(),
                mode: config.mode,
                vfs: None,
            });
        }

        Ok(drives_info)
    }

    /// Get a command sender for external code to send commands to the manager
    pub fn get_command_sender(&self) -> mpsc::UnboundedSender<ManagerCommand> {
        self.command_tx.clone()
    }

    /// Fylvo: true if a drive has queued or running tasks, or a held deletion that waits for
    /// the user. For the updater's gate (`activity.rs`), so it does not wait: a drive list that
    /// is locked right now counts as busy.
    pub fn has_pending_work(&self) -> bool {
        let Ok(drives) = self.drives.try_read() else {
            return true;
        };
        drives.values().any(|mount| {
            let tasks = mount.task_queue.list_active_tasks().map(|t| !t.is_empty()).unwrap_or(true);
            #[cfg(target_os = "linux")]
            let tasks = tasks || mount.vfs.as_ref().is_some_and(|v| v.has_pending_work());
            tasks || !mount.held_deletions().is_empty()
        })
    }

    pub async fn shutdown(&self) {
        tracing::info!(target: "drive::manager", "Shutting down DriveManager");

        // Close the command channel to signal the processor task to stop
        drop(self.command_tx.clone());

        // Wait for the processor task to finish
        if let Some(handle) = self.processor_handle.lock().await.take() {
            tracing::debug!(target: "drive::manager", "Waiting for command processor to finish");
            handle.abort();
        }

        let write_guard = self.drives.write().await;
        for (_, mount) in write_guard.iter() {
            mount.shutdown().await;
        }
        tracing::info!(target: "drive", "All drives shutdown");
    }
}

/// Fylvo: note which folder the sync folder is, unless that is known.
fn remember_sync_folder(config: &mut DriveConfig) {
    if config.mode == crate::DriveMode::Sync && config.sync_folder_id().is_none() {
        if let Some(id) = sync_folder::identity(&config.sync_path) {
            config.extra.insert(SYNC_FOLDER_ID.to_string(), id.into());
        }
    }
}

/// Fylvo: whether the sync folder of a drive that is not started is the one it was before. (A
/// virtual drive has none.)
fn same_sync_folder(config: &DriveConfig) -> bool {
    config.mode != crate::DriveMode::Sync
        || sync_folder::SyncFolder::new(&config.sync_path, config.sync_folder_id()).is_original()
}

/// Fylvo (Linux): where the changes of a virtual drive that never reached the server are saved
/// when it is removed. A new folder each time: an earlier one is never overwritten.
#[cfg(target_os = "linux")]
fn unsent_folder(drive: &str) -> PathBuf {
    let folder: String = drive
        .chars()
        .map(|c| if c == '/' || c.is_control() { '_' } else { c })
        .collect();
    let folder = match folder.trim() {
        "" | "." | ".." => "Fylvo".to_string(),
        other => other.to_string(),
    };
    let stamp = chrono::Local::now().format("%Y-%m-%d %H-%M-%S");
    let parent = dirs::home_dir().unwrap_or_default().join("Fylvo not uploaded");
    let mut target = parent.join(format!("{folder} {stamp}"));
    let mut n = 2;
    while target.exists() {
        target = parent.join(format!("{folder} {stamp} ({n})"));
        n += 1;
    }
    target
}

#[cfg(target_os = "linux")]
fn tell_unsent_saved(saved: usize, target: &Path) {
    crate::utils::toast::send_general_text_toast(
        &t!("vfsUnsentSavedTitle"),
        &t!("vfsUnsentSavedMessage", "count" => saved, "folder" => target.display()),
    );
}

/// Fylvo: `path` with its nearest existing folder resolved (symlinks), the rest appended.
fn resolve_existing(path: &Path) -> PathBuf {
    let mut existing = path;
    let mut rest = Vec::new();
    loop {
        if let Ok(real) = existing.canonicalize() {
            return rest.iter().rev().fold(real, |p, part: &&std::ffi::OsStr| p.join(part));
        }
        match (existing.parent(), existing.file_name()) {
            (Some(parent), Some(name)) => {
                rest.push(name);
                existing = parent;
            }
            _ => return path.to_path_buf(),
        }
    }
}

/// Fylvo: whether one of two folders is inside the other (or both are the same).
pub fn paths_overlap(a: &Path, b: &Path) -> bool {
    let clean = |p: &Path| -> PathBuf { p.components().collect() };
    let (a, b) = (clean(a), clean(b));
    a.starts_with(&b) || b.starts_with(&a)
}

impl DriveManager {
    /// Get capacity summary from a mount's drive props.
    /// Only returns capacity if the remote_path filesystem is "my".
    fn get_capacity_summary(mount: &Mount, drive_id: &str, remote_path: &str) -> Option<CapacitySummary> {
        // Only show capacity for "my" filesystem
        use cloudreve_api::models::uri::CrUri;
        let is_my_fs = CrUri::new(remote_path)
            .map(|uri| uri.fs() == "my")
            .unwrap_or(false);

        if !is_my_fs {
            return None;
        }

        match mount.get_drive_props() {
            Ok(Some(props)) => props.capacity.map(|cap| {
                let percentage = if cap.total > 0 {
                    (cap.used as f64 / cap.total as f64) * 100.0
                } else {
                    0.0
                };
                CapacitySummary {
                    total: cap.total,
                    used: cap.used,
                    label: format!(
                        "{} / {} ({:.1}%)",
                        format_bytes(cap.used),
                        format_bytes(cap.total),
                        percentage
                    ),
                }
            }),
            Ok(None) => None,
            Err(e) => {
                tracing::warn!(target: "drive::manager", drive_id = %drive_id, error = %e, "Failed to get drive props");
                None
            }
        }
    }

    /// Get the count of active tasks for a drive
    fn get_active_task_count(&self, drive_id: &str) -> usize {
        match self.inventory.query_recent_tasks(Some(drive_id)) {
            Ok(tasks) => tasks.active.len(),
            Err(e) => {
                tracing::warn!(target: "drive::manager", drive_id = %drive_id, error = %e, "Failed to query recent tasks");
                0
            }
        }
    }
}

#[cfg(all(test, target_os = "linux"))]
mod tests {
    use super::*;
    use crate::inventory::{MetadataEntry, NewTaskRecord, TaskStatus};
    use crate::tasks::fake_server::FakeServer;
    use crate::tasks::sync_tests_linux::{config, inventory};

    fn manager(dir: &Path) -> Arc<DriveManager> {
        let (command_tx, command_rx) = mpsc::unbounded_channel();
        Arc::new(DriveManager {
            config_dir: dir.to_path_buf(),
            unavailable: Default::default(),
            changing: Default::default(),
            inventory: inventory(),
            drives: Default::default(),
            command_tx,
            command_rx: Arc::new(Mutex::new(Some(command_rx))),
            processor_handle: Default::default(),
            event_broadcaster: Arc::new(EventBroadcaster::new(4)),
        })
    }

    fn add_upload(config: &DriveConfig, name: &str, status: TaskStatus) -> String {
        let path = config.sync_path.join(name).to_str().unwrap().to_string();
        let mut task = NewTaskRecord::new(uuid::Uuid::new_v4().to_string(), config.id.clone(), "upload", path.clone());
        task.status = status;
        inventory().insert_task_if_not_exist(&task).unwrap();
        path
    }

    async fn mount(manager: &DriveManager, config: &DriveConfig) -> Arc<Mount> {
        let mount = Mount::new(config.clone(), inventory(), manager.command_tx.clone()).await;
        let mount = Arc::new(mount);
        manager.drives.write().await.insert(config.id.clone(), mount.clone());
        mount
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_drive_with_failed_uploads_is_removed_when_the_user_says_so() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let config = config(&FakeServer::start().await, &root);
        mount(&manager, &config).await;
        let failed = add_upload(&config, "a.txt", TaskStatus::Failed);
        std::fs::write(&failed, "mine").unwrap();

        assert_eq!(manager.remove_drive(&config.id, false).await.unwrap(), [failed.clone()]);
        assert!(manager.get_drive(&config.id).await.is_some());
        assert!(manager.remove_drive(&config.id, true).await.unwrap().is_empty());
        assert!(manager.get_drive(&config.id).await.is_none());
        assert!(inventory().list_tasks(Some(&config.id), None).unwrap().is_empty());
        // The files stay.
        assert_eq!(std::fs::read(&failed).unwrap(), b"mine");
        assert!(manager.remove_drive(&config.id, false).await.unwrap().is_empty());
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn the_user_need_not_wait_for_uploads_any_longer() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let config = config(&FakeServer::start().await, &root);
        mount(&manager, &config).await;
        let running = add_upload(&config, "big.bin", TaskStatus::Running);
        std::fs::write(&running, "mine").unwrap();
        let (waiting, id) = (manager.clone(), config.id.clone());
        let waiting = tokio::spawn(async move { waiting.remove_drive(&id, false).await });
        tokio::time::sleep(Duration::from_millis(300)).await;
        assert!(!waiting.is_finished());
        assert!(manager.remove_drive(&config.id, true).await.unwrap().is_empty());
        assert!(waiting.await.unwrap().unwrap().is_empty(), "nothing is left to ask about");
        assert!(manager.get_drive(&config.id).await.is_none());
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_drive_that_could_not_be_started_is_cleaned_up_as_well() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("missing");
        let config = config(&FakeServer::start().await, &root);
        manager.unavailable.lock().await.insert(config.id.clone(), config.clone());
        let waiting = add_upload(&config, "a.txt", TaskStatus::Pending);
        let id = uuid::Uuid::parse_str(&config.id).unwrap();
        inventory().insert(&MetadataEntry::new(id, waiting.as_str(), false)).unwrap();
        assert_eq!(inventory().count_for_drive(&config.id).unwrap(), 1);

        assert_eq!(manager.remove_drive(&config.id, false).await.unwrap(), [waiting]);
        assert!(manager.unavailable.lock().await.contains_key(&config.id));
        assert!(manager.remove_drive(&config.id, true).await.unwrap().is_empty());
        assert!(manager.unavailable.lock().await.is_empty());
        assert_eq!(inventory().count_for_drive(&config.id).unwrap(), 0);
        assert!(inventory().list_tasks(Some(&config.id), None).unwrap().is_empty());
        manager.persist().await.unwrap();
        let saved = std::fs::read_to_string(dir.path().join("drives.json")).unwrap();
        assert!(!saved.contains(&config.id), "{saved}");
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_missing_drive_stays_configured_and_only_its_own_folder_brings_it_back() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let mut config = config(&FakeServer::start().await, &root);
        let away = dir.path().join("away");
        std::fs::rename(&root, &away).unwrap();
        let state = DriveState { drives: vec![config.clone()] };
        std::fs::write(dir.path().join("drives.json"), serde_json::to_string(&state).unwrap()).unwrap();

        manager.load().await.unwrap();
        assert!(manager.drives.read().await.is_empty());
        manager.persist().await.unwrap();
        let saved = std::fs::read_to_string(dir.path().join("drives.json")).unwrap();
        assert!(saved.contains(&config.id), "stays configured: {saved}");
        let info = manager.get_drives_info().await.unwrap();
        assert!(matches!(info[0].status, DriveInfoStatus::Unavailable));

        // Another folder at its path is not taken for it, the folder itself is.
        std::fs::create_dir(&root).unwrap();
        assert!(!same_sync_folder(&config));
        manager.retry_unavailable(false).await;
        assert!(manager.unavailable.lock().await.contains_key(&config.id));
        std::fs::remove_dir(&root).unwrap();
        std::fs::rename(&away, &root).unwrap();
        assert!(same_sync_folder(&config));
        // (Without a known folder nothing is sure.)
        config.extra.clear();
        assert!(!same_sync_folder(&config));
    }

    fn save(dir: &Path, config: &DriveConfig) {
        let state = DriveState { drives: vec![config.clone()] };
        std::fs::write(dir.join("drives.json"), serde_json::to_string(&state).unwrap()).unwrap();
    }

    fn saved_folder(dir: &Path) -> Option<String> {
        let saved = std::fs::read_to_string(dir.join("drives.json")).unwrap();
        let state: DriveState = serde_json::from_str(&saved).unwrap();
        state.drives[0].sync_folder_id().map(str::to_string)
    }

    fn can_start(root: &Path) -> bool {
        crate::drive::local_linux::check_file_system(root).is_ok()
    }

    /// The app starts before the disk is mounted: there is an empty folder.
    #[tokio::test(flavor = "multi_thread")]
    async fn after_a_restart_only_the_known_folder_is_synced() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.put("a.txt", "theirs", "v2");
        let (root, away) = (dir.path().join("Fylvo"), dir.path().join("away"));
        std::fs::create_dir(&root).unwrap();
        let config = config(&server, &root);
        let known = config.sync_folder_id().unwrap().to_string();
        add_upload(&config, "a.txt", TaskStatus::Pending);
        save(dir.path(), &config);
        std::fs::rename(&root, &away).unwrap();
        std::fs::create_dir(&root).unwrap();

        let manager = manager(dir.path());
        manager.load().await.unwrap();
        manager.retry_unavailable(false).await;
        assert!(manager.drives.read().await.is_empty());
        // Nor with files in it, nor by any other way to start the drive.
        std::fs::write(root.join("a.txt"), "a file of another folder").unwrap();
        manager.retry_unavailable(false).await;
        assert!(manager.add_drive(config.clone()).await.is_err());
        assert!(manager.drives.read().await.is_empty());
        manager.persist().await.unwrap();
        assert_eq!(saved_folder(dir.path()).as_deref(), Some(known.as_str()));
        let mount = Mount::new(config.clone(), inventory(), manager.command_tx.clone()).await;
        assert!(!mount.sync_folder_available());
        tokio::time::sleep(Duration::from_millis(300)).await;
        assert!(server.lock().log.is_empty(), "{:?}", server.lock().log);

        // The disk is there: no restart needed.
        std::fs::remove_dir_all(&root).unwrap();
        std::fs::rename(&away, &root).unwrap();
        manager.retry_unavailable(false).await;
        if can_start(&root) {
            assert!(manager.get_drive(&config.id).await.unwrap().sync_folder_available());
            assert!(manager.unavailable.lock().await.is_empty());
        }
        manager.remove_drive(&config.id, true).await.unwrap();
    }

    /// Versions before this one did not note which folder it is.
    #[tokio::test(flavor = "multi_thread")]
    async fn the_first_start_takes_only_a_folder_with_files_the_drive_knows() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let (root, away) = (dir.path().join("Fylvo"), dir.path().join("away"));
        std::fs::create_dir(&root).unwrap();
        let mut config = config(&FakeServer::start().await, &root);
        config.extra.clear();
        save(dir.path(), &config);
        let file = root.join("a.txt");
        std::fs::write(&file, "in sync").unwrap();
        let stamp = crate::drive::local_linux::LocalStamp::of_path(&file).unwrap();
        let id = uuid::Uuid::parse_str(&config.id).unwrap();
        let mut row = MetadataEntry::new(id, file.to_str().unwrap(), false);
        row.metadata.insert(crate::drive::local_linux::LOCAL_STATE_KEY.into(), stamp.encode());
        inventory().insert(&row).unwrap();

        // An empty folder, then a copy of the real one.
        std::fs::rename(&root, &away).unwrap();
        std::fs::create_dir(&root).unwrap();
        let manager = manager(dir.path());
        manager.load().await.unwrap();
        std::fs::copy(away.join("a.txt"), &file).unwrap();
        manager.retry_unavailable(false).await;
        assert!(manager.unavailable.lock().await.contains_key(&config.id));
        manager.persist().await.unwrap();
        assert_eq!(saved_folder(dir.path()), None);

        std::fs::remove_dir_all(&root).unwrap();
        std::fs::rename(&away, &root).unwrap();
        manager.retry_unavailable(false).await;
        assert_eq!(saved_folder(dir.path()), sync_folder::identity(&root));
        assert_eq!(manager.get_drive(&config.id).await.is_some(), can_start(&root));
        manager.remove_drive(&config.id, true).await.unwrap();
    }

    /// Note `path` as in sync. `other`: with this inode, but another write time.
    fn note_in_sync(config: &DriveConfig, path: &Path, other: bool) {
        use crate::drive::{case::FILE_ID_KEY, local_linux::{LOCAL_STATE_KEY, LocalStamp}};
        let mut stamp = LocalStamp::of_path(path).unwrap();
        if let Some((_, modified)) = stamp.content.as_mut().filter(|_| other) {
            *modified += 1;
        }
        let id = uuid::Uuid::parse_str(&config.id).unwrap();
        let mut row = MetadataEntry::new(id, path.to_str().unwrap(), path.is_dir());
        row.metadata.insert(LOCAL_STATE_KEY.into(), stamp.encode());
        row.metadata.insert(FILE_ID_KEY.into(), format!("id-{}", path.file_name().unwrap().to_str().unwrap()));
        inventory().upsert(&row).unwrap();
    }

    /// Single files of another disk can have the inodes of those the drive knows.
    #[tokio::test(flavor = "multi_thread")]
    async fn the_sync_folder_is_recognised_by_most_of_its_files() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let server = FakeServer::start().await;
        let root = dir.path().join("Fylvo");
        let folders = [root.join("f1"), root.join("f2"), root.join("f3")];
        folders.iter().for_each(|folder| std::fs::create_dir_all(folder).unwrap());
        let files = [root.join("1.txt"), root.join("2.txt"), root.join("3.txt")];
        files.iter().for_each(|file| std::fs::write(file, "x").unwrap());
        let mut first = config(&server, &root);
        first.extra.clear();
        let own = |config: &DriveConfig| manager.recognise_sync_folder(config).is_some();

        // It knows nothing yet, whatever is there.
        assert!(own(&first));
        note_in_sync(&first, &root, false);
        assert!(own(&first));
        note_in_sync(&first, &files[0], true);
        assert!(!own(&first), "only the inode");
        // Folders do not help: they have nothing but an inode.
        folders.iter().for_each(|folder| note_in_sync(&first, folder, false));
        assert!(!own(&first));
        note_in_sync(&first, &files[1], false);
        assert!(!own(&first), "one of two");
        note_in_sync(&first, &files[2], false);
        assert!(own(&first), "two of three");
        let known = manager.recognise_sync_folder(&first).unwrap();
        assert_eq!(known.sync_folder_id(), sync_folder::identity(&root).as_deref());
        assert!(manager.recognise_sync_folder(&known).is_none(), "it is noted");
        inventory().nuke_drive(&first.id).unwrap();

        // Where there are only folders, they have to do.
        let mut second = config(&server, &root);
        second.extra.clear();
        folders.iter().for_each(|folder| note_in_sync(&second, folder, false));
        assert!(own(&second));
        std::fs::remove_dir(&folders[0]).unwrap();
        assert!(own(&second));
        std::fs::rename(&folders[1], root.join("moved")).unwrap();
        std::fs::create_dir(&folders[1]).unwrap();
        assert!(!own(&second), "one of three");
        inventory().nuke_drive(&second.id).unwrap();

        let missing = DriveConfig { sync_path: dir.path().join("missing"), ..second.clone() };
        assert!(!own(&missing));
        let drive = DriveConfig { mode: crate::DriveMode::Drive, ..second };
        assert!(!own(&drive));
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_drive_that_knows_no_files_starts_after_the_update() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let mut config = config(&FakeServer::start().await, &root);
        config.extra.clear();
        save(dir.path(), &config);

        // Not when that cannot be told.
        let path = dir.path().join("broken.db");
        let mut broken = Arc::into_inner(manager(dir.path())).unwrap();
        broken.inventory = Arc::new(crate::inventory::InventoryDb::with_path(path.clone()).unwrap());
        use diesel::{Connection, connection::SimpleConnection};
        diesel::sqlite::SqliteConnection::establish(path.to_str().unwrap())
            .unwrap()
            .batch_execute("DROP TABLE file_metadata")
            .unwrap();
        assert!(broken.recognise_sync_folder(&config).is_none());

        let manager = manager(dir.path());
        manager.load().await.unwrap();
        assert_eq!(saved_folder(dir.path()), sync_folder::identity(&root));
        assert_eq!(manager.get_drive(&config.id).await.is_some(), can_start(&root));
        manager.remove_drive(&config.id, true).await.unwrap();
    }

    /// f2fs (and xfs without CRC): the folder's disk got another device number.
    #[tokio::test(flavor = "multi_thread")]
    async fn another_file_system_number_is_taken_with_the_files_the_drive_knows() {
        use std::os::unix::fs::MetadataExt;
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let file = root.join("a.txt");
        std::fs::write(&file, "x").unwrap();
        let inode = std::fs::metadata(&root).unwrap().ino();
        let mut config = config(&FakeServer::start().await, &root);
        let mut noted = |id: String| {
            config.extra.insert(SYNC_FOLDER_ID.into(), id.into());
            config.clone()
        };
        let renumbered = noted(format!("{inode}:fs1"));
        let other_inode = noted(format!("{}:fs1", inode + 1));
        let other_birth = noted(format!("{inode}:1"));

        assert!(manager.recognise_sync_folder(&renumbered).is_none(), "it knows no files");
        note_in_sync(&config, &file, true);
        assert!(manager.recognise_sync_folder(&renumbered).is_none());
        note_in_sync(&config, &file, false);
        let known = manager.recognise_sync_folder(&renumbered).unwrap();
        assert_eq!(known.sync_folder_id(), sync_folder::identity(&root).as_deref());
        assert!(manager.recognise_sync_folder(&other_inode).is_none());
        assert!(manager.recognise_sync_folder(&other_birth).is_none());
        inventory().nuke_drive(&config.id).unwrap();
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_link_is_made_only_to_the_file_that_is_here() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let server = FakeServer::start().await;
        let config = config(&server, &root);
        mount(&manager, &config).await;
        let made = || server.lock().log.iter().filter(|line| line.starts_with("share")).count();
        let (a, b) = (root.join("a.txt"), root.join("b.txt"));
        for (file, name) in [(&a, "a.txt"), (&b, "b.txt")] {
            std::fs::write(file, "mine").unwrap();
            server.put(name, "mine", "v1");
        }
        note_in_sync(&config, &a, false);
        assert_eq!(manager.share_link(a.clone()).await.unwrap(), "https://fylvo.test/s/a.txt");
        assert_eq!(made(), 1);
        // Never synced: the one on the server is another one.
        assert!(manager.share_link(b).await.is_err());
        // Replaced while the link is made, and before.
        server.lock().replaced = true;
        assert!(manager.share_link(a.clone()).await.is_err());
        assert_eq!(made(), 2);
        assert!(manager.share_link(a).await.is_err());
        assert_eq!(made(), 2);
        manager.remove_drive(&config.id, true).await.unwrap();
    }

    /// A folder that was moved or restored on purpose: the drive is removed and added again.
    #[tokio::test(flavor = "multi_thread")]
    async fn a_drive_whose_folder_was_replaced_can_be_removed_and_added_again() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let (root, new) = (dir.path().join("Fylvo"), dir.path().join("New"));
        std::fs::create_dir(&root).unwrap();
        let server = FakeServer::start().await;
        let config = config(&server, &root);
        std::fs::remove_dir(&root).unwrap();
        std::fs::create_dir(&root).unwrap();
        std::fs::write(root.join("restored.txt"), "mine").unwrap();
        save(dir.path(), &config);
        let manager = manager(dir.path());
        manager.load().await.unwrap();
        assert!(manager.unavailable.lock().await.contains_key(&config.id));
        assert!(manager.remove_drive(&config.id, false).await.unwrap().is_empty());
        assert_eq!(std::fs::read(root.join("restored.txt")).unwrap(), b"mine");

        std::fs::create_dir(&new).unwrap();
        let mut again = crate::tasks::sync_tests_linux::config(&server, &new);
        again.extra.clear();
        if can_start(&new) {
            let id = manager.add_drive(again).await.unwrap();
            let mount = manager.get_drive(&id).await.unwrap();
            assert!(mount.sync_folder_available());
            assert_eq!(mount.get_config().await.sync_folder_id(), sync_folder::identity(&new).as_deref());
            manager.remove_drive(&id, true).await.unwrap();
        }
        assert_eq!(std::fs::read(root.join("restored.txt")).unwrap(), b"mine");
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn while_a_drive_is_removed_the_user_is_not_asked_again() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let root = dir.path().join("Fylvo");
        std::fs::create_dir(&root).unwrap();
        let config = config(&FakeServer::start().await, &root);
        mount(&manager, &config).await;
        std::fs::write(add_upload(&config, "a.txt", TaskStatus::Failed), "mine").unwrap();
        // The removal the user forced meanwhile has the lock; the drive is still in the list.
        let removing = manager.changing.lock().await;
        let (waiting, id) = (manager.clone(), config.id.clone());
        let waiting = tokio::spawn(async move { waiting.remove_drive(&id, false).await });
        tokio::time::sleep(Duration::from_millis(500)).await;
        assert!(!waiting.is_finished());
        let mount = manager.drives.write().await.remove(&config.id).unwrap();
        mount.delete(true).await.unwrap();
        drop(removing);
        assert!(waiting.await.unwrap().unwrap().is_empty());
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn the_lists_are_not_held_while_a_drive_is_tried_again() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let manager = manager(dir.path());
        let config = config(&FakeServer::start().await, &dir.path().join("missing"));
        manager.unavailable.lock().await.insert(config.id.clone(), config.clone());
        let _retrying = manager.changing.lock().await;
        let lists = async {
            manager.get_drives_info().await.unwrap();
            manager.get_status_summary(None).await.unwrap();
            manager.persist().await.unwrap();
            manager.path_overlaps(dir.path()).await
        };
        assert!(tokio::time::timeout(Duration::from_secs(5), lists).await.unwrap());
    }
}
