use std::{
    collections::HashMap,
    path::{Path, PathBuf},
    str::FromStr,
    sync::{Arc, Mutex},
    time::{Duration, Instant, SystemTime},
};


use crate::{
    drive::{case::FILE_ID_KEY, placeholder::CrPlaceholder, sync_folder::SyncFolder, utils::local_path_to_cr_uri},
    inventory::{FileMetadata, InventoryDb},
    tasks::queue::QueuedTask,
    uploader::{ProgressCallback, ProgressUpdate, UploadParams, UploadSession, Uploader, UploaderConfig},
};
use anyhow::{Context, Result};
use bytes::Bytes;
use cloudreve_api::{
    ApiError, Client,
    api::ExplorerApi,
    error::ErrorCode,
    models::explorer::{CreateFileService, FileResponse, FileUpdateService, file_type},
};
use dashmap::DashMap;
use tokio_util::sync::CancellationToken;
use tracing::{debug, info, warn};
use uuid::Uuid;

use super::types::TaskProgress;

/// Progress reporter that updates task progress in-memory via a DashMap reference.
/// Does NOT persist to inventory - only keeps in-memory for real-time queries.
pub struct InMemoryProgressReporter {
    task_id: String,
    progress_map: Arc<DashMap<String, TaskProgress>>,
}

impl InMemoryProgressReporter {
    pub fn new(task_id: String, progress_map: Arc<DashMap<String, TaskProgress>>) -> Self {
        Self {
            task_id,
            progress_map,
        }
    }
}

impl ProgressCallback for InMemoryProgressReporter {
    fn on_progress(&self, update: ProgressUpdate) {
        if let Some(mut entry) = self.progress_map.get_mut(&self.task_id) {
            entry.update_from_progress(&update);
        }
    }
}

pub struct UploadTask<'a> {
    inventory: Arc<InventoryDb>,
    cr_client: Arc<Client>,
    drive_id: &'a str,
    sync_path: PathBuf,
    remote_base: String,
    task: &'a QueuedTask,
    local_file: Option<CrPlaceholder>,
    inventory_meta: Option<FileMetadata>,
    cancel_token: CancellationToken,
    /// Reference to the in-memory progress map for real-time progress updates
    progress_map: Arc<DashMap<String, TaskProgress>>,
    folder: Arc<SyncFolder>,
    /// Fylvo: size and last write time of the file when its upload started.
    started: Option<ContentState>,
    /// Fylvo (Linux): the file's state when its upload started, with the inode. It becomes the
    /// local state of the row when the upload is done and the file did not change meanwhile.
    #[cfg(target_os = "linux")]
    started_stamp: Option<crate::drive::local_linux::LocalStamp>,
    /// Fylvo: the file changed while it was uploaded; it needs another upload.
    changed_meanwhile: bool,
}

impl<'a> UploadTask<'a> {
    pub fn new(
        inventory: Arc<InventoryDb>,
        cr_client: Arc<Client>,
        drive_id: &'a str,
        task: &'a QueuedTask,
        sync_path: PathBuf,
        remote_base: String,
        progress_map: Arc<DashMap<String, TaskProgress>>,
        folder: Arc<SyncFolder>,
    ) -> Self {
        Self {
            inventory,
            cr_client,
            drive_id,
            local_file: None,
            inventory_meta: None,
            task,
            sync_path,
            remote_base,
            cancel_token: CancellationToken::new(),
            progress_map,
            folder,
            started: None,
            #[cfg(target_os = "linux")]
            started_stamp: None,
            changed_meanwhile: false,
        }
    }

    /// Whether the file changed while it was uploaded (see `file_uploaded`).
    pub fn changed_meanwhile(&self) -> bool {
        self.changed_meanwhile
    }

    /// Set the cancellation token
    pub fn with_cancel_token(mut self, token: CancellationToken) -> Self {
        self.cancel_token = token;
        self
    }

