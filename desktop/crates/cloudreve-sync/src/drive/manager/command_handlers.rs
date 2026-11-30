use super::DriveManager;
use crate::drive::case::FILE_ID_KEY;
use crate::drive::commands::{ManagerCommand, MountCommand};
use crate::drive::utils::{local_path_to_cr_uri, view_online_url};
use crate::tasks::upload::is_same_file;
use crate::utils::toast;
use anyhow::{Context, Result};
use std::path::PathBuf;
use std::sync::Arc;
use tokio::spawn;
use tokio::sync::mpsc;

impl DriveManager {
    /// Spawn the command processor task
    pub async fn spawn_command_processor(self: &Arc<Self>) {
        let mut command_rx_guard = self.command_rx.lock().await;
        if let Some(command_rx) = command_rx_guard.take() {
            let manager = self.clone();
            let handle = tokio::spawn(async move {
                Self::process_commands(manager, command_rx).await;
            });
            *self.processor_handle.lock().await = Some(handle);
        }
    }

    /// Process commands from external sources asynchronously
    pub(super) async fn process_commands(
        manager: Arc<Self>,
        mut command_rx: mpsc::UnboundedReceiver<ManagerCommand>,
    ) {
        tracing::info!(target: "drive::manager", "Command processor started");

        while let Some(command) = command_rx.recv().await {
            tracing::trace!(target: "drive::manager", command = ?command, "Processing command");
            let manager = manager.clone();
            match command {
                ManagerCommand::ViewOnline { path } => {
                    let path = path.clone();
                    spawn(async move {
                        let path = path.clone();
                        let result = manager.handle_view_online(path.clone()).await;
                        // TODO: handle result in UI
                        tracing::debug!(target: "drive::manager", path = %path.display(), result = ?result, "ViewOnline command result");
                    });
                }
                ManagerCommand::PersistConfig => {
                    let result = manager.persist().await;
                    if let Err(e) = result {
                        tracing::error!(target: "drive::manager", error = %e, "Failed to persist config");
                    }
                }
                ManagerCommand::SyncNow { paths, mode } => {
                    let paths = paths.clone();
                    if paths.len() < 1 {
                        tracing::error!(target: "drive::manager", "No paths provided for sync command");
                        return;
                    }
                    spawn(async move {
                        let drive = manager
                            .search_drive_by_child_path(
                                paths.get(0).unwrap().to_str().unwrap_or(""),
                            )
                            .await;
                        if let Some(drive) = drive {
                            let _ = drive.command_tx.send(MountCommand::Sync {
                                local_paths: paths,
                                mode: mode,
                                user_initiated: true,
                            });
                        } else {
                            tracing::error!(target: "drive::manager", "No drive found for path: {:?}", paths.get(0).unwrap());
                        }
                    });
                }
                ManagerCommand::GenerateThumbnail { path, response } => {
                    let path = path.clone();
                    spawn(async move {
                        let drive = manager
                            .search_drive_by_child_path(path.to_str().unwrap_or(""))
                            .await;
                        if let Some(drive) = drive {
                            let result = drive.generate_thumbnail(path.clone()).await;
                            if let Err(e) = result {
                                tracing::error!(target: "drive::manager", error = %e, "Failed to generate thumbnail");
                                let _ = response.send(Err(e));
                                return;
                            }

                            let _ = response.send(result);
                            return;
                        }

                        let _ = response
                            .send(Err(anyhow::anyhow!("No drive found for path: {:?}", path)));
                    });
                }
                ManagerCommand::CopyShareLink { path } => {
                    spawn(async move {
                        match manager.handle_copy_share_link(path).await {
                            Ok(()) => toast::send_general_text_toast(&t!("shareLinkCopied"), &t!("shareAnyoneCanOpen")),
                            Err(e) => {
                                tracing::warn!(target: "drive::manager", error = %e, "Could not copy share link");
                                toast::send_warning_toast(&t!("shareLinkCopyFailed"), &t!("shareLinkCopyFailedMessage"));
                            }
                        }
                    });
                }
                ManagerCommand::GetDriveStatusUI { syncroot_id, response } => {
                    spawn(async move {
                        let result = manager.get_drive_status_by_syncroot_id(&syncroot_id).await;
                        let _ = response.send(result);
                    });
                }
                ManagerCommand::OpenProfileUrl { syncroot_id } => {
                    spawn(async move {
                        let result = manager.handle_open_profile_url(&syncroot_id).await;
                        if let Err(e) = result {
                            tracing::error!(target: "drive::manager", syncroot_id = %syncroot_id, error = %e, "Failed to open profile URL");
                        }
                    });
                }
                ManagerCommand::OpenStorageDetailsUrl { syncroot_id } => {
                    spawn(async move {
                        let result = manager.handle_open_storage_details_url(&syncroot_id).await;
                        if let Err(e) = result {
                            tracing::error!(target: "drive::manager", syncroot_id = %syncroot_id, error = %e, "Failed to open storage details URL");
                        }
                    });
                }
                ManagerCommand::OpenSyncStatusWindow => {
                    manager.event_broadcaster.open_sync_status_window();
                }
                ManagerCommand::OpenSettingsWindow => {
                    manager.event_broadcaster.open_settings_window();
                }
            }
        }

        tracing::info!(target: "drive::manager", "Command processor stopped");
    }

