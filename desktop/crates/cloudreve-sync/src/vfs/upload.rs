//! Write back: closed changes are uploaded from a snapshot, conflicts become conflict copies.

use super::drive::{unix, BootTime, Change, Drive, Node, Remote, ROOT};
use super::names;
use crate::tasks::upload::{
    is_conflict_error, is_same_file, is_temporary, own_upload, same_content, sent_version, upload_is_current,
};
use crate::uploader::{ProgressCallback, ProgressUpdate, UploadParams, UploadSession, Uploader, UploaderConfig};
use cloudreve_api::api::ExplorerApi;
use cloudreve_api::error::ApiError;
use cloudreve_api::models::explorer::{file_type, FileResponse, GetFileInfoService};
use fuser::Errno;
use std::sync::atomic::Ordering;
use std::sync::Arc;
use std::time::{Duration, Instant};

/// Waits between failed uploads.
const BACKOFF: [u64; 5] = [60, 120, 300, 600, 1800];
const PARALLEL: usize = 2;

struct NoProgress;

impl ProgressCallback for NoProgress {
    fn on_progress(&self, _update: ProgressUpdate) {}
}

enum Outcome {
    /// The server holds this content now (as the file itself).
    Uploaded(FileResponse),
    /// An upload before this one reached the server without an answer, the file was written since.
    Earlier(FileResponse),
    /// Someone else's version is current; ours went to a conflict copy.
    ConflictCopy(FileResponse, String),
    /// Try again later.
    Retry(String),
}

/// Upload changes that are due, a few at a time, until the drive stops.
pub(crate) async fn run(drive: Arc<Drive>) {
    let running = Arc::new(tokio::sync::Semaphore::new(PARALLEL));
    loop {
        if drive.stopping.load(Ordering::SeqCst) {
            return;
        }
        if drive.is_online() {
            for ino in due(&drive) {
                let Ok(permit) = running.clone().try_acquire_owned() else { break };
                {
                    let mut tree = drive.tree();
                    if busy(&tree, ino) {
                        continue;
                    }
                    match tree.nodes.get_mut(&ino) {
                        Some(node) if !node.uploading && node.writers == 0 => (node.uploading, node.settled) = (true, None),
                        _ => continue,
                    }
                }
                let worker = drive.clone();
                drive.rt.spawn(async move {
                    let _permit = permit;
                    let _busy = crate::activity::enter().await;
                    upload(&worker, ino).await;
                    if let Some(node) = worker.tree().nodes.get_mut(&ino) {
                        node.uploading = false;
                    }
                    worker.upload_wake.notify_one();
                });
            }
        }
        tokio::select! {
            _ = drive.upload_wake.notified() => {}
            _ = tokio::time::sleep(Duration::from_secs(1)) => {}
        }
    }
}

/// Whether a rename or deletion of `ino` or a folder above it runs.
fn busy(tree: &super::drive::Tree, mut ino: u64) -> bool {
    loop {
        match tree.nodes.get(&ino) {
            Some(node) if node.busy > 0 => return true,
            Some(node) if ino != ROOT && node.parent != 0 => ino = node.parent,
            _ => return false,
        }
    }
}

fn due(drive: &Drive) -> Vec<u64> {
    let now = Instant::now();
    let tree = drive.tree();
    let busy = |ino: u64| busy(&tree, ino);
    tree.nodes
        .iter()
        .filter(|(ino, node)| {
            node.parent != 0
                && !node.uploading
                && node.writers == 0
                && node.change.as_ref().is_some_and(|c| !c.local_only && c.due.is_some_and(|due| due <= now))
                && tree.path(**ino).is_some()
                && !busy(**ino)
        })
        .map(|(ino, _)| *ino)
        .collect()
}

async fn upload(drive: &Arc<Drive>, ino: u64) {
    let outcome = attempt(drive, ino).await;
    let path = drive.tree().path(ino).unwrap_or_default();
    let finished = match outcome {
        Ok((Outcome::Uploaded(info), writes)) => {
            tracing::info!(target: "vfs", path = %path, "Uploaded");
            committed(drive, ino, &info, Some(writes))
        }
        Ok((Outcome::Earlier(info), _)) => committed(drive, ino, &info, None),
        Ok((Outcome::ConflictCopy(info, copy), writes)) => {
            tracing::info!(target: "vfs", path = %path, copy = %copy, "Saved as a conflict copy");
            if !copy.is_empty() {
                crate::utils::toast::send_general_text_toast(
                    &t!("vfsConflictTitle"),
                    &t!("vfsConflictMessage", "name" => copy),
                );
            }
            let done = reverted(drive, ino, &info, writes);
            // However that ended (the server does not report what this PC did).
            if drive.is_pinned(&path) {
                drive.pin_wake.notify_one();
            }
            done
        }
        Ok((Outcome::Retry(reason), _)) | Err(reason) => {
            tracing::warn!(target: "vfs", path = %path, reason = %reason, "Upload failed, trying again later");
            let mut tree = drive.tree();
            if let Some(change) = tree.nodes.get_mut(&ino).and_then(|n| n.change.as_mut()) {
                let wait = BACKOFF[(change.attempts as usize).min(BACKOFF.len() - 1)];
                change.attempts += 1;
                change.failed = Some(reason);
                change.due = Some(Instant::now() + Duration::from_secs(wait));
            }
            return;
        }
    };
    if !finished {
        // Written again while it uploaded: upload again soon (no failure).
        let mut tree = drive.tree();
        if let Some(node) = tree.nodes.get_mut(&ino) {
            let closed = node.writers == 0;
            if let Some(change) = node.change.as_mut() {
                change.due = closed.then(|| Instant::now() + super::drive::UPLOAD_DELAY);
                change.failed = None;
            }
        }
    }
}

