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
mod ops;
mod read;
mod tree;
mod write;
pub(crate) use tree::{Change, Listing, Node, Remote, Tree};
use listing::Listed;

pub(crate) const ROOT: u64 = 1;
/// A listing younger than this is not asked again.
const FRESH: Duration = Duration::from_secs(60);
/// The same while the server tells of changes. Not for ever: a few come without an event (an
/// admin who deletes or renames a file).
const FRESH_WITH_EVENTS: Duration = Duration::from_secs(15 * 60);
/// So long after the last sign of the event stream events surely come (the server sends a
/// keep-alive every 30 seconds).
const EVENTS_COME: Duration = Duration::from_secs(35);
/// Free space the drive always leaves on the disk of its store.
const DISK_RESERVE: u64 = 2 * 1024 * 1024 * 1024;
/// Without a byte for this long a download counts as stuck.
const STALL: Duration = Duration::from_secs(30);
/// Wait after the last close before an upload starts.
pub(crate) const UPLOAD_DELAY: Duration = Duration::from_secs(2);

/// A point in time like `Instant`, but standby counts too. Nanoseconds since the PC started.
#[derive(Clone, Copy, PartialEq, PartialOrd)]
pub(crate) struct BootTime(i64);

impl BootTime {
    pub(crate) fn now() -> Self {
        let mut now: libc::timespec = unsafe { std::mem::zeroed() };
        unsafe { libc::clock_gettime(libc::CLOCK_BOOTTIME, &mut now) };
        Self(now.tv_sec as i64 * 1_000_000_000 + now.tv_nsec as i64)
    }

    pub(crate) fn elapsed(self) -> Duration {
        Duration::from_nanos((Self::now().0 - self.0).max(0) as u64)
    }
}

#[cfg(test)]
impl std::ops::Sub<Duration> for BootTime {
    type Output = Self;
    fn sub(self, earlier: Duration) -> Self {
        Self(self.0 - earlier.as_nanos() as i64)
    }
}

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
    /// When the event stream last sent something, `None` without a stream.
    pub events_heard: Mutex<Option<BootTime>>,
    /// The server's id of the top folder.
    top_id: Mutex<Option<String>>,
    /// Another folder has its place: the event stream, which belongs to the old one, has to end.
    pub top_replaced: tokio::sync::Notify,
    probing: AtomicBool,
    pub read_only: AtomicBool,
    pub stopping: AtomicBool,
    pub watchdog: Watchdog,
    pub rt: tokio::runtime::Handle,
    list_locks: Mutex<HashMap<u64, Arc<tokio::sync::Mutex<()>>>>,
    urls: Mutex<HashMap<String, (String, Instant)>>,
    fetch_slots: tokio::sync::Semaphore,
    meta_slots: tokio::sync::Semaphore,
    /// Taken before one of `meta_slots` by listings no program waits for: a search through all
    /// folders asks for thousands of them, a program that waits must not queue behind those.
    background_slots: tokio::sync::Semaphore,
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
    pub refreshing: Mutex<std::collections::HashSet<u64>>,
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
            events_heard: Mutex::new(None),
            top_id: Mutex::new(None),
            top_replaced: tokio::sync::Notify::new(),
            probing: AtomicBool::new(false),
            read_only: AtomicBool::new(false),
            stopping: AtomicBool::new(false),
            watchdog: Watchdog::start(),
            rt,
            list_locks: Mutex::new(HashMap::new()),
            urls: Mutex::new(HashMap::new()),
            fetch_slots: tokio::sync::Semaphore::new(4),
            meta_slots: tokio::sync::Semaphore::new(8),
            background_slots: tokio::sync::Semaphore::new(4),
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

    /// Whether the server surely tells of changes right now.
    pub(crate) fn hears_events(&self) -> bool {
        self.events_heard.lock().unwrap_or_else(|e| e.into_inner()).is_some_and(|at| at.elapsed() < EVENTS_COME)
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

/// A write found the file no local change (an upload made it the clean copy meanwhile).
pub(crate) const NOT_CHANGED: Errno = Errno::EAGAIN;
/// A write found an upload snapshot running (the caller waits outside the FUSE threads).
pub(crate) const GATE_BUSY: Errno = Errno::EBUSY;