    /// Handle ViewOnline command
    pub(super) async fn handle_view_online(&self, path: PathBuf) -> Result<()> {
        tracing::debug!(target: "drive::manager", path = %path.display(), "ViewOnline command");

        // Find the drive that contains this path
        let mount = self
            .search_drive_by_child_path(path.to_str().unwrap_or(""))
            .await
            .ok_or_else(|| anyhow::anyhow!("No drive found for path: {:?}", path))?;

        let file_meta = self
            .inventory
            .query_by_path(path.to_str().unwrap_or(""))
            .context("Failed to query file metadata")?;
        // Fylvo (Linux): a virtual drive knows its files itself (and the root is no file).
        #[cfg(target_os = "linux")]
        let virtual_folder = mount
            .vfs
            .as_ref()
            .and_then(|vfs| vfs.relative(&path))
            .filter(|rel| !rel.is_empty())
            .map(|rel| mount.vfs.as_ref().and_then(|v| v.is_folder(&rel)).unwrap_or(true));
        #[cfg(not(target_os = "linux"))]
        let virtual_folder: Option<bool> = None;

        let config = mount.get_config().await;
        let (sync_path, remote_path) =
            { (config.sync_path.clone(), config.remote_path.to_string()) };
        let uri = local_path_to_cr_uri(path.clone(), sync_path, remote_path)
            .context("failed to convert local path to cloudreve uri")?
            .to_string();

        // Determine which URL to open
        let url = match (virtual_folder, file_meta) {
            (Some(true), _) => view_online_url(&uri, None, &config)?,
            (Some(false), _) => {
                use cloudreve_api::models::uri::CrUri;
                let parent_path = CrUri::new(&uri)?.parent()?.to_string();
                view_online_url(&parent_path, Some(&uri), &config)?
            }
            (None, file_meta) => match file_meta {
            // If no metadata, assume it's the sync root, open folder
            None => view_online_url(&config.remote_path, None, &config)?,
            Some(ref meta) if meta.is_folder => view_online_url(&uri, None, &config)?,
            Some(ref _meta) => {
                use cloudreve_api::models::uri::CrUri;
                let parent_path = CrUri::new(&uri)?.parent()?.to_string();
                view_online_url(&parent_path, Some(&uri), &config)?
            }
            },
        };

        open::that(url)?;
        Ok(())
    }