/// What the upload needs, read under the tree lock.
struct Job {
    path: String,
    remote: Option<Remote>,
    recovered: bool,
    copied: Option<u64>,
    cell: Arc<super::content::Cell>,
    mtime: i64,
}

fn job(drive: &Drive, ino: u64) -> Option<Job> {
    let tree = drive.tree();
    let node: &Node = tree.nodes.get(&ino)?;
    let change: &Change = node.change.as_ref()?;
    Some(Job {
        path: tree.path(ino)?,
        remote: node.remote.clone(),
        recovered: change.recovered,
        copied: change.copied,
        cell: change.cell.clone(),
        mtime: unix(node.mtime),
    })
}

/// Upload a snapshot of the change. Returns the outcome and the write count of the snapshot.
async fn attempt(drive: &Arc<Drive>, ino: u64) -> Result<(Outcome, u64), String> {
    let job = job(drive, ino).ok_or("the file is gone")?;
    // Saved as a conflict copy already and not written since: only show the server's version.
    let writes = job.cell.lock().writes;
    if job.copied == Some(writes) {
        let uri = drive.uri_of(&job.path).map_err(|e| format!("{e:?}"))?;
        let info = file_info(drive, &uri).await?;
        return Ok((Outcome::ConflictCopy(info, String::new()), writes));
    }
    // The parts never loaded come from the version the change started from.
    let remote_len = job.cell.lock().remote_len;
    if remote_len > 0 {
        drive
            .ensure_range(&job.cell, &job.path, 0, remote_len)
            .await
            .map_err(|e| format!("could not load the rest of the file ({e:?})"))?;
    }
    let staging = drive.info.data_dir.join("staging");
    std::fs::create_dir_all(&staging).map_err(|e| e.to_string())?;
    let key = job.cell.key();
    let snapshot = staging.join(format!("{key}.{}", uuid::Uuid::new_v4().simple()));
    let (size, writes) = take_snapshot(drive, &job.cell, &snapshot).await?;
    tracing::debug!(target: "vfs", path = %job.path, size, writes, key = %job.cell.key(), file_len = job.cell.len(), "Snapshot taken");
    // Tells this content from any other of the file. Counts of writes start again with the drive.
    let content = format!("{}:{}:{writes}", drive.run, job.cell.key());
    let result = send(drive, &job, &snapshot, size, content).await;
    let _ = std::fs::remove_file(&snapshot);
    if !matches!(result, Err(_) | Ok(Outcome::Retry(_))) {
        let _ = std::fs::remove_file(mark_of(drive, &key));
    }
    Ok((result?, writes))
}

/// Holds the name of the conflict copy that is being made of this content.
fn mark_of(drive: &Drive, key: &str) -> std::path::PathBuf {
    drive.info.data_dir.join("staging").join(format!("{key}.begun"))
}

/// Uploads of this content that ended half way would be taken for someone else's file.
async fn take_back_uploads(drive: &Arc<Drive>, job: &Job, uri: &str) -> Result<(), String> {
    let staging = drive.info.data_dir.join("staging").join(format!("{}.", job.cell.key()));
    let sessions = drive.inventory.upload_sessions(&drive.info.id).unwrap_or_else(|e| {
        tracing::warn!(target: "vfs", error = %e, "Failed to read the upload sessions");
        Vec::new()
    });
    for session in sessions {
        if session.remote_uri != uri && !session.local_path.starts_with(&*staging.to_string_lossy()) {
            continue;
        }
        Uploader::new(drive.client.clone(), drive.inventory.clone(), UploaderConfig::default())
            .take_back(&session)
            .await
            .map_err(|e| failed(drive, e))?;
    }
    Ok(())
}

