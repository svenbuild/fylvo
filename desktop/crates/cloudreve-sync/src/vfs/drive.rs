//! The state of one mounted drive: the known tree, open files, local changes, the connection.
//! The FUSE glue (`fs.rs`) calls these functions; everything that may wait is `async` and runs
//! on tokio, the rest answers at once.

use super::chunks::{content_range_matches, partly_written, READ_AHEAD, CHUNK};
use super::{chunks, free_space, make_room};
use super::content::{clean_key, now_secs, Cell, Contents};
use super::deadline::Watchdog;
use super::names;
use super::store::{ChangeRow, EntryRow, Store};
use crate::inventory::InventoryDb;
use cloudreve_api::api::explorer::ExplorerApiExt;
use cloudreve_api::api::ExplorerApi;
use cloudreve_api::error::{ApiError, ErrorCode};
use cloudreve_api::models::explorer::{
    file_type, CreateFileService, DeleteFileService, FileResponse, FileURLService,
    GetFileInfoService, MoveFileService, RenameFileService,
};
use cloudreve_api::models::uri::CrUri;
use cloudreve_api::Client;
use fuser::{Errno, FileAttr, FileType, INodeNo};
use std::collections::{BTreeMap, HashMap};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

mod listing;
mod read;
mod tree;
mod write;
pub(crate) use tree::{Change, Listing, Node, Remote, Tree};
use listing::Listed;

pub(crate) const ROOT: u64 = 1;
/// A listing younger than this is not asked again.
const FRESH: Duration = Duration::from_secs(60);
/// Free space the drive always leaves on the disk of its store.
const DISK_RESERVE: u64 = 2 * 1024 * 1024 * 1024;
/// Without a byte for this long a download counts as stuck.
const STALL: Duration = Duration::from_secs(30);
/// Wait after the last close before an upload starts.
pub(crate) const UPLOAD_DELAY: Duration = Duration::from_secs(2);

pub(crate) struct Handle {
    pub ino: u64,
    pub cell: Arc<Cell>,
    pub write: bool,
    /// Where the last read of this handle ended (read ahead only for sequential reads).
    pub last_end: AtomicU64,
}

/// Static facts of a drive.
pub(crate) struct DriveInfo {
    pub id: String,
    pub mount_point: PathBuf,
    pub remote_base: String,
    pub instance_url: String,
    pub data_dir: PathBuf,
}

pub(crate) struct Drive {
    pub info: DriveInfo,
    pub client: Arc<Client>,
    pub inventory: Arc<InventoryDb>,
    pub store: Store,
    pub contents: Contents,
    pub tree: Mutex<Tree>,
    pub handles: Mutex<HashMap<u64, Handle>>,
    next_fh: AtomicU64,
    pub online: AtomicBool,
    probing: AtomicBool,
    pub read_only: AtomicBool,
    pub stopping: AtomicBool,
    pub watchdog: Watchdog,
    pub rt: tokio::runtime::Handle,
    list_locks: Mutex<HashMap<u64, Arc<tokio::sync::Mutex<()>>>>,
    urls: Mutex<HashMap<String, (String, Instant)>>,
    fetch_slots: tokio::sync::Semaphore,
    meta_slots: tokio::sync::Semaphore,
    pub inval: Mutex<Option<std::sync::mpsc::Sender<u64>>>,
    pub pins: Mutex<Vec<String>>,
    pub upload_wake: tokio::sync::Notify,
    pub pin_wake: tokio::sync::Notify,
    /// The last pass over the pinned folders failed.
    pub pins_incomplete: AtomicBool,
    quota_used: AtomicU64,
    quota_total: AtomicU64,
    /// Records of changes are written one at a time (an older picture never after a newer).
    pub(crate) persist_lock: Mutex<()>,
    /// Folders with a background refresh queued or running (one at a time per folder).
    refreshing: Mutex<std::collections::HashSet<u64>>,
    http: reqwest::Client,
    /// Tells this run from others (counts of writes start again with each).
    pub(crate) run: uuid::Uuid,
    uid: u32,
    gid: u32,
}

/// Unix seconds of a time (before 1970: 0).
pub(crate) fn unix(time: SystemTime) -> i64 {
    time.duration_since(UNIX_EPOCH).map(|d| d.as_secs() as i64).unwrap_or(0)
}

fn from_unix(secs: i64) -> SystemTime {
    UNIX_EPOCH + Duration::from_secs(secs.max(0) as u64)
}