    // Upload a local file/folder to cloud
    pub async fn execute(&mut self) -> Result<()> {
        // Fylvo (Linux): nothing behind a symlink or in another file system is uploaded.
        #[cfg(target_os = "linux")]
        if crate::drive::local_linux::is_foreign_below(&self.task.payload.local_path, &self.sync_path) {
            info!(target: "tasks::upload", local_path = %self.task.payload.local_path_display(), "Behind a symlink or mount point, not uploaded");
            return Ok(());
        }
        // Get local file info
        let placeholder_file = CrPlaceholder::new(
            &self.task.payload.local_path,
            self.sync_path.clone(),
            Uuid::from_str(self.drive_id)?,
        );
        if !placeholder_file.local_file_info.exists {
            info!(
                target: "tasks::upload",
                task_id = %self.task.task_id,
                local_path = %self.task.payload.local_path_display(),
                "Local file does not exist, skipping upload"
            );
            return Ok(());
        }

        if placeholder_file.local_file_info.in_sync()
            && !placeholder_file.local_file_info.is_directory()
        {
            info!(
                target: "tasks::upload",
                task_id = %self.task.task_id,
                local_path = %self.task.payload.local_path_display(),
                "Local file is in sync, skipping upload"
            );
            return Ok(());
        }

        let is_directory = placeholder_file.local_file_info.is_directory;
        self.local_file = Some(placeholder_file);
        forget_conflict(&self.task.payload.local_path);

        // Get inventory meta
        let path_str = self
            .task
            .payload
            .local_path
            .to_str()
            .context("failed to get local path as str")?;
        self.inventory_meta = self
            .inventory
            .query_by_path(path_str)
            .context("failed to get inventory meta")?;

        // clear file error state
        // Mark file as error state
        if let Err(e) = self
            .local_file
            .as_mut()
            .unwrap()
            .update_sync_error_state(false)
        {
            warn!(target: "tasks::upload", task_id = %self.task.task_id, local_path = %self.task.payload.local_path_display(), error = ?e, "Failed to clear sync error state");
        }

        // Fylvo: size and write time as the file has them now, read through a handle after the
        // error state is cleared, right before the content is read. The upload sends exactly
        // this size, and the change check in `file_uploaded` compares with it.
        let mut file_size = 0;
        if !is_directory {
            let started = match try_content_state(&self.task.payload.local_path) {
                Ok(started) => started,
                Err(err) => return self.handle_error(Err(err.into())).await,
            };
            file_size = started.0;
            let info = &mut self.local_file.as_mut().unwrap().local_file_info;
            info.file_size = Some(started.0);
            info.last_modified = Some(started.1);
            self.started = Some(started);
            #[cfg(target_os = "linux")]
            {
                self.started_stamp =
                    crate::drive::local_linux::LocalStamp::of_path(&self.task.payload.local_path);
            }
        }

        // Handle empty files and directories separately
        let known_version = self.inventory_meta.as_ref().is_some_and(|row| !row.etag.is_empty());
        let upload_res = match (is_directory, file_size == 0, !known_version) {
            (true, _, _) => self.create_empty_file_or_folder().await,
            (false, true, true) => self.create_empty_file_or_folder().await,
            (false, true, false) => self.clear_file_content().await,
            (false, false, _) => self.upload_file_with_uploader().await,
        };

        let upload_res = match upload_res {
            Err(e) if !is_directory && is_conflict_error(&e) => self.refused(e).await,
            result => result,
        };

        self.handle_error(upload_res).await
    }

    /// Fylvo: the server refused the upload as a conflict. It is none if the answer to an earlier
    /// upload of the file got lost, or both sides have the same bytes.
    async fn refused(&mut self, refusal: anyhow::Error) -> Result<()> {
        let (file, own, same) = match self.compare_with_server().await {
            Ok(compared) => compared,
            // No answer now: whether it is one shows the next try.
            Err(unknown) if is_temporary(&unknown) => return Err(unknown),
            Err(_) => return Err(refusal),
        };
        if own.is_none() && !same {
            return Err(refusal);
        }
        self.file_uploaded(&file, same)?;
        if let Some(session) = own {
            self.forget_session(&session);
        }
        Ok(())
    }

    /// Fylvo: the version an upload made is noted: its session has done its work.
    fn forget_session(&self, session: &UploadSession) {
        let forgotten = self
            .inventory
            .delete_upload_session(&session.id)
            .and_then(|()| self.inventory.batch_delete_upload_session_by_path(&[&session.local_path]));
        if let Err(e) = forgotten {
            warn!(target: "tasks::upload", task_id = %self.task.task_id, error = ?e, "Failed to delete the upload session");
        }
    }

    /// Fylvo: what tells the content that is uploaded from any other content of the file.
    fn content(&self) -> Option<String> {
        #[cfg(target_os = "linux")]
        return self.started_stamp.map(|stamp| stamp.encode());
        #[cfg(not(target_os = "linux"))]
        self.started.and_then(|(size, modified)| {
            let modified = modified.duration_since(SystemTime::UNIX_EPOCH).ok()?;
            Some(format!("{size}:{}", modified.as_nanos()))
        })
    }

    /// Fylvo: the server's file, the upload of this PC that made it (if it is one), and whether
    /// it has the content that is here.
    async fn compare_with_server(&self) -> Result<(FileResponse, Option<UploadSession>, bool)> {
        let path = &self.task.payload.local_path;
        let uri = local_path_to_cr_uri(path.clone(), self.sync_path.clone(), self.remote_base.clone())?
            .to_string();
        let file = self
            .cr_client
            .get_file_info(&cloudreve_api::models::explorer::GetFileInfoService {
                uri: Some(uri.clone()),
                id: None,
                extended: None,
                folder_summary: None,
            })
            .await?;
        let (size, _) = self.started.context("not a file")?;
        let previous = self.inventory_meta.as_ref().map_or("", |row| row.etag.as_str());
        let own = own_upload(&self.inventory, self.drive_id, &uri, &file, previous);
        let sent = own.as_ref().and_then(|session| session.content.clone());
        let same = (sent.is_some() && sent == self.content())
            || same_content(&self.cr_client, &uri, &file, path, size).await?;
        // Other content goes over that version only in the very file this one was synced with.
        let known = self.inventory_meta.as_ref().and_then(|row| row.metadata.get(FILE_ID_KEY));
        let own = own.filter(|_| same || is_same_file(known, &file));
        Ok((file, own, same))
    }