/// The key of the content and the upload session a snapshot is for, by its name: `<key>.<id>`, or
/// `<key>.<id>.copy` for a conflict copy.
fn snapshot_of(path: &std::path::Path) -> Option<(&str, uuid::Uuid)> {
    let (key, id) = path.file_name()?.to_str()?.split_once('.')?;
    Some((key, uuid::Uuid::parse_str(id.trim_end_matches(".copy")).ok()?))
}

/// At start: a snapshot that is still there was being uploaded when the app was killed. The server
/// may have begun that without an answer that was noted here.
fn note_uploads(drive: &Drive, changes: &[super::store::ChangeRow]) {
    let Ok(entries) = std::fs::read_dir(drive.info.data_dir.join("staging")) else { return };
    let known = drive.inventory.upload_sessions(&drive.info.id).unwrap_or_default();
    for path in entries.flatten().map(|entry| entry.path()) {
        let change = |key: &str| changes.iter().find(|row| row.key == key);
        if let Some((change, id)) = snapshot_of(&path).and_then(|(key, id)| Some((change(key)?, id.to_string()))) {
            let copy = std::fs::read_to_string(mark_of(drive, &change.key)).ok().filter(|_| path.extension().is_some_and(|e| e == "copy"));
            let target = copy.map_or(change.path.clone(), |copy| names::join(names::parent_of(&change.path), &copy));
            if let (Ok(uri), false) = (drive.uri_of(&target), known.iter().any(|session| session.session_id() == id)) {
                let session = UploadSession::unanswered(&upload_params(drive, &uri, &path, 0, 0, None, None), id);
                if let Err(e) = drive.inventory.insert_upload_session(&session) {
                    tracing::warn!(target: "vfs", error = %e, "Failed to note an upload that was begun");
                }
            }
        } else if changes.iter().any(|row| mark_of(drive, &row.key) == path) {
            continue;
        }
        let _ = std::fs::remove_file(path);
    }
}

/// What a failed request means for the drive, and its text.
fn failed(drive: &Arc<Drive>, e: anyhow::Error) -> String {
    if e.chain().any(|c| matches!(c.downcast_ref(), Some(ApiError::RequestError(_)))) {
        drive.note_failure(Errno::ENETUNREACH);
    }
    format!("{e:#}")
}

/// Copy the content while no write can run (the gate), off the async workers.
pub(crate) async fn take_snapshot(drive: &Drive, cell: &Arc<super::content::Cell>, target: &std::path::Path) -> Result<(u64, u64), String> {
    let cell = cell.clone();
    let source = drive.contents.path_of(&cell.key());
    let target = target.to_path_buf();
    tokio::task::spawn_blocking(move || {
        let _gate = cell.gate.write().unwrap_or_else(|e| e.into_inner());
        let writes = cell.lock().writes;
        let size = copy_file(&source, &target).map_err(|e| format!("snapshot: {e}"))?;
        Ok((size, writes))
    })
    .await
    .map_err(|e| e.to_string())?
}

/// A reflink where the file system has them (btrfs, XFS: instant, no extra space), else a copy.
fn copy_file(source: &std::path::Path, target: &std::path::Path) -> std::io::Result<u64> {
    use std::os::fd::AsRawFd;
    const FICLONE: libc::c_ulong = 0x4004_9409;
    let from = std::fs::File::open(source)?;
    let to = std::fs::OpenOptions::new().write(true).create_new(true).open(target)?;
    if unsafe { libc::ioctl(to.as_raw_fd(), FICLONE as _, from.as_raw_fd()) } == 0 {
        return Ok(from.metadata()?.len());
    }
    drop(to);
    let _ = std::fs::remove_file(target);
    std::fs::copy(source, target)
}

async fn send(drive: &Arc<Drive>, job: &Job, snapshot: &std::path::Path, size: u64, content: String) -> Result<Outcome, String> {
    let uri = drive.uri_of(&job.path).map_err(|e| format!("{e:?}"))?;
    take_back_uploads(drive, job, &uri).await?;
    if job.recovered && job.remote.is_some() {
        // Changed and open when the app ended: maybe half written, never over the server file.
        return conflict_copy(drive, job, snapshot, size).await;
    }
    let result = upload_to(drive, &uri, snapshot, size, job.mtime, job.remote.as_ref(), Some(&content)).await;
    match result {
        Ok(session) => {
            let info = file_info(drive, &uri).await?;
            if upload_is_current(session.credential().entity_id.as_deref(), &info) {
                Ok(Outcome::Uploaded(info))
            } else {
                // Another device saved right after: ours is an older version on the server.
                forget_session(drive, &session);
                Ok(Outcome::ConflictCopy(info, String::new()))
            }
        }
        Err(e) if is_conflict_error(&e) => {
            let info = file_info(drive, &uri).await?;
            let previous = job.remote.as_ref().map_or("", |remote| remote.version.as_str());
            let own = own_upload(&drive.inventory, &drive.info.id, &uri, &info, previous);
            if own.as_ref().is_some_and(|session| session.content.as_ref() == Some(&content))
                || same_content(&drive.client, &uri, &info, snapshot, size).await.unwrap_or(false)
            {
                // A lost answer to our own upload, or the same bytes: no conflict.
                return Ok(Outcome::Uploaded(info));
            }
            // Other content goes over that version only in the very file the change started from.
            // (Which one a new file became is not known if the answer got lost: a conflict copy.)
            if own.is_some() && job.remote.as_ref().is_some_and(|remote| is_same_file(Some(&remote.id), &info)) {
                return Ok(Outcome::Earlier(info));
            }
            conflict_copy(drive, job, snapshot, size).await
        }
        Err(e) => Ok(Outcome::Retry(failed(drive, e))),
    }
}