fn parse_time(text: &str) -> SystemTime {
    chrono::DateTime::parse_from_rfc3339(text)
        .map(|t| SystemTime::from(t.with_timezone(&chrono::Utc)))
        .unwrap_or(UNIX_EPOCH)
}

/// What a server answer means for the program that asked.
pub(crate) fn errno_of(error: &ApiError) -> Errno {
    match error {
        e if e.is_other_file() => Errno::ENOENT,
        ApiError::RequestError(_) => Errno::ENETUNREACH,
        ApiError::LockConflict { .. } => Errno::EBUSY,
        ApiError::LoginRequired(_) | ApiError::RefreshTokenExpired => Errno::EACCES,
        ApiError::ApiError { code, .. } => match *code {
            c if c == ErrorCode::NotFound as i32 || c == ErrorCode::ParentNotExist as i32 => Errno::ENOENT,
            c if c == ErrorCode::PermissionDenied as i32 => Errno::EACCES,
            c if c == ErrorCode::ObjectExisted as i32 || c == ErrorCode::NameCaseTaken as i32 => Errno::EEXIST,
            _ => Errno::EIO,
        },
        _ => Errno::EIO,
    }
}

impl Drive {
    #[allow(clippy::too_many_arguments)]
    pub(crate) fn new(
        info: DriveInfo,
        client: Arc<Client>,
        inventory: Arc<InventoryDb>,
        store: Store,
        contents: Contents,
        rt: tokio::runtime::Handle,
    ) -> Self {
        let pins = store.pins().unwrap_or_default();
        let quota = store.meta("quota").ok().flatten().unwrap_or_default();
        let mut quota = quota.split('/').map(|p| p.parse::<u64>().unwrap_or(0));
        let (quota_used, quota_total) = (quota.next().unwrap_or(0), quota.next().unwrap_or(0));
        Self {
            info,
            client,
            inventory,
            store,
            contents,
            tree: Mutex::new(Tree::new()),
            handles: Mutex::new(HashMap::new()),
            next_fh: AtomicU64::new(1),
            online: AtomicBool::new(true),
            probing: AtomicBool::new(false),
            read_only: AtomicBool::new(false),
            stopping: AtomicBool::new(false),
            watchdog: Watchdog::start(),
            rt,
            list_locks: Mutex::new(HashMap::new()),
            urls: Mutex::new(HashMap::new()),
            fetch_slots: tokio::sync::Semaphore::new(4),
            meta_slots: tokio::sync::Semaphore::new(8),
            inval: Mutex::new(None),
            pins: Mutex::new(pins),
            upload_wake: tokio::sync::Notify::new(),
            pin_wake: tokio::sync::Notify::new(),
            pins_incomplete: AtomicBool::new(false),
            quota_used: AtomicU64::new(quota_used),
            quota_total: AtomicU64::new(quota_total),
            persist_lock: Mutex::new(()),
            refreshing: Mutex::new(std::collections::HashSet::new()),
            http: reqwest::Client::builder()
                .connect_timeout(Duration::from_secs(10))
                .build()
                .unwrap_or_default(),
            run: uuid::Uuid::new_v4(),
            uid: unsafe { libc::getuid() },
            gid: unsafe { libc::getgid() },
        }
    }