    async fn handle_error(&mut self, r: Result<()>) -> Result<()> {
        let path = &self.task.payload.local_path;
        match r {
            Ok(()) => Ok(()),
            // Fylvo: cancelled for a rename, a deletion or a download: not a failure.
            Err(e) if self.cancel_token.is_cancelled() => Err(e),
            Err(e) => {
                // Fylvo: a refused name (40905) can pass with a case rename any moment, any
                // other failure waits before the sync tries the file again.
                // Saved again while the server refused what was there at the start: the newer
                // content has not failed yet.
                if !crate::drive::case::is_name_case_taken(&e) {
                    let changed = self.started.is_some() && content_state(path) != self.started;
                    note_failure(path, &e, changed);
                }
                if is_conflict_error(&e) {
                    warn!(
                        target: "tasks::upload",
                        task_id = %self.task.task_id,
                        local_path = %self.task.payload.local_path_display(),
                        "Conflict detected, server has newer version or object exists"
                    );
                }

                // Fylvo: the server has the name in other upper/lower case. Tried again only
                // when the file or the sync changes it, never in a loop.
                crate::drive::case::report_name_case_taken(&self.task.payload.local_path, &e);

                // Mark file as error state
                if let Err(e) = self
                    .local_file
                    .as_mut()
                    .unwrap()
                    .update_sync_error_state(true)
                {
                    warn!(target: "tasks::upload", task_id = %self.task.task_id, local_path = %self.task.payload.local_path_display(), error = ?e, "Failed to update sync error state");
                }
                Err(e)
            }
        }
    }

    /// The file this one was last synced with.
    fn file_id(&self) -> Option<String> {
        let row = self.inventory_meta.as_ref()?;
        row.metadata.get(FILE_ID_KEY).filter(|id| !id.is_empty()).cloned()
    }

    async fn clear_file_content(&mut self) -> Result<()> {
        info!(
            target: "tasks::upload",
            task_id = %self.task.task_id,
            local_path = %self.task.payload.local_path_display(),
            "Clearing file content with update request"
        );

        let uri = local_path_to_cr_uri(
            self.task.payload.local_path.clone(),
            self.sync_path.clone(),
            self.remote_base.clone(),
        )
        .context("failed to convert local path to cloudreve uri")?
        .to_string();
        let etag = self.inventory_meta.as_ref().unwrap().etag.clone();
        let res = self
            .cr_client
            .update_file(
                &FileUpdateService {
                    uri,
                    previous: Some(etag),
                    file_id: self.file_id(),
                },
                Bytes::new(),
            )
            .await;

        match res {
            Ok(file) => self.file_uploaded(&file, true),
            Err(e) => Err(e.into()),
        }
    }

    /// Upload a file using the new uploader module
    async fn upload_file_with_uploader(&mut self) -> Result<()> {
        let local_file = self.local_file.as_ref().unwrap();
        let file_size = local_file.local_file_info.file_size.unwrap_or(0);

        info!(
            target: "tasks::upload",
            task_id = %self.task.task_id,
            local_path = %self.task.payload.local_path_display(),
            file_size = file_size,
            "Starting file upload"
        );

        // Get remote URI
        let uri = local_path_to_cr_uri(
            self.task.payload.local_path.clone(),
            self.sync_path.clone(),
            self.remote_base.clone(),
        )
        .context("failed to convert local path to cloudreve uri")?
        .to_string();

        let previous_version = self.inventory_meta.as_ref()
            .map(|meta| meta.etag.clone()).unwrap_or_default();

        let params = UploadParams {
            local_path: self.task.payload.local_path.clone(),
            remote_uri: uri,
            file_size,
            mime_type: None, // Could be detected from file extension
            // Fylvo: a time before 1970 (valid on Windows) is not sent instead of a panic.
            last_modified: local_file
                .local_file_info
                .last_modified
                .and_then(|t| t.duration_since(SystemTime::UNIX_EPOCH).ok())
                .map(|t| t.as_millis() as i64),
            file_id: self.file_id().filter(|_| !previous_version.is_empty()),
            overwrite: !previous_version.is_empty(),
            previous_version,
            content: self.content(),
            session_id: None,
            task_id: self.task.task_id.clone(),
            drive_id: self.drive_id.to_string(),
        };

        // Create uploader configuration
        let config = UploaderConfig {
            folder: Some(self.folder.clone()),
            ..Default::default()
        };

        // Create uploader
        let uploader = Uploader::new(self.cr_client.clone(), self.inventory.clone(), config)
            .with_cancel_token(self.cancel_token.clone());

        // Create in-memory progress reporter (does not persist to inventory)
        let progress = InMemoryProgressReporter::new(
            self.task.task_id.clone(),
            Arc::clone(&self.progress_map),
        );

        // Execute upload
        let session = uploader
            .upload(params, progress)
            .await
            .context("failed to upload file")?;

        // Update local file placeholder status after successful upload
        self.finalize_upload(session.credential().entity_id.clone()).await?;
        self.forget_session(&session);

        Ok(())
    }

    /// Finalize upload by updating local file placeholder. `created` is the version the upload
    /// made, if the server named it.
    async fn finalize_upload(&mut self, created: Option<String>) -> Result<()> {
        // Get file info from server to confirm upload
        let uri = local_path_to_cr_uri(
            self.task.payload.local_path.clone(),
            self.sync_path.clone(),
            self.remote_base.clone(),
        )
        .context("failed to convert local path to cloudreve uri")?
        .to_string();

        let file_info = self
            .cr_client
            .get_file_info(&cloudreve_api::models::explorer::GetFileInfoService {
                uri: Some(uri),
                id: None,
                extended: None,
                folder_summary: None,
            })
            .await
            .context("failed to get file info after upload")?;

        // Fylvo: another device may have saved a newer version right after this upload. Its
        // version must not be taken for this file's content: that would mark the local file
        // in sync with bytes it does not have. Handled as a conflict instead.
        if !upload_is_current(created.as_deref(), &file_info) {
            return Err(anyhow::Error::new(ApiError::ApiError {
                code: ErrorCode::StaleVersion as i32,
                message: "another version was saved right after this upload".to_string(),
                error_detail: None,
                correlation_id: None,
                aggregated_errors: None,
            }));
        }

        self.file_uploaded(&file_info, true)
            .context("failed to commit uploaded file")?;
        Ok(())
    }