async fn upload_to(
    drive: &Arc<Drive>,
    uri: &str,
    snapshot: &std::path::Path,
    size: u64,
    mtime: i64,
    base: Option<&Remote>,
    content: Option<&str>,
) -> anyhow::Result<UploadSession> {
    let uploader = Uploader::new(drive.client.clone(), drive.inventory.clone(), UploaderConfig::default());
    uploader.upload(upload_params(drive, uri, snapshot, size, mtime, base, content), NoProgress).await
}

fn upload_params(
    drive: &Drive,
    uri: &str,
    snapshot: &std::path::Path,
    size: u64,
    mtime: i64,
    base: Option<&Remote>,
    content: Option<&str>,
) -> UploadParams {
    UploadParams {
        local_path: snapshot.to_path_buf(),
        remote_uri: uri.to_string(),
        file_size: size,
        mime_type: None,
        last_modified: Some(mtime * 1000),
        overwrite: base.is_some(),
        previous_version: base.map(|b| b.version.clone()).unwrap_or_default(),
        file_id: base.map(|b| b.id.clone()).filter(|id| !id.is_empty()),
        content: content.map(str::to_string),
        session_id: snapshot_of(snapshot).map(|(_, id)| id.to_string()),
        task_id: format!("vfs-{}", uuid::Uuid::new_v4().simple()),
        drive_id: drive.info.id.clone(),
    }
}

fn forget_session(drive: &Drive, session: &UploadSession) {
    if let Err(e) = drive.inventory.delete_upload_session(&session.id) {
        tracing::warn!(target: "vfs", error = %e, "Failed to delete an upload session");
    }
}

async fn file_info(drive: &Arc<Drive>, uri: &str) -> Result<FileResponse, String> {
    drive
        .client
        .get_file_info(&GetFileInfoService { uri: Some(uri.to_string()), id: None, extended: None, folder_summary: None })
        .await
        .map_err(|e| {
            drive.note_failure(super::drive::errno_of(&e));
            format!("{e}")
        })
}

async fn conflict_copy(drive: &Arc<Drive>, job: &Job, snapshot: &std::path::Path, size: u64) -> Result<Outcome, String> {
    let name = job.path.rsplit('/').next().unwrap_or(&job.path);
    let mark = mark_of(drive, &job.cell.key());
    // One whose end is not known goes on under its name, so there are not two of them.
    let begun = std::fs::read_to_string(&mark).ok();
    let at = |copy: &str| {
        let path = names::join(names::parent_of(&job.path), copy);
        drive.uri_of(&path).map(|uri| (path, uri)).map_err(|e| format!("{e:?}"))
    };
    let (mut copy, mut copy_uri) = at(begun.as_deref().unwrap_or(&names::conflict_name(name)))?;
    let mut made = false;
    if begun.is_some() {
        let request = GetFileInfoService { uri: Some(copy_uri.clone()), id: None, extended: None, folder_summary: None };
        let there = drive.client.get_file_info(&request).await;
        match there.map_err(anyhow::Error::from) {
            Ok(info) if same_content(&drive.client, &copy_uri, &info, snapshot, size).await.map_err(|e| failed(drive, e))? => {
                if let Some(session) = sent_version(&drive.inventory, &drive.info.id, &info) {
                    forget_session(drive, &session);
                }
                made = true;
            }
            // Another content, so not the copy of this one.
            Ok(_) => (copy, copy_uri) = at(&names::conflict_name(name))?,
            Err(e) if is_temporary(&e) => return Err(failed(drive, e)),
            Err(_) => {}
        }
    }
    if !made {
        let _ = std::fs::write(&mark, copy.rsplit('/').next().unwrap_or(&copy));
        // Another upload session, so another name.
        let id = uuid::Uuid::new_v4().simple();
        let own = snapshot.with_file_name(format!("{}.{id}.copy", job.cell.key()));
        std::fs::rename(snapshot, &own).map_err(|e| format!("conflict copy: {e}"))?;
        let result = upload_to(drive, &copy_uri, &own, size, job.mtime, None, None).await;
        let _ = std::fs::remove_file(&own);
        match result {
            Ok(session) => forget_session(drive, &session),
            Err(e) => return Ok(Outcome::Retry(format!("conflict copy: {}", failed(drive, e)))),
        }
    }
    // The copy shows, whatever becomes of the file itself.
    drive.changed_at(&copy);
    if drive.is_pinned(&copy) {
        drive.pin_wake.notify_one();
    }
    let uri = drive.uri_of(&job.path).map_err(|e| format!("{e:?}"))?;
    let info = file_info(drive, &uri).await?;
    Ok(Outcome::ConflictCopy(info, copy))
}