    async fn handle_copy_share_link(&self, path: PathBuf) -> Result<()> {
        // Keep the clipboard owner alive on Linux. Serialize lookups and creation so two
        // clicks on the same item reuse the first link.
        static CLIPBOARD: std::sync::Mutex<Option<arboard::Clipboard>> = std::sync::Mutex::new(None);
        static SHARE_LINK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());
        let _share_link = SHARE_LINK.lock().await;
        let link = self.share_link(path).await?;
        tokio::task::spawn_blocking(move || -> Result<()> {
            let mut clipboard = CLIPBOARD.lock().unwrap();
            if clipboard.is_none() {
                *clipboard = Some(arboard::Clipboard::new()?);
            }
            clipboard.as_mut().unwrap().set_text(link)?;
            Ok(())
        }).await?
    }

    /// The link to the file or folder at `path`, made if there is none. Only to the one that is
    /// here: another device may have put another one in its place on the server.
    pub(crate) async fn share_link(&self, path: PathBuf) -> Result<String> {
        use cloudreve_api::{client::RequestOptions, api::ExplorerApi, models::explorer::GetFileInfoService};

        let mount = self.search_drive_by_child_path(path.to_str().context("invalid path")?)
            .await.context("path is not in a drive")?;
        let config = mount.get_config().await;
        let path = if mount.is_virtual() { path } else { path.canonicalize()? };
        let root = if mount.is_virtual() { config.sync_path.clone() } else { config.sync_path.canonicalize()? };
        let local = config.sync_path.join(path.strip_prefix(&root)?);
        let row = self.inventory.query_by_path(local.to_str().context("invalid path")?)?;
        let known = row.and_then(|row| row.metadata.get(FILE_ID_KEY).cloned());
        #[cfg(target_os = "linux")]
        let known = match &mount.vfs {
            Some(vfs) => vfs.file_id(&vfs.relative(&local).context("path is not in the drive")?).await,
            None => known,
        };
        let is_drive = path == root;
        let uri = local_path_to_cr_uri(path, root, config.remote_path)?.to_string();
        let ask = GetFileInfoService {
            uri: Some(uri),
            extended: Some(true),
            id: None,
            folder_summary: None,
        };
        let info = mount.cr_client.get_file_info(&ask).await?;
        anyhow::ensure!(is_drive || is_same_file(known.as_ref(), &info), "the server has another item there");
        let plain = info.extended_info.and_then(|details| details.shares)
            .unwrap_or_default().into_iter().find(|share| share.is_plain_link());

        let link = match plain {
            Some(share) => share.url,
            None => {
                // These are the defaults in the web Share dialog (a public, unrestricted link).
                let link = mount.cr_client.put::<_, String>("/share", &serde_json::json!({ "uri": info.path }),
                    RequestOptions::new()).await?;
                // Replaced right then: the link to the other one is not given out.
                let now = mount.cr_client.get_file_info(&ask).await?;
                anyhow::ensure!(now.id == info.id, "the server has another item there now");
                link
            }
        };
        anyhow::ensure!(!link.is_empty(), "server returned an empty share link");
        Ok(link)
    }

    /// Handle OpenProfileUrl command - opens user profile page in browser
    pub(super) async fn handle_open_profile_url(&self, syncroot_id: &str) -> Result<()> {
        tracing::debug!(target: "drive::manager", syncroot_id = %syncroot_id, "OpenProfileUrl command");

        let status = self
            .get_drive_status_by_syncroot_id(syncroot_id)
            .await?
            .ok_or_else(|| anyhow::anyhow!("No drive found for syncroot_id: {}", syncroot_id))?;

        open::that(&status.profile_url)?;
        Ok(())
    }

    /// Handle OpenStorageDetailsUrl command - opens storage/capacity page in browser
    pub(super) async fn handle_open_storage_details_url(&self, syncroot_id: &str) -> Result<()> {
        tracing::debug!(target: "drive::manager", syncroot_id = %syncroot_id, "OpenStorageDetailsUrl command");

        let status = self
            .get_drive_status_by_syncroot_id(syncroot_id)
            .await?
            .ok_or_else(|| anyhow::anyhow!("No drive found for syncroot_id: {}", syncroot_id))?;

        // Open the profile URL which shows storage details
        open::that(&status.storage_url)?;
        Ok(())
    }
}