    async fn create_empty_file_or_folder(&mut self) -> Result<()> {
        info!(
            target: "tasks::upload",
            task_id = %self.task.task_id,
            local_path = %self.task.payload.local_path_display(),
            "Creating empty file/folder"
        );
        let local_file = &self.local_file.as_ref().unwrap().local_file_info;
        let uri = local_path_to_cr_uri(
            self.task.payload.local_path.clone(),
            self.sync_path.clone(),
            self.remote_base.clone(),
        )
        .context("failed to convert local path to cloudreve uri")?
        .to_string();

        debug!(target: "tasks::upload", task_id = %self.task.task_id, local_path = %self.task.payload.local_path_display(), uri = %uri, "Send test toast");

        // Create file in remote
        let res = self
            .cr_client
            .create_file(&CreateFileService {
                uri,
                file_type: if local_file.is_directory {
                    "folder".to_string()
                } else {
                    "file".to_string()
                },
                err_on_conflict: Some(!local_file.is_directory),
                metadata: None,
            })
            .await;
        match res {
            Ok(folder) => self.file_uploaded(&folder, true),
            Err(e) => Err(e.into()),
        }
    }

    /// The server has `file` from this PC. `same`: with the content the upload started with, not
    /// with an earlier one.
    fn file_uploaded(&mut self, file: &FileResponse, same: bool) -> Result<()> {
        info!(
            target: "tasks::upload",
            task_id = %self.task.task_id,
            local_path = %self.task.payload.local_path_display(),
            "File uploaded"
        );

        self.local_file = Some(
            self.local_file
                .take()
                .unwrap()
                .with_mark_no_children(file.file_type == file_type::FOLDER)
                .with_remote_file(file),
        );

        // Fylvo: saved again while it was uploaded. Marking it in sync would take the newer
        // bytes for the uploaded version, and they would never reach the server. The server's
        // new version goes to the inventory only; the queue uploads the file again, a few
        // times in a row at most (a file written to all the time would else make versions
        // without end; after that the sync tries it again later).
        let path = &self.task.payload.local_path;
        // Fylvo (Linux): also replaced by another file with the same size and time (a new
        // inode) counts as changed.
        #[cfg(target_os = "linux")]
        let replaced = self.started.is_some()
            && crate::drive::local_linux::LocalStamp::of_path(path) != self.started_stamp;
        #[cfg(not(target_os = "linux"))]
        let replaced = false;
        let replaced = replaced || !same || !self.folder.is_original();
        if self.started.is_some() && (content_state(path) != self.started || replaced) {
            self.local_file
                .as_ref()
                .unwrap()
                .commit_inventory_only(&self.inventory)
                .context("failed to commit uploaded version")?;
            self.changed_meanwhile = true;
            info!(
                target: "tasks::upload",
                task_id = %self.task.task_id,
                local_path = %self.task.payload.local_path_display(),
                "File changed during the upload"
            );
            return Ok(());
        }

        // Fylvo: noted as just uploaded before it is marked in sync, so a delayed delete event
        // handled in between never takes the in-sync file for one the sync put back.
        forget_uploads(path);
        // Fylvo (Linux): the uploaded content is the file as it was at the start.
        #[cfg(target_os = "linux")]
        if let Some(stamp) = self.started_stamp {
            let placeholder = self.local_file.take().unwrap().with_local_stamp(stamp);
            self.local_file = Some(placeholder);
        }
        if let Err(err) = self.local_file.as_mut().unwrap().commit(self.inventory.clone()) {
            // Fylvo: the server has the new version either way. Without it in the inventory
            // the next upload would name the old one and conflict with this PC's own upload.
            let _ = self.local_file.as_ref().unwrap().commit_inventory_only(&self.inventory);
            return Err(err.context("failed to commit placeholder"));
        }

        self.local_file
            .as_mut()
            .unwrap()
            .update_sync_error_state(false)
            .context("failed to clear sync error state")?;
        Ok(())
    }
}

/// Size and last write time of a file, read through a handle (the folder entry that
/// `LocalFileInfo` reads may lag behind a writer that keeps the file open). Opening without
/// data access does not download an online-only file.
pub(crate) type ContentState = (u64, SystemTime);

pub(crate) fn content_state(path: &Path) -> Option<ContentState> {
    try_content_state(path).ok()
}

fn try_content_state(path: &Path) -> std::io::Result<ContentState> {
    let meta = std::fs::metadata(path)?;
    Ok((meta.len(), meta.modified()?))
}

/// How long the sync waits before it tries again a file whose upload failed.
pub(crate) const RETRY_FAILED_AFTER: Duration = Duration::from_secs(10 * 60);

/// How often in a row a file changed during its upload is uploaded again at once.
const MAX_UPLOADS_AGAIN: u32 = 3;