/// The upload is the server's current version: the local copy becomes its cached copy, unless
/// it was written after the snapshot (`writes`, `None`: it was). Then it stays a change,
/// continuing from the uploaded version. Returns whether the change is done.
fn committed(drive: &Arc<Drive>, ino: u64, info: &FileResponse, writes: Option<u64>) -> bool {
    let done = commit(drive, ino, info, writes);
    // The version is noted: its session has done its work.
    if let Some(session) = sent_version(&drive.inventory, &drive.info.id, info) {
        forget_session(drive, &session);
    }
    // The connection works: offline folders that are not complete are tried again.
    if drive.pins_incomplete.load(Ordering::SeqCst) {
        drive.pin_wake.notify_one();
    }
    done
}

fn commit(drive: &Arc<Drive>, ino: u64, info: &FileResponse, writes: Option<u64>) -> bool {
    let version = info.primary_entity.clone().unwrap_or_default();
    let remote = Remote { id: info.id.clone(), version: version.clone() };
    let key = super::content::clean_key(&info.id, &version);
    let (path, old_key, cell) = {
        let mut tree = drive.tree();
        let path = tree.path(ino).unwrap_or_default();
        let Some(node) = tree.nodes.get_mut(&ino) else { return true };
        let Some(cell) = node.change.as_ref().map(|c| c.cell.clone()) else { return true };
        // Under the tree lock: a write starting a new change waits for this.
        let cleaned = match writes {
            Some(writes) => drive.contents.make_clean(&cell, &info.id, &version, writes),
            None => Ok(None),
        };
        match cleaned {
            Ok(Some(old_key)) => {
                node.change = None;
                node.settled = Some((BootTime::now(), node.remote.replace(remote)));
                node.last_key = None;
                (path, old_key, cell)
            }
            Ok(None) => {
                node.remote = Some(remote);
                if let Some(change) = node.change.as_mut() {
                    change.recovered = false;
                }
                drop(tree);
                cell.lock().remote_len = 0;
                let _ = drive.persist_change(ino);
                return false;
            }
            Err(e) => {
                tracing::warn!(target: "vfs", error = %e, "Failed to keep the uploaded file in the cache");
                node.remote = Some(remote);
                drop(tree);
                cell.lock().remote_len = 0;
                let _ = drive.persist_change(ino);
                return false;
            }
        }
    };
    // Before the lock: this can take a while, and other files are recorded meanwhile.
    let on_disk = cell.on_disk();
    {
        let _one = drive.persist_lock.lock().unwrap_or_else(|e| e.into_inner());
        // Held while the row is written, as in `save_cell`. A copy that was evicted since then (or
        // changed again) gets none: after a restart its chunks would count as loaded.
        let mut state = cell.lock();
        let row = (on_disk && !state.dropped && state.key == key).then(|| state.row());
        if let Err(e) = drive.store.commit_upload(&path, &old_key, &key, row.as_ref()) {
            tracing::warn!(target: "vfs", error = %e, "Failed to record an upload");
        } else if row.is_some() {
            state.saved_map = state.map_changes;
        }
    }
    drive.mark_stale(names::parent_of(&path));
    true
}

/// Our content went to a conflict copy (or is an older version): the file shows the server's
/// current version again, unless it was written after the snapshot (then it stays a change
/// from the old version, so the next upload makes another conflict copy). Returns whether the
/// change is done.
fn reverted(drive: &Arc<Drive>, ino: u64, info: &FileResponse, writes: u64) -> bool {
    let (path, cell) = {
        let mut tree = drive.tree();
        let path = tree.path(ino).unwrap_or_default();
        let Some(node) = tree.nodes.get_mut(&ino) else { return true };
        let Some(cell) = node.change.as_ref().map(|c| c.cell.clone()) else { return true };
        if node.writers > 0 {
            // A program has the file open again: its handle keeps the content. Remember that
            // this content is saved as a copy already; after the close it is not copied again
            // unless it was written.
            if let Some(change) = node.change.as_mut() {
                change.recovered = false;
                change.copied = Some(writes);
            }
            return false;
        }
        if !drive.contents.remove_if_unchanged(&cell, writes) {
            if let Some(change) = node.change.as_mut() {
                change.recovered = false;
            }
            return false;
        }
        node.change = None;
        let before = node.remote.replace(Remote {
            id: info.id.clone(),
            version: info.primary_entity.clone().unwrap_or_default(),
        });
        node.settled = Some((BootTime::now(), before));
        node.size = info.size.max(0) as u64;
        node.last_key = None;
        // A folder took the file's place on the server: the next listing shows it.
        if info.file_type == file_type::FOLDER {
            tree.detach(ino);
        }
        (path, cell)
    };
    let key = cell.key();
    let _ = drive.store.delete_change_of(&path, &key);
    let _ = drive.store.delete_content(&key);
    drive.mark_stale(names::parent_of(&path));
    true
}