    pub(crate) fn tree(&self) -> MutexGuard<'_, Tree> {
        self.tree.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn handles(&self) -> MutexGuard<'_, HashMap<u64, Handle>> {
        self.handles.lock().unwrap_or_else(|e| e.into_inner())
    }

    pub(crate) fn is_online(&self) -> bool {
        self.online.load(Ordering::SeqCst)
    }

    pub(crate) fn uri_of(&self, path: &str) -> Result<String, Errno> {
        let mut uri = CrUri::new(&self.info.remote_base).map_err(|_| Errno::EIO)?;
        if !path.is_empty() {
            uri.join(&path.split('/').collect::<Vec<_>>());
        }
        Ok(uri.to_string())
    }

    fn invalidate(&self, ino: u64) {
        if let Some(tx) = self.inval.lock().unwrap_or_else(|e| e.into_inner()).as_ref() {
            let _ = tx.send(ino);
        }
    }

    pub(crate) fn is_pinned(&self, path: &str) -> bool {
        self.pins
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .iter()
            .any(|pin| names::is_below(path, pin))
    }

    // ---------------------------------------------------------------- connection

    /// A request failed: find out whether the server can be reached at all. Offline, requests
    /// that need the server fail at once until a probe every 30 s succeeds.
    pub(crate) fn note_failure(self: &Arc<Self>, errno: Errno) {
        if errno != Errno::ENETUNREACH || self.probing.swap(true, Ordering::SeqCst) {
            return;
        }
        let drive = self.clone();
        self.rt.spawn(async move {
            loop {
                if drive.ping().await {
                    let was_offline = !drive.online.swap(true, Ordering::SeqCst);
                    if was_offline {
                        tracing::info!(target: "vfs", drive = %drive.info.id, "Drive is online again");
                        drive.upload_wake.notify_one();
                        drive.pin_wake.notify_one();
                    }
                    break;
                }
                if drive.online.swap(false, Ordering::SeqCst) {
                    tracing::info!(target: "vfs", drive = %drive.info.id, "Drive is offline");
                }
                if drive.stopping.load(Ordering::SeqCst) {
                    break;
                }
                tokio::time::sleep(Duration::from_secs(30)).await;
            }
            drive.probing.store(false, Ordering::SeqCst);
        });
    }

    async fn ping(&self) -> bool {
        let url = format!("{}/api/v4/site/ping", self.info.instance_url.trim_end_matches('/'));
        matches!(
            tokio::time::timeout(Duration::from_secs(5), self.http.get(url).send()).await,
            Ok(Ok(response)) if response.status().is_success()
        )
    }

    fn api_failed(self: &Arc<Self>, error: &ApiError) -> Errno {
        let errno = errno_of(error);
        tracing::info!(target: "vfs", error = %error, errno = ?errno, "Server request failed");
        self.note_failure(errno);
        errno
    }

    // ---------------------------------------------------------------- attributes

    pub(crate) fn attr_of(&self, ino: u64, node: &Node) -> FileAttr {
        let read_only = self.read_only.load(Ordering::SeqCst);
        let perm = match (node.is_dir, read_only) {
            (true, false) => 0o755,
            (true, true) => 0o555,
            (false, false) => 0o644,
            (false, true) => 0o444,
        };
        FileAttr {
            ino: INodeNo(ino),
            size: node.size,
            blocks: node.size.div_ceil(512),
            atime: node.mtime,
            mtime: node.mtime,
            ctime: node.mtime,
            crtime: node.mtime,
            kind: if node.is_dir { FileType::Directory } else { FileType::RegularFile },
            perm,
            nlink: if node.is_dir { 2 } else { 1 },
            uid: self.uid,
            gid: self.gid,
            rdev: 0,
            flags: 0,
            blksize: 4096,
        }
    }

    pub(crate) fn getattr(&self, ino: u64) -> Result<FileAttr, Errno> {
        let tree = self.tree();
        let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
        Ok(self.attr_of(ino, node))
    }

    /// Offline, only what can be read is shown: folders, changed files and complete copies.
    fn visible(&self, node: &Node) -> bool {
        if self.is_online() || node.is_dir || node.change.is_some() {
            return true;
        }
        node.remote.as_ref().is_some_and(|remote| {
            self.contents
                .get(&clean_key(&remote.id, &remote.version))
                .is_some_and(|cell| cell.lock().is_complete())
        })
    }

    fn check_writable(&self) -> Result<(), Errno> {
        if self.stopping.load(Ordering::SeqCst) {
            return Err(Errno::EIO);
        }
        if self.read_only.load(Ordering::SeqCst) {
            return Err(Errno::EROFS);
        }
        Ok(())
    }

    // ---------------------------------------------------------------- server tree changes

    fn check_online(&self) -> Result<(), Errno> {
        if self.is_online() { Ok(()) } else { Err(Errno::ENETUNREACH) }
    }

    /// The server's file at `path` must still be the one the tree knows (else someone replaced
    /// it meanwhile; the folder is listed again).
    async fn check_same(self: &Arc<Self>, path: &str, remote: &Remote) -> Result<String, Errno> {
        let uri = self.uri_of(path)?;
        let info = self
            .client
            .get_file_info(&GetFileInfoService { uri: Some(uri.clone()), id: None, extended: None, folder_summary: None })
            .await
            .map_err(|e| self.api_failed(&e))?;
        if info.id != remote.id {
            tracing::info!(target: "vfs", path = %path, "The server has another file at this path now");
            self.mark_stale(names::parent_of(path));
            return Err(Errno::ENOENT);
        }
        Ok(uri)
    }

    /// The file at `path` went to the trash for a rename the server then refused: exactly that
    /// file comes back. In a shared folder it is in the owner's trash and stays there.
    async fn put_back(self: &Arc<Self>, path: &str, remote: &Remote) {
        if !self.info.remote_base.starts_with("cloudreve://my") || remote.id.is_empty() {
            return;
        }
        let by_id = GetFileInfoService { uri: None, id: Some(remote.id.clone()), extended: None, folder_summary: None };
        let restored = match self.client.get_file_info(&by_id).await {
            Ok(info) if info.path.starts_with("cloudreve://trash") => {
                let ids = remote.ids(&info.path);
                self.client.restore_files(&DeleteFileService { ids, uris: vec![info.path], unlink: None, skip_soft_delete: None }).await
            }
            // Someone else restored it already.
            Ok(_) => Ok(()),
            Err(e) => Err(e),
        };
        if let Err(e) = restored {
            tracing::warn!(target: "vfs", path = %path, error = %e, "A replaced file could not be restored from the trash");
            crate::utils::toast::send_warning_toast(&t!("vfsNotRestoredTitle"), &t!("vfsNotRestoredMessage", "name" => path));
        }
        self.mark_stale(names::parent_of(path));
    }

    /// Wait (up to `limit`) until no upload of `ino` or a node below it runs.
    async fn wait_for_upload(&self, ino: u64, limit: Duration) -> Result<(), Errno> {
        let until = Instant::now() + limit;
        loop {
            let uploading = {
                let tree = self.tree();
                tree.subtree(ino).iter().any(|n| tree.nodes.get(n).is_some_and(|n| n.uploading))
            };
            if !uploading {
                return Ok(());
            }
            if Instant::now() > until {
                return Err(Errno::EBUSY);
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
    }

    pub(crate) async fn mkdir(self: &Arc<Self>, parent: u64, name: &str, expired: impl Fn() -> bool) -> Result<FileAttr, Errno> {
        self.check_writable()?;
        if parent == ROOT && names::is_trash_name(name) {
            return Err(Errno::EPERM);
        }
        self.ensure_listing(parent, false).await?;
        self.check_online()?;
        let path = {
            let tree = self.tree();
            if tree.child(parent, name).is_some() {
                return Err(Errno::EEXIST);
            }
            names::join(&tree.path(parent).ok_or(Errno::ENOENT)?, name)
        };
        if expired() {
            return Err(Errno::EIO);
        }
        let uri = self.uri_of(&path)?;
        let file = self
            .client
            .create_file(&CreateFileService { uri, file_type: "folder".into(), err_on_conflict: Some(true), metadata: None })
            .await
            .map_err(|e| self.api_failed(&e))?;
        let ino = {
            let mut tree = self.tree();
            let mut node = Node::new(parent, name, true);
            node.remote = Some(Remote { id: file.id.clone(), version: String::new() });
            node.mtime = parse_time(&file.updated_at);
            node.listing = Some(Listing {
                fresh_at: Some(Instant::now()),
                children: BTreeMap::new(),
                complete: true,
            });
            tree.add(parent, node)
        };
        self.getattr(ino)
    }

    pub(crate) async fn unlink(self: &Arc<Self>, parent: u64, name: &str, dir: bool, expired: impl Fn() -> bool) -> Result<(), Errno> {
        self.check_writable()?;
        self.ensure_listing(parent, false).await?;
        let ino = self.tree().child(parent, name).ok_or(Errno::ENOENT)?;
        // No new upload of it from here; a running one is waited for.
        let _busy = Busy::new(self, &[ino]);
        self.wait_for_upload(ino, Duration::from_secs(15)).await?;
        let (path, remote, is_dir) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            (tree.path(ino).ok_or(Errno::ENOENT)?, node.remote.clone(), node.is_dir)
        };
        if dir != is_dir {
            return Err(if dir { Errno::ENOTDIR } else { Errno::EISDIR });
        }
        if is_dir {
            // The server's current content counts, not an old listing (the server would trash
            // a folder that someone filled meanwhile).
            if remote.is_some() {
                self.check_online()?;
                self.refresh_now(ino).await?;
            } else {
                self.ensure_listing(ino, false).await?;
            }
            let empty = self.tree().nodes.get(&ino).and_then(|n| n.listing.as_ref()).is_some_and(|l| l.children.is_empty());
            if !empty {
                return Err(Errno::ENOTEMPTY);
            }
        }
        if let Some(remote) = &remote {
            self.check_online()?;
            let uri = self.check_same(&path, remote).await?;
            if expired() {
                return Err(Errno::EIO);
            }
            if let Err(e) = self
                .client
                .delete_files(&DeleteFileService { ids: remote.ids(&uri), uris: vec![uri], unlink: None, skip_soft_delete: None })
                .await
            {
                self.mark_stale(names::parent_of(&path));
                return Err(self.api_failed(&e));
            }
        }
        let change = {
            let mut tree = self.tree();
            tree.detach(ino);
            tree.nodes.get_mut(&ino).and_then(|n| n.change.take())
        };
        if let Some(change) = change {
            let _ = self.store.delete_change(&path);
            self.contents.remove(&change.cell);
            let _ = self.store.delete_content(&change.cell.key());
        }
        let _ = self.store.forget_tree(&path);
        self.mark_stale(names::parent_of(&path));
        Ok(())
    }

    pub(crate) async fn rename(
        self: &Arc<Self>,
        parent: u64,
        name: &str,
        new_parent: u64,
        new_name: &str,
        no_replace: bool,
        expired: impl Fn() -> bool,
    ) -> Result<(), Errno> {
        match self.rename_once(parent, name, new_parent, new_name, no_replace, &expired, true).await {
            // The server has a file of that name the drive did not know yet: the folder is
            // listed again and the rename tried once more (now as a replace).
            Err(e) if e == RETRY_RENAME => {
                self.refresh_now(new_parent).await?;
                self.rename_once(parent, name, new_parent, new_name, no_replace, &expired, false).await
            }
            result => result,
        }
    }

    #[allow(clippy::too_many_arguments)]
    async fn rename_once(
        self: &Arc<Self>,
        parent: u64,
        name: &str,
        new_parent: u64,
        new_name: &str,
        no_replace: bool,
        expired: &impl Fn() -> bool,
        may_retry: bool,
    ) -> Result<(), Errno> {
        self.check_writable()?;
        if new_parent == ROOT && names::is_trash_name(new_name) {
            return Err(Errno::EPERM);
        }
        self.ensure_listing(parent, false).await?;
        self.ensure_listing(new_parent, false).await?;
        let ino = self.tree().child(parent, name).ok_or(Errno::ENOENT)?;
        let target = self.tree().child(new_parent, new_name).filter(|t| *t != ino);
        // No new upload of the source, the target or anything below them from here; running
        // ones are waited for (also below a folder: they still go to the old path).
        let _busy = Busy::new(self, &[Some(ino), target].into_iter().flatten().collect::<Vec<_>>());
        self.wait_for_upload(ino, Duration::from_secs(15)).await?;
        let (old_path, new_path, remote, is_dir, target) = {
            let tree = self.tree();
            let node = tree.nodes.get(&ino).ok_or(Errno::ENOENT)?;
            let target = tree.child(new_parent, new_name).filter(|t| *t != ino);
            (
                tree.path(ino).ok_or(Errno::ENOENT)?,
                names::join(&tree.path(new_parent).ok_or(Errno::ENOENT)?, new_name),
                node.remote.clone(),
                node.is_dir,
                target,
            )
        };
        if old_path == new_path {
            return Ok(());
        }
        // A save right after the last one: the file it replaces may still be uploading.
        if let Some(target) = target {
            self.wait_for_upload(target, Duration::from_secs(15)).await?;
        }
        if is_dir && names::is_below(&new_path, &old_path) {
            return Err(Errno::EINVAL);
        }
        if remote.is_none() {
            // Case 1: only here so far (new file, temp name, or a folder that only holds
            // changes): a local rename. Over a server file it gives that file new content.
            return self.rename_local(ino, new_parent, new_name, &old_path, &new_path, target, no_replace);
        }
        // Case 3: onto an existing file ("move and replace"): only file over file.
        let replaced = match target {
            Some(_) if no_replace => return Err(Errno::EEXIST),
            Some(target) => {
                let tree = self.tree();
                let target_node = tree.nodes.get(&target).ok_or(Errno::ENOENT)?;
                match (is_dir, target_node.is_dir) {
                    (false, false) => Some((target, target_node.remote.clone())),
                    (true, true) => return Err(Errno::EEXIST),
                    (true, false) => return Err(Errno::ENOTDIR),
                    (false, true) => return Err(Errno::EISDIR),
                }
            }
            None => None,
        };
        // Case 2: on the server first.
        self.check_online()?;
        let same_folder = parent == new_parent;
        if !same_folder && name != new_name {
            return Err(Errno::EXDEV);
        }
        let remote = remote.expect("checked");
        let target_remote = replaced.as_ref().and_then(|(_, target_remote)| target_remote.as_ref());
        let target_uri = match target_remote {
            Some(target_remote) => Some(self.check_same(&new_path, target_remote).await?),
            None => None,
        };
        // Last, so that little can happen to the file between this check and its rename.
        let uri = self.check_same(&old_path, &remote).await?;
        // The file replaced goes to the server's trash first (the server cannot rename over a
        // file). If the rename fails afterwards, it can be restored from there.
        if let (Some(target_remote), Some(target_uri)) = (target_remote, target_uri) {
            if expired() {
                return Err(Errno::EIO);
            }
            if let Err(e) = self
                .client
                .delete_files(&DeleteFileService { ids: target_remote.ids(&target_uri), uris: vec![target_uri], unlink: None, skip_soft_delete: None })
                .await
            {
                self.mark_stale(names::parent_of(&new_path));
                return Err(self.api_failed(&e));
            }
        }
        if expired() {
            return Err(Errno::EIO);
        }
        let result = if same_folder {
            self.client
                .rename_file(&RenameFileService { uri: uri.clone(), new_name: new_name.to_string(), ids: remote.ids(&uri) })
                .await
                .map(|_| ())
        } else {
            let dst = self.uri_of(names::parent_of(&new_path))?;
            self.client
                .move_files(&MoveFileService { uris: vec![uri.clone()], dst, copy: None, ids: remote.ids(&uri) })
                .await
        };
        if let Err(e) = result {
            // Unknown outcome after a lost answer: both folders are listed again.
            self.mark_stale(names::parent_of(&old_path));
            self.mark_stale(names::parent_of(&new_path));
            let errno = self.api_failed(&e);
            if let (Some(target_remote), true) = (target_remote, e.is_other_file()) {
                self.put_back(&new_path, target_remote).await;
            }
            if errno == Errno::EEXIST && may_retry && replaced.is_none() && !no_replace {
                return Err(RETRY_RENAME);
            }
            return Err(errno);
        }
        {
            // Under the record lock: no change below is recorded with the old path afterwards.
            let _one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
            if let Some((target, _)) = &replaced {
                // The replaced file and any local change of it go.
                let change = {
                    let mut tree = self.tree();
                    tree.detach(*target);
                    tree.nodes.get_mut(target).and_then(|n| n.change.take())
                };
                if let Some(change) = change {
                    let key = change.cell.key();
                    let _ = self.store.delete_change_of(&new_path, &key);
                    self.contents.remove(&change.cell);
                    let _ = self.store.delete_content(&key);
                }
            }
            {
                let mut tree = self.tree();
                tree.move_to(ino, new_parent, new_name);
                for below in tree.subtree(ino) {
                    if let (Some(path), Some(change)) = (tree.path(below), tree.nodes.get(&below).and_then(|n| n.change.as_ref())) {
                        change.cell.lock().path = path;
                    }
                }
            }
            if let Err(e) = self.store.move_changes(&old_path, &new_path) {
                tracing::error!(target: "vfs", error = %e, "Failed to record the new path of changes");
            }
        }
        let _ = self.store.forget_tree(&old_path);
        self.mark_stale(names::parent_of(&old_path));
        self.mark_stale(names::parent_of(&new_path));
        if self.is_pinned(&new_path) && !self.is_pinned(&old_path) {
            self.pin_wake.notify_one();
        }
        Ok(())
    }

    #[allow(clippy::too_many_arguments)]
    fn rename_local(
        &self,
        ino: u64,
        new_parent: u64,
        new_name: &str,
        old_path: &str,
        new_path: &str,
        target: Option<u64>,
        no_replace: bool,
    ) -> Result<(), Errno> {
        let mut dropped = None;
        let is_dir;
        // Under the record lock: the tree, the row picture and its transaction belong together.
        let one = self.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
        {
            let mut tree = self.tree();
            is_dir = tree.nodes.get(&ino).is_some_and(|n| n.is_dir);
            if let Some(target) = target {
                if no_replace {
                    return Err(Errno::EEXIST);
                }
                let target_node = tree.nodes.get(&target).ok_or(Errno::ENOENT)?;
                if target_node.is_dir || is_dir {
                    return Err(if is_dir { Errno::EEXIST } else { Errno::EISDIR });
                }
                if target_node.uploading {
                    return Err(Errno::EBUSY);
                }
                // The kernel now shows this node under the target name: it takes the target's
                // server identity, the old target node goes.
                let target_remote = target_node.remote.clone();
                tree.detach(target);
                if let Some(old) = tree.nodes.get_mut(&target).and_then(|n| n.change.take()) {
                    dropped = Some(old.cell);
                }
                if let Some(node) = tree.nodes.get_mut(&ino) {
                    node.remote = target_remote;
                }
            }
            tree.move_to(ino, new_parent, new_name);
            if let Some(change) = tree.nodes.get_mut(&ino).and_then(|n| n.change.as_mut()) {
                change.local_only = names::is_local_only(new_name);
            }
            for below in tree.subtree(ino) {
                if let (Some(path), Some(change)) = (tree.path(below), tree.nodes.get(&below).and_then(|n| n.change.as_ref())) {
                    change.cell.lock().path = path;
                }
            }
        }
        // One transaction: a crash never leaves a change without its row.
        let row = {
            let tree = self.tree();
            tree.nodes.get(&ino).and_then(|node| node.change.as_ref().map(|c| (Self::change_row(new_path, node, c), c.cell.lock().row())))
        };
        let result = if is_dir {
            self.store.move_changes(old_path, new_path)
        } else {
            self.store.replace_change(&[old_path, new_path], row.as_ref().map(|(r, c)| (r, c)))
        };
        drop(one);
        if let Err(e) = result {
            tracing::error!(target: "vfs", error = %e, "Failed to record a rename");
            return Err(Errno::EIO);
        }
        if let Some(cell) = dropped {
            self.contents.remove(&cell);
            let _ = self.store.delete_content(&cell.key());
        }
        if !is_dir {
            self.schedule_upload(ino);
        }
        Ok(())
    }

    // ---------------------------------------------------------------- status

    /// Remember the quota (for `statfs`, answered without SQLite or the server).
    pub(crate) fn set_quota(&self, used: u64, total: u64) {
        self.quota_used.store(used, Ordering::SeqCst);
        self.quota_total.store(total, Ordering::SeqCst);
    }

    /// Size and free space for `df` and the file manager. Unknown (not asked yet, or no limit)
    /// is reported as plenty: a file manager refuses to copy into a drive that reports 0 free.
    pub(crate) fn statfs(&self) -> (u64, u64) {
        const PLENTY: u64 = 1 << 50;
        let used = self.quota_used.load(Ordering::SeqCst);
        let total = self.quota_total.load(Ordering::SeqCst);
        if total == 0 {
            return (PLENTY, PLENTY);
        }
        (total, total.saturating_sub(used))
    }
}

/// Marks nodes busy (no upload starts for them or below them) until dropped.
pub(crate) struct Busy<'a> {
    drive: &'a Drive,
    inos: Vec<u64>,
}

impl<'a> Busy<'a> {
    pub(crate) fn new(drive: &'a Drive, inos: &[u64]) -> Self {
        let mut tree = drive.tree();
        for ino in inos {
            if let Some(node) = tree.nodes.get_mut(ino) {
                node.busy += 1;
            }
        }
        Self { drive, inos: inos.to_vec() }
    }
}

impl Drop for Busy<'_> {
    fn drop(&mut self) {
        let mut tree = self.drive.tree();
        for ino in &self.inos {
            if let Some(node) = tree.nodes.get_mut(ino) {
                node.busy = node.busy.saturating_sub(1);
            }
        }
    }
}

/// A rename met a name on the server the drive did not know (listed again, tried once more).
const RETRY_RENAME: Errno = Errno::EAGAIN;

/// A write found the file no local change (an upload made it the clean copy meanwhile).
pub(crate) const NOT_CHANGED: Errno = Errno::EAGAIN;
/// A write found an upload snapshot running (the caller waits outside the FUSE threads).
pub(crate) const GATE_BUSY: Errno = Errno::EBUSY;