/// How long an upload refused with 40905 waits before it is tried again.
const NAME_TAKEN_RETRY: Duration = Duration::from_secs(90);

/// Recent upload trouble of a path.
#[derive(Default)]
struct Recent {
    failed_until: Option<Instant>,
    temporary_failures: usize,
    /// The last upload failed on the way.
    temporary: bool,
    /// The server refused the last upload: it has another version, or another file of this name.
    conflict: bool,
    uploads_again: u32,
    name_retries: u32,
    uploaded_at: Option<Instant>,
}

/// By path, folded as NTFS compares names (a file may be asked for in another spelling).
static RECENT: Mutex<Option<HashMap<String, Recent>>> = Mutex::new(None);

fn with_recent<T>(path: &Path, f: impl FnOnce(&mut Recent) -> T) -> T {
    let mut recent = RECENT.lock().unwrap();
    let key = crate::drive::case::disk_key(&path.to_string_lossy());
    f(recent.get_or_insert_with(HashMap::new).entry(key).or_default())
}

/// Waits between uploads that failed on the way.
const RETRY_SECS: [u64; 5] = [60, 120, 300, 600, 1800];

/// How long an upload the server refused (quota, size, rights) waits before it is tried again.
/// Not for ever: space can be freed and rights given.
const RETRY_REFUSED: Duration = Duration::from_secs(60 * 60);

/// An upload of `path` failed. `changed`: the file is not the one that was sent any more.
pub(super) fn note_failure(path: &Path, error: &anyhow::Error, changed: bool) {
    with_recent(path, |recent| {
        recent.conflict = is_conflict_error(error);
        recent.temporary = !recent.conflict && is_temporary(error);
        let delay = if recent.conflict {
            RETRY_FAILED_AFTER
        } else if recent.temporary {
            recent.temporary_failures += 1;
            Duration::from_secs(RETRY_SECS[(recent.temporary_failures - 1).min(RETRY_SECS.len() - 1)])
        } else if changed {
            Duration::from_secs(RETRY_SECS[0])
        } else {
            RETRY_REFUSED
        };
        recent.failed_until = Some(Instant::now() + delay);
    });
}

/// How long a failed upload waits before it is tried again by itself.
pub(crate) fn automatic_retry_after(path: &Path) -> Duration {
    with_recent(path, |recent| recent.failed_until)
        .map(|until| until.saturating_duration_since(Instant::now()))
        .filter(|wait| !wait.is_zero())
        .unwrap_or(Duration::from_secs(RETRY_SECS[0]))
}

/// Whether the server refused the last upload of `path` as a conflict (see `is_conflict_error`),
/// and no upload was tried since.
pub(crate) fn refused_as_conflict(path: &Path) -> bool {
    with_recent(path, |recent| recent.conflict)
}

pub(crate) fn forget_conflict(path: &Path) {
    with_recent(path, |recent| recent.conflict = false);
}

/// Whether an upload failed on the way: the network, a locked file, a server or proxy in trouble,
/// a sign-in that is needed first. What the server refuses as it is comes back as an answer.
pub(crate) fn is_temporary(error: &anyhow::Error) -> bool {
    error.chain().any(|cause| {
        if let Some(http) = cause.downcast_ref::<reqwest::Error>() {
            return http.status().is_none_or(cloudreve_api::error::is_temporary_http_status);
        }
        match cause.downcast_ref::<ApiError>() {
            // 409: changed under the lock, 40011: the upload session is gone, 5xxxx: server errors.
            Some(ApiError::ApiError { code, .. }) => {
                matches!(code, 408 | 409 | 429 | 500 | 502 | 503 | 504 | 40011 | 50000..=59999)
            }
            Some(ApiError::BatchError { .. } | ApiError::InvalidUrl(_)) => false,
            Some(ApiError::RequestError(_)) => false, // its cause comes next
            Some(_) => true,
            None => cause.is::<std::io::Error>(),
        }
    })
}

/// What the user reads about a failed transfer; all of it is in the log.
pub(crate) fn failure_text(error: &anyhow::Error) -> String {
    // ERROR_SHARING_VIOLATION, ERROR_LOCK_VIOLATION
    let in_use = cfg!(windows)
        && error.chain().any(|cause| {
            let io = cause.downcast_ref::<std::io::Error>();
            matches!(io.and_then(|io| io.raw_os_error()), Some(32 | 33))
        });
    match in_use {
        true => t!("fileInUse").to_string(),
        false => error.root_cause().to_string(),
    }
}

/// Whether the server's file is the start of an upload that is not finished. (A finished empty
/// file has no such mark, a new version of a file leaves its size.)
pub(crate) fn upload_unfinished(file: &FileResponse) -> bool {
    use cloudreve_api::models::explorer::metadata::UPLOAD_SESSION_ID;
    file.file_type == file_type::FILE
        && file.size == 0
        && file.metadata.as_ref().is_some_and(|marks| marks.contains_key(UPLOAD_SESSION_ID))
}

/// Fylvo: the upload of this PC that made the version the server's file at `uri` has now, if its
/// answer got lost: it went there (a copy has the same version elsewhere), and the file here
/// still has version `previous` ("" for none), as when that upload started.
pub(crate) fn own_upload(
    inventory: &InventoryDb,
    drive: &str,
    uri: &str,
    file: &FileResponse,
    previous: &str,
) -> Option<UploadSession> {
    sent_version(inventory, drive, file)
        .filter(|session| session.remote_uri == uri && session.previous.as_deref() == Some(previous))
}