/// At start: put the recorded changes back into the tree. A change that was open when the app
/// ended is marked "recovered" (uploaded as a conflict copy). Leftover snapshots are removed.
pub(crate) fn restore(drive: &Arc<Drive>) {
    let rows = drive.store.load_changes().unwrap_or_default();
    // (Their sessions stay: one may have reached the server, see `own_upload`.)
    note_uploads(drive, &rows);
    for row in rows {
        let Some(cell) = drive.contents.get(&row.key) else {
            tracing::warn!(target: "vfs", path = %row.path, "A recorded change has no content, dropped");
            let _ = drive.store.delete_change(&row.path);
            continue;
        };
        let parent_path = names::parent_of(&row.path).to_string();
        let name = row.path.rsplit('/').next().unwrap_or(&row.path).to_string();
        let parent = match ensure_folder(drive, &parent_path) {
            Some(parent) => parent,
            None => {
                tracing::warn!(target: "vfs", path = %row.path, "The folder of a change is unknown, kept for later");
                continue;
            }
        };
        let remote = match (&row.file_id, &row.base) {
            (Some(id), Some(base)) => Some(Remote { id: id.clone(), version: base.clone() }),
            _ => None,
        };
        let recovered = row.open != 0 && remote.is_some();
        let mut tree = drive.tree();
        let existing = file_or_folder(&mut tree, parent, &name, false);
        let ino = match existing {
            Some(ino) => ino,
            None => {
                tree.add(parent, Node::new(parent, &name, false))
            }
        };
        if let Some(node) = tree.nodes.get_mut(&ino) {
            node.remote = remote;
            // The file's own length: writes after the last record count.
            node.size = cell.len();
            node.mtime = std::time::UNIX_EPOCH + Duration::from_secs(row.mtime.max(0) as u64);
            node.change = Some(Change {
                cell,
                local_only: row.local_only != 0,
                due: Some(Instant::now() + super::drive::UPLOAD_DELAY),
                failed: None,
                attempts: 0,
                recovered,
                copied: None,
            });
        }
    }
    drive.upload_wake.notify_one();
}

/// The file (or folder) `name` of a folder. What the server has there of the other kind gives way
/// to a local change, see `apply_listing`.
fn file_or_folder(tree: &mut super::drive::Tree, parent: u64, name: &str, is_dir: bool) -> Option<u64> {
    let child = tree.child(parent, name)?;
    if tree.nodes.get(&child)?.is_dir == is_dir {
        return Some(child);
    }
    tree.detach(child);
    None
}

/// Make the folder at `path` part of the tree, from the store only (the mount must not wait
/// for the server). A folder the store does not know gets a made-up listing, listed from the
/// server before it is first answered.
fn ensure_folder(drive: &Arc<Drive>, path: &str) -> Option<u64> {
    let mut ino = ROOT;
    let mut walked = String::new();
    for part in std::iter::once("").chain(path.split('/').filter(|p| !p.is_empty())) {
        if !part.is_empty() {
            walked = names::join(&walked, part);
            let mut tree = drive.tree();
            ino = match file_or_folder(&mut tree, ino, part, true) {
                Some(child) => child,
                None => tree.add(ino, Node::new(ino, part, true)),
            };
        }
        let has_listing = drive.tree().nodes.get(&ino)?.listing.is_some();
        if !has_listing && !drive.load_stored_listing(ino, &walked) {
            let mut tree = drive.tree();
            tree.nodes.get_mut(&ino)?.listing = Some(super::drive::Listing {
                fresh_at: None,
                children: Default::default(),
                complete: false,
            });
        }
    }
    Some(ino)
}

#[cfg(test)]
#[path = "restart_tests.rs"]
mod restart_tests;
#[cfg(test)]
#[path = "truncate_tests.rs"]
mod truncate_tests;
#[cfg(test)]
#[path = "event_tests.rs"]
mod event_tests;
#[cfg(test)]
#[path = "stop_tests.rs"]
mod stop_tests;
#[cfg(test)]
#[path = "read_tests.rs"]
mod read_tests;
#[cfg(test)]
#[path = "crash_tests.rs"]
mod crash_tests;

#[cfg(test)]
pub(super) mod tests {
    use super::super::{content::Contents, drive::DriveInfo, store::Store};
    use super::*;
    use crate::tasks::fake_server::{FakeServer, ROOT as REMOTE, TOKEN};
    use crate::tasks::sync_tests_linux::inventory;

    /// A drive that is not mounted.
    pub(in crate::vfs) async fn drive(url: &str, dir: &std::path::Path) -> Arc<Drive> {
        drive_with_id(url, dir, uuid::Uuid::new_v4().to_string()).await
    }

    pub(super) async fn drive_with_id(url: &str, dir: &std::path::Path, id: String) -> Arc<Drive> {
        let client = cloudreve_api::Client::new(cloudreve_api::ClientConfig::new(url));
        let far = "2099-01-01T00:00:00Z".to_string();
        let token = cloudreve_api::models::user::Token {
            access_token: TOKEN.into(),
            refresh_token: "r".into(),
            access_expires: far.clone(),
            refresh_expires: far,
        };
        client.set_tokens_with_expiry(&token).await.unwrap();
        let store = Store::open(&dir.join("index.db")).unwrap();
        let (contents, _) = Contents::load(dir.join("content"), store.load_contents().unwrap()).unwrap();
        let info = DriveInfo {
            id,
            mount_point: dir.join("mount"),
            remote_base: REMOTE.into(),
            instance_url: url.into(),
            data_dir: dir.to_path_buf(),
        };
        Arc::new(Drive::new(info, Arc::new(client), inventory(), store, contents, tokio::runtime::Handle::current()))
    }

    /// A local change of `name` at the top of the drive.
    pub(in crate::vfs) fn changed(drive: &Drive, name: &str, base: Option<&str>, text: &str) -> u64 {
        let cell = drive.contents.new_local(name).unwrap();
        std::fs::write(drive.contents.path_of(&cell.key()), text).unwrap();
        let mut node = Node::new(ROOT, name, false);
        node.remote = base.map(|version| Remote { id: format!("id-{name}"), version: version.into() });
        node.change = Some(Change { cell, local_only: false, due: None, failed: None, attempts: 0, recovered: false, copied: None });
        drive.tree().add(ROOT, node)
    }

    pub(super) fn big(letter: &str) -> String {
        letter.repeat(70 * 1024)
    }

    fn chunks(server: &FakeServer) -> usize {
        server.lock().log.iter().filter(|line| line.starts_with("chunk")).count()
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_save_does_not_go_over_a_copy_that_took_the_place() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.put("a.txt", "as it was", "v1");
        server.lock().files.get_mut("a.txt").unwrap().id = "another".into();
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", Some("v1"), "mine");
        upload(&drive, ino).await;
        assert_eq!(server.content("a.txt").as_deref(), Some("as it was"));
        assert_eq!(server.finished().len(), 2, "a conflict copy");
    }

    /// a.txt is replaced by another device right after it was checked, and then renamed over b.txt.
    async fn refused_replace(down: &[&'static str]) -> FakeServer {
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.put("a.txt", "a", "v1");
        server.put("b.txt", "b", "v1");
        let drive = drive(&server.url, dir.path()).await;
        for name in ["a.txt", "b.txt"] {
            let mut node = Node::new(ROOT, name, false);
            node.remote = Some(Remote { id: format!("id-{name}"), version: "v1".into() });
            drive.tree().add(ROOT, node);
        }
        server.lock().replaced_after_info = Some("a.txt".into());
        server.lock().down.extend(down.iter().copied());
        let refused = drive.rename(ROOT, "a.txt", ROOT, "b.txt", false, || false).await;
        assert_eq!(refused, Err(Errno::ENOENT));
        assert_eq!(server.lock().files["a.txt"].id, "another");
        server
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn the_target_of_a_refused_replace_comes_back() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let server = refused_replace(&[]).await;
        assert_eq!(server.lock().files["b.txt"].id, "id-b.txt");
        assert!(server.lock().trash.is_empty());
        assert_eq!(server.lock().log.iter().filter(|line| line.starts_with("restore")).count(), 1);
    }

    /// The program got its answer after b.txt went to the trash and before a.txt was renamed.
    #[tokio::test(flavor = "multi_thread")]
    async fn the_target_of_a_replace_that_ran_out_of_time_comes_back() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        for restored in [true, false] {
            let dir = tempfile::tempdir().unwrap();
            let server = FakeServer::start().await;
            server.put("a.txt", "a", "v1");
            server.put("b.txt", "b", "v1");
            let drive = drive(&server.url, dir.path()).await;
            drive.refresh_now(ROOT).await.unwrap();
            if !restored {
                server.lock().down.insert("restore");
            }
            let late = drive.rename(ROOT, "a.txt", ROOT, "b.txt", false, || server.count("delete") > 0).await;
            assert_eq!(late, Err(Errno::EIO));
            assert_eq!(server.count("rename"), 0);
            assert_eq!(server.content("a.txt").as_deref(), Some("a"));
            assert_eq!(server.content("b.txt").is_some(), restored);
            assert!(drive.tree().nodes[&ROOT].listing.as_ref().unwrap().fresh_at.is_none());
        }
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_restore_that_fails_leaves_the_target_in_the_trash() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let server = refused_replace(&["restore"]).await;
        assert_eq!(server.lock().trash["b.txt"].id, "id-b.txt");
    }