/// Fylvo: whether the server's file is the one with the id `known`. Not when none is known.
pub(crate) fn is_same_file(known: Option<&String>, file: &FileResponse) -> bool {
    known.is_some_and(|id| !id.is_empty() && *id == file.id)
}

/// Fylvo: the session of the upload that made the version the server's file has now.
pub(crate) fn sent_version(inventory: &InventoryDb, drive: &str, file: &FileResponse) -> Option<UploadSession> {
    let version = file.primary_entity.as_deref().filter(|_| !upload_unfinished(file))?;
    let sessions = inventory.upload_sessions(drive).unwrap_or_else(|e| {
        warn!(target: "tasks::upload", error = ?e, "Failed to read the upload sessions");
        Vec::new()
    });
    sessions.into_iter().find(|session| session.credential().entity_id.as_deref() == Some(version))
}

/// Up to this size the bytes of both sides are compared.
const COMPARE_UP_TO: u64 = if cfg!(test) { 64 * 1024 } else { 64 * 1024 * 1024 };

/// Whether the server's file has exactly the bytes of `local`, `size` long.
pub(crate) async fn same_content(
    client: &Client,
    uri: &str,
    file: &FileResponse,
    local: &Path,
    size: u64,
) -> Result<bool> {
    let is_file = file.file_type == file_type::FILE && !upload_unfinished(file);
    if !is_file || file.size.max(0) as u64 != size || size > COMPARE_UP_TO {
        return Ok(false);
    }
    if size == 0 {
        return Ok(true);
    }
    let mut request = cloudreve_api::models::explorer::FileURLService::default();
    request.uris.push(uri.to_string());
    request.entity = file.primary_entity.clone();
    let answer = client.get_file_url(&request).await?;
    let url = &answer.urls.first().context("no download URL in response")?.url;
    let http = reqwest::Client::builder()
        .connect_timeout(Duration::from_secs(60))
        .timeout(Duration::from_secs(300))
        .build()?;
    // Without the URL, which gives access to the file.
    let download = async { http.get(url).send().await?.error_for_status()?.bytes().await };
    let server = download.await.map_err(reqwest::Error::without_url)?;
    Ok(tokio::fs::read(local).await? == server.as_ref())
}

/// The upload of a path ended in sync: its trouble is forgotten, the time is kept for
/// `uploaded_recently`. Entries with nothing left to tell are dropped.
fn forget_uploads(path: &Path) {
    let mut recent = RECENT.lock().unwrap();
    let recent = recent.get_or_insert_with(HashMap::new);
    recent.retain(|_, entry| {
        entry.failed_until.is_some_and(|until| until > Instant::now())
            || entry.conflict
            || entry.uploads_again > 0
            || entry.name_retries > 0
            || entry.uploaded_at.is_some_and(|at| at.elapsed() < UPLOADED_RECENTLY)
    });
    recent.insert(
        crate::drive::case::disk_key(&path.to_string_lossy()),
        Recent {
            uploaded_at: Some(Instant::now()),
            ..Default::default()
        },
    );
}

/// How long after its upload a file counts as just uploaded by this app.
const UPLOADED_RECENTLY: Duration = Duration::from_secs(60);

/// Whether this app uploaded `path` and marked it in sync less than a minute ago. A deletion
/// reported for it now is older than that upload (a file saved by replacement and uploaded by a
/// sync pass before the delayed delete event came in): the new version is not trashed.
pub(crate) fn uploaded_recently(path: &Path) -> bool {
    with_recent(path, |recent| {
        recent
            .uploaded_at
            .is_some_and(|at| at.elapsed() < UPLOADED_RECENTLY)
    })
}

/// When a file changed during its upload is uploaded again: at once a few times in a row,
/// then after `RETRY_FAILED_AFTER` each time (a file written to all the time makes a version
/// only that often).
pub(crate) fn upload_again_after(path: &Path) -> Duration {
    with_recent(path, |recent| {
        recent.uploads_again += 1;
        if recent.uploads_again <= MAX_UPLOADS_AGAIN {
            Duration::ZERO
        } else {
            // A sync pass waits as well (see `failed_recently`).
            recent.failed_until = Some(Instant::now() + RETRY_FAILED_AFTER);
            RETRY_FAILED_AFTER
        }
    })
}

/// When an upload the server refused with 40905 is tried again: a case rename on its way
/// resolves it (the app tries a waiting rename again after `case::RETRY_DELAY`). A few times
/// only: a real clash of two names stays as it is, with its message.
pub(crate) fn retry_name_taken_after(path: &Path) -> Option<Duration> {
    with_recent(path, |recent| {
        recent.name_retries += 1;
        (recent.name_retries <= MAX_UPLOADS_AGAIN).then_some(NAME_TAKEN_RETRY)
    })
}

/// Try what failed at or under `path` again with the next sync pass: the user asked for it (a
/// sync by hand, a new sign-in), or the connection is back (`on_the_way_only`, which leaves what
/// the server refused).
pub(crate) fn reset_upload_failures(path: &Path, on_the_way_only: bool) {
    let roots = [path.to_path_buf()];
    if let Some(recent) = RECENT.lock().unwrap().as_mut() {
        for (key, state) in recent {
            if !crate::drive::guard::is_under_any_case(Path::new(key), &roots)
                || (on_the_way_only && !state.temporary)
            {
                continue;
            }
            state.failed_until = None;
            if !on_the_way_only {
                state.temporary_failures = 0;
                state.name_retries = 0;
            }
        }
    }
}

/// Whether an upload of `path` failed a moment ago and waits. A sync pass does not send such a
/// file again yet. A change of the file uploads it at once.
pub(crate) fn failed_recently(path: &Path) -> bool {
    with_recent(path, |recent| recent.failed_until.is_some_and(|until| until > Instant::now()))
}

/// Whether an upload failed because the server has another version than the one the file was
/// changed from (40076), or the name is taken (40004). The error may be wrapped in context.
pub(crate) fn is_conflict_error(error: &anyhow::Error) -> bool {
    error.chain().any(|cause| {
        matches!(cause.downcast_ref::<ApiError>(), Some(ApiError::ApiError { code, .. })
            if *code == ErrorCode::StaleVersion as i32 || *code == ErrorCode::ObjectExisted as i32)
    })
}

/// Whether the server's current version of a file is the one an upload created. Unknown when
/// the server did not name the created version (older server): taken as current, as before.
pub(crate) fn upload_is_current(created: Option<&str>, file: &FileResponse) -> bool {
    created.is_none_or(|created| file.primary_entity.as_deref() == Some(created))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn api(code: i32) -> anyhow::Error {
        anyhow::Error::new(ApiError::ApiError {
            code,
            message: String::new(),
            error_detail: None,
            correlation_id: None,
            aggregated_errors: None,
        })
    }

    #[test]
    fn what_the_server_refuses_is_not_temporary() {
        // Rights, quota, size, name, another version.
        for code in [403, 40022, 40049, 40051, 40004, 40076] {
            assert!(!is_temporary(&api(code).context("failed to upload file")), "{code}");
        }
        for code in [429, 503, 409, 40011, 50001, 50010] {
            assert!(is_temporary(&api(code).context("failed to upload file")), "{code}");
        }
        assert!(is_temporary(&ApiError::LoginRequired(String::new()).into()));
        assert!(is_temporary(&ApiError::LockConflict { message: String::new(), detail: None }.into()));
        assert!(is_temporary(&anyhow::Error::new(
            serde_json::from_str::<i32>("<html>").map_err(ApiError::from).unwrap_err()
        )));
        assert!(!is_temporary(&anyhow::anyhow!("HTTP 400 Bad Request")));
    }

    #[test]
    fn a_locked_or_unreadable_file_is_temporary() {
        use std::io::{Error, ErrorKind};
        for kind in [ErrorKind::BrokenPipe, ErrorKind::UnexpectedEof, ErrorKind::PermissionDenied, ErrorKind::TimedOut] {
            let error = anyhow::Error::new(Error::from(kind)).context("failed to open file");
            assert!(is_temporary(&error.context("upload failed")), "{kind:?}");
        }
        // Windows: locked by another program.
        assert!(is_temporary(&Error::from_raw_os_error(32).into()));
        assert!(is_temporary(&Error::from_raw_os_error(33).into()));
    }

    /// The server or a proxy closes the connection: before its answer, in the middle of it, or
    /// answers with something that is none.
    #[tokio::test]
    async fn every_broken_connection_is_temporary() {
        use tokio::io::{AsyncReadExt, AsyncWriteExt};
        for answer in [
            "",
            "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{",
            "HTTP/1.1 200 OK\r\nContent-Length: 6\r\n\r\n<html>",
            "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n",
        ] {
            let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
            let url = format!("http://{}", listener.local_addr().unwrap());
            tokio::spawn(async move {
                loop {
                    let (mut stream, _) = listener.accept().await.unwrap();
                    let _ = stream.read(&mut [0; 4096]).await;
                    let _ = stream.write_all(answer.as_bytes()).await;
                }
            });
            let client = Client::new(cloudreve_api::ClientConfig::new(url));
            let request = cloudreve_api::models::explorer::DeleteUploadSessionService {
                id: "s".into(),
                uri: "u".into(),
            };
            let far = "2099-01-01T00:00:00Z".to_string();
            client
                .set_tokens_with_expiry(&cloudreve_api::models::user::Token {
                    access_token: "e30.eyJzY29wZXMiOlsiYSJdfQ.s".into(),
                    refresh_token: "r".into(),
                    access_expires: far.clone(),
                    refresh_expires: far,
                })
                .await
                .unwrap();
            let error = anyhow::Error::new(client.delete_upload_session(&request).await.unwrap_err());
            assert!(is_temporary(&error), "{answer}: {error:?}");
            let body = futures::stream::iter([Ok(Bytes::from("x")), Err(std::io::Error::other("gone"))]);
            let chunk = client.upload_chunk_stream("s", 0, 2, reqwest::Body::wrap_stream(body)).await;
            let error = anyhow::Error::new(chunk.unwrap_err()).context("failed to upload chunk");
            assert!(is_temporary(&error), "{answer}: {error:?}");
        }
    }

    #[test]
    fn failed_uploads_wait_as_their_failure_asks_for() {
        let secs = |path| automatic_retry_after(path).as_secs_f64().ceil() as u64;
        let offline = || anyhow::Error::new(std::io::Error::from(std::io::ErrorKind::TimedOut));
        // Paths of this system: on Windows the folder test compares with its own separator.
        // (temp_dir() ends in a separator on Windows, a sync folder never does.)
        let root = std::env::temp_dir().join("fylvo-test");
        let path = &root.join("fylvo-test-backoff");
        for wait in [60, 120, 300, 600, 1800, 1800] {
            note_failure(path, &offline(), false);
            assert_eq!(secs(path), wait);
        }
        // Refused: long, but not for ever. Not when the file was saved again meanwhile: the
        // newer content was not refused.
        note_failure(path, &api(40051), false);
        assert_eq!(secs(path), 3600);
        assert!(!refused_as_conflict(path));
        note_failure(path, &api(40051), true);
        assert_eq!(secs(path), 60);
        note_failure(path, &api(40076), true);
        assert_eq!(secs(path), 600);
        assert!(refused_as_conflict(path) && failed_recently(path));
        // A sync by hand does not forget that both sides changed.
        reset_upload_failures(path, true);
        assert!(failed_recently(path), "refused, whether connected or not");
        reset_upload_failures(&root, false);
        assert!(refused_as_conflict(path) && !failed_recently(path));
        // Never at once in a loop.
        assert_eq!(secs(path), 60);
        forget_uploads(path);
        assert!(!refused_as_conflict(path));
        // The connection is back: the next pass takes it, and if it is not, waits go on growing.
        note_failure(path, &offline(), false);
        reset_upload_failures(&root, true);
        assert!(!failed_recently(path));
        note_failure(path, &offline(), false);
        assert_eq!(secs(path), 120);
    }

    #[test]
    fn only_a_new_file_that_is_still_uploading_is_unfinished() {
        let marks = |size, marked: bool| FileResponse {
            file_type: file_type::FILE,
            size,
            primary_entity: Some("v0".into()),
            metadata: marked.then(|| [("sys:upload_session_id".to_string(), "s".to_string())].into()),
            ..Default::default()
        };
        assert!(upload_unfinished(&marks(0, true)));
        // A finished empty file, and a file that gets a new version.
        assert!(!upload_unfinished(&marks(0, false)));
        assert!(!upload_unfinished(&marks(5, true)));
    }

    fn file(primary: Option<&str>) -> FileResponse {
        FileResponse {
            primary_entity: primary.map(str::to_string),
            ..Default::default()
        }
    }

    #[test]
    fn a_file_saved_during_the_upload_counts_as_changed() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("a.txt");
        std::fs::write(&path, "one").unwrap();
        let started = content_state(&path);
        assert!(started.is_some());
        assert_eq!(content_state(&path), started);
        // Written through a handle that stays open: seen before the writer closes it.
        let mut writer = std::fs::OpenOptions::new().append(true).open(&path).unwrap();
        std::io::Write::write_all(&mut writer, b" and more").unwrap();
        assert_ne!(content_state(&path), started);
        drop(writer);
        std::fs::remove_file(&path).unwrap();
        assert_eq!(content_state(&path), None);
    }

    #[test]
    fn a_failed_upload_waits_before_the_sync_tries_it_again() {
        let path = Path::new(r"C:\S\failed.txt");
        assert!(!failed_recently(path));
        note_failure(path, &std::io::Error::new(std::io::ErrorKind::TimedOut, "offline").into(), false);
        assert!(failed_recently(path));
        // The sync may ask with the server's spelling (one file on Windows, another on Linux).
        assert_eq!(failed_recently(Path::new(r"C:\S\Failed.TXT")), cfg!(windows));
        forget_uploads(path);
        assert!(!failed_recently(path));
    }

    #[test]
    fn a_file_just_uploaded_counts_as_such() {
        let path = Path::new(r"C:\S\Book.xlsx");
        assert!(!uploaded_recently(path));
        forget_uploads(path);
        assert!(uploaded_recently(path));
        assert_eq!(uploaded_recently(Path::new(r"C:\S\book.XLSX")), cfg!(windows));
    }

    #[test]
    fn a_file_changed_during_each_upload_is_uploaded_again_at_once_a_few_times_only() {
        let path = Path::new(r"C:\S\busy.log");
        for _ in 0..MAX_UPLOADS_AGAIN {
            assert_eq!(upload_again_after(path), Duration::ZERO);
        }
        assert_eq!(upload_again_after(path), RETRY_FAILED_AFTER);
        assert!(failed_recently(path), "a sync pass waits as well");
        forget_uploads(path);
        assert_eq!(upload_again_after(path), Duration::ZERO);
        forget_uploads(path);
    }

    #[test]
    fn an_upload_refused_with_40905_is_tried_again_a_few_times_only() {
        let path = Path::new(r"C:\S\docs\b.txt");
        for _ in 0..MAX_UPLOADS_AGAIN {
            assert_eq!(retry_name_taken_after(path), Some(NAME_TAKEN_RETRY));
        }
        assert_eq!(retry_name_taken_after(path), None);
        forget_uploads(path);
    }

    #[test]
    fn a_version_saved_right_after_the_upload_is_not_taken_for_it() {
        assert!(upload_is_current(Some("e2"), &file(Some("e2"))));
        // Another device saved e3 after this upload made e2.
        assert!(!upload_is_current(Some("e2"), &file(Some("e3"))));
        assert!(!upload_is_current(Some("e2"), &file(None)));
        // An older server does not name the created version.
        assert!(upload_is_current(None, &file(Some("e3"))));
    }
}