    #[tokio::test(flavor = "multi_thread")]
    async fn a_finished_upload_whose_answer_got_lost_is_no_conflict() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        server.put("a.txt", "as it was", "v1");
        let drive = drive(&server.url, dir.path()).await;
        let ino = changed(&drive, "a.txt", Some("v1"), &big("a"));
        server.lock().down.insert("info");
        upload(&drive, ino).await;
        assert_eq!(server.content("a.txt"), Some(big("a")));
        assert!(drive.tree().nodes[&ino].change.as_ref().unwrap().failed.is_some());
        // The same content: done, without sending it again.
        server.lock().down.clear();
        upload(&drive, ino).await;
        {
            let tree = drive.tree();
            assert!(tree.nodes[&ino].change.is_none());
            assert_eq!(tree.nodes[&ino].remote.as_ref().unwrap().version, format!("v-{}", server.session(1)));
        }
        assert_eq!(chunks(&server), 1);
        assert!(inventory().upload_sessions(&drive.info.id).unwrap().is_empty());

        // Written again before the next try: it goes on from the version that arrived.
        server.put("b.txt", "as it was", "v1");
        let ino = changed(&drive, "b.txt", Some("v1"), &big("a"));
        server.lock().down.insert("info");
        upload(&drive, ino).await;
        server.lock().down.clear();
        let cell = drive.tree().nodes[&ino].change.as_ref().unwrap().cell.clone();
        std::fs::write(drive.contents.path_of(&cell.key()), big("b")).unwrap();
        cell.lock().writes += 1;
        upload(&drive, ino).await;
        assert!(drive.tree().nodes[&ino].change.as_ref().is_some_and(|change| change.failed.is_none()));
        upload(&drive, ino).await;
        assert!(drive.tree().nodes[&ino].change.is_none());
        assert_eq!(server.content("b.txt"), Some(big("b")));
        assert_eq!(server.finished(), ["a.txt", "b.txt"], "no conflict copy");
        assert!(inventory().upload_sessions(&drive.info.id).unwrap().is_empty());

        // What another device saved is kept apart.
        server.put("c.txt", &big("c"), "v2");
        let ino = changed(&drive, "c.txt", Some("v1"), &big("d"));
        upload(&drive, ino).await;
        assert_eq!(server.finished().len(), 4);
        assert_eq!(server.content("c.txt"), Some(big("c")));
    }

    /// A copy made on the server has the very version this PC's upload made.
    #[tokio::test(flavor = "multi_thread")]
    async fn a_copy_on_the_server_is_not_taken_for_an_upload_of_this_pc() {
        let _working = crate::activity::WORKING_TESTS.read().await;
        let dir = tempfile::tempdir().unwrap();
        let server = FakeServer::start().await;
        let drive = drive(&server.url, dir.path()).await;
        let a = changed(&drive, "a.txt", None, &big("a"));
        server.lock().down.insert("info");
        upload(&drive, a).await;
        server.lock().down.clear();
        server.copy("a.txt", "b.txt");
        let b = changed(&drive, "b.txt", None, &big("b"));
        upload(&drive, b).await;
        assert_eq!(server.content("b.txt"), Some(big("a")));
        assert_eq!(server.finished().len(), 3, "a conflict copy");
        upload(&drive, a).await;
        assert!(drive.tree().nodes[&a].change.is_none());
        assert_eq!(server.finished().len(), 3);

        // Nor one that was put in the place of the file.
        server.put("c.txt", "as it was", "v1");
        let c = changed(&drive, "c.txt", Some("v1"), &big("a"));
        server.lock().down.insert("info");
        upload(&drive, c).await;
        server.lock().down.clear();
        server.copy("c.txt", "c.txt");
        let cell = drive.tree().nodes[&c].change.as_ref().unwrap().cell.clone();
        std::fs::write(drive.contents.path_of(&cell.key()), big("b")).unwrap();
        cell.lock().writes += 1;
        upload(&drive, c).await;
        assert_eq!(server.content("c.txt"), Some(big("a")));
        assert_eq!(server.finished().len(), 5, "a conflict copy");
        let copies = server.lock().files.values().filter(|file| file.content == big("b")).count();
        assert_eq!(copies, 2);
    }
}
