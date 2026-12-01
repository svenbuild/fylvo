//! File uploader module for Cloudreve sync
//!
//! This module provides chunked file upload functionality with support for
//! multiple storage providers, encryption, resumable uploads, and progress tracking.

mod chunk;
mod encrypt;
mod error;
mod progress;
mod providers;
mod session;

use anyhow::{Context, Result};
pub use chunk::{ChunkProgress, ChunkUploader};
pub use error::{UploadError, UploadResult};
pub use progress::{ProgressCallback, ProgressUpdate};
pub use session::UploadSession;

use crate::drive::sync_folder::SyncFolder;
use crate::inventory::InventoryDb;
use cloudreve_api::{Client as CrClient, api::ExplorerApi};
use reqwest::Client as HttpClient;
use std::path::PathBuf;
use std::sync::Arc;
use std::time::Duration;
use tokio_util::sync::CancellationToken;
use tracing::{debug, error, info, warn};

/// Configuration for the uploader
#[derive(Debug, Clone)]
pub struct UploaderConfig {
    /// Maximum number of retry attempts per chunk
    pub max_retries: u32,
    /// Base delay between retries (exponential backoff)
    pub retry_base_delay: Duration,
    /// Maximum delay between retries
    pub retry_max_delay: Duration,
    /// Request timeout for chunk uploads
    pub request_timeout: Duration,
    /// Fylvo: the sync folder the file is in. Another folder at its path is not read.
    pub folder: Option<Arc<SyncFolder>>,
}

impl Default for UploaderConfig {
    fn default() -> Self {
        Self {
            max_retries: 3,
            retry_base_delay: Duration::from_secs(1),
            retry_max_delay: Duration::from_secs(30),
            request_timeout: Duration::from_secs(60),
            folder: None,
        }
    }
}

/// Parameters for initiating an upload
#[derive(Debug, Clone)]
pub struct UploadParams {
    /// Local file path
    pub local_path: PathBuf,
    /// Remote URI (cloudreve path)
    pub remote_uri: String,
    /// File size in bytes
    pub file_size: u64,
    /// File MIME type (optional)
    pub mime_type: Option<String>,
    /// Last modified timestamp (optional)
    pub last_modified: Option<i64>,
    /// Whether to overwrite existing file (creates new version)
    pub overwrite: bool,
    /// Previous version ETag (optional)
    pub previous_version: String,
    /// Fylvo: the id of the file `previous_version` belongs to, where it is known.
    pub file_id: Option<String>,
    /// Fylvo: what tells the content that is sent from any other content of the file.
    pub content: Option<String>,
    /// Fylvo (Linux): the id the upload session gets, if the caller needs to know it before.
    pub session_id: Option<String>,
    /// Task ID for linking with task queue
    pub task_id: String,
    /// Drive ID
    pub drive_id: String,
}

/// Main uploader struct
pub struct Uploader {
    /// Cloudreve API client for session management
    cr_client: Arc<CrClient>,
    /// HTTP client for direct uploads to storage providers
    http_client: HttpClient,
    /// Inventory database for persisting session state
    inventory: Arc<InventoryDb>,
    /// Uploader configuration
    config: UploaderConfig,
    /// Cancellation token for stopping uploads
    cancel_token: CancellationToken,
}

impl Uploader {
    /// Create a new uploader instance
    pub fn new(
        cr_client: Arc<CrClient>,
        inventory: Arc<InventoryDb>,
        config: UploaderConfig,
    ) -> Self {
        let http_client = HttpClient::builder()
            .connect_timeout(config.request_timeout)
            .build()
            .expect("Failed to create HTTP client");

        Self {
            cr_client,
            http_client,
            inventory,
            config,
            cancel_token: CancellationToken::new(),
        }
    }

    /// Create uploader with a custom cancellation token
    pub fn with_cancel_token(mut self, token: CancellationToken) -> Self {
        self.cancel_token = token;
        self
    }

    /// Upload a file with progress reporting
    ///
    /// This method handles:
    /// - Creating or resuming an upload session
    /// - Splitting the file into chunks
    /// - Uploading chunks with retries
    /// - Reporting progress
    /// - Persisting state for resumability
    /// - Completing the upload
    ///
    /// Returns the session, which names the version (entity) the upload created, if the server
    /// does. Fylvo: the caller deletes it once it has noted that version. If that fails, the
    /// upload is still known for what it is (`own_upload`).
    pub async fn upload<P: ProgressCallback + 'static>(
        &self,
        params: UploadParams,
        progress: P,
    ) -> Result<UploadSession> {
        info!(
            target: "uploader",
            local_path = %params.local_path.display(),
            remote_uri = %params.remote_uri,
            file_size = params.file_size,
            "Starting upload"
        );

        if let Some(session) = self.existing_session(&params) {
            // Fylvo: one that was finished stays: the server refuses the next one, and that this
            // is no conflict shows this session (`own_upload`).
            if self.is_finished(&session).await? {
                info!(target: "uploader", session_id = %session.session_id(), "The upload before this one reached the server");
            } else if session.is_expired() {
                info!(
                    target: "uploader",
                    task_id = %params.task_id,
                    "Existing session expired, will create new one"
                );
                self.cleanup_session(&session).await?;
            } else {
                info!(
                    target: "uploader",
                    session_id = %session.session_id(),
                    "Found existing upload session, removing it"
                );
                self.remove_session(&session).await?;
            }
        }
        let mut session = self.create_session(&params).await?;

        // Create chunk uploader based on policy type
        let chunk_uploader = self.create_chunk_uploader(&session)?;

        // Upload all chunks
        let progress = Arc::new(progress);
        let result = chunk_uploader
            .upload_all(
                &params.local_path,
                &mut session,
                progress,
                // Fylvo: a failed chunk stops the other workers through this token. A child
                // keeps that stop apart from a cancel of the whole task.
                &self.cancel_token.child_token(),
            )
            .await;

        // Complete the upload
        let sent = result.is_ok();
        let result = match result {
            Ok(()) => self.complete_upload(&session).await,
            failed => failed,
        };

        let Err(e) = result else {
            info!(
                target: "uploader",
                local_path = %params.local_path.display(),
                "Upload completed successfully"
            );
            return Ok(session);
        };
        error!(
            target: "uploader",
            local_path = %params.local_path.display(),
            error = %e,
            "Upload failed"
        );
        // Fylvo: maybe only its answer got lost. Without an answer now the session stays, and
        // the next upload of the file asks again.
        match self.is_finished(&session).await {
            Ok(true) if !self.cancel_token.is_cancelled() => return Ok(session),
            Ok(false) if !sent => {
                if let Err(e) = self.remove_session(&session).await {
                    warn!(
                        target: "uploader",
                        local_path = %params.local_path.display(),
                        error = %e,
                        "Failed to delete remote upload session"
                    );
                }
            }
            _ => {}
        }
        Err(e)
    }

    /// Cancel the current upload
    #[allow(dead_code)]
    pub fn cancel(&self) {
        self.cancel_token.cancel();
    }

    /// Check if upload is cancelled
    #[allow(dead_code)]
    pub fn is_cancelled(&self) -> bool {
        self.cancel_token.is_cancelled()
    }

    /// The upload session an earlier upload of the file left.
    fn existing_session(&self, params: &UploadParams) -> Option<UploadSession> {
        match self
            .inventory
            .get_upload_session_by_path(&params.local_path.to_string_lossy().to_string())
        {
            Ok(session) => session,
            Err(e) => {
                warn!(
                    target: "uploader",
                    task_id = %params.task_id,
                    error = %e,
                    "Failed to load existing session, will create new one"
                );
                None
            }
        }
    }

    /// Fylvo: whether the server finished this upload: the file's version is the one it makes.
    /// An error if the server cannot be asked now.
    async fn is_finished(&self, session: &UploadSession) -> Result<bool> {
        let Some(entity) = session.credential().entity_id.as_deref() else {
            return Ok(false);
        };
        let request = cloudreve_api::models::explorer::GetFileInfoService {
            uri: Some(session.remote_uri.clone()),
            id: None,
            extended: None,
            folder_summary: None,
        };
        match self.cr_client.get_file_info(&request).await.map_err(anyhow::Error::from) {
            Ok(file) => Ok(file.primary_entity.as_deref() == Some(entity)
                && !crate::tasks::upload::upload_unfinished(&file)),
            Err(e) if crate::tasks::upload::is_temporary(&e) => {
                Err(e.context("failed to look whether the last upload arrived"))
            }
            Err(_) => Ok(false),
        }
    }

    /// Create a new upload session via Cloudreve API
    async fn create_session(&self, params: &UploadParams) -> Result<UploadSession> {
        use cloudreve_api::models::explorer::UploadSessionRequest;

        // Fylvo (Linux): this PC names the session, so it can take back one whose answer got lost.
        let session_id = cfg!(target_os = "linux")
            .then(|| params.session_id.clone().unwrap_or_else(|| uuid::Uuid::new_v4().to_string()));
        let request = UploadSessionRequest {
            session_id: session_id.clone(),
            uri: params.remote_uri.clone(),
            size: params.file_size as i64,
            policy_id: "".to_string(),
            last_modified: params.last_modified,
            previous: if params.previous_version.is_empty() {
                None
            } else {
                Some(params.previous_version.clone())
            },
            file_id: params.file_id.clone(),
            entity_type: if params.overwrite {
                Some("version".to_string())
            } else {
                None
            },
            mime_type: params.mime_type.clone(),
            metadata: None,
            encryption_supported: Some(vec![
                cloudreve_api::models::explorer::EncryptionCipher::Aes256Ctr,
            ]),
        };

        let credential = self
            .cr_client
            .create_upload_session(&request)
            .await
            .inspect_err(|e| {
                // Fylvo: the server may have begun it all the same.
                if let Some(id) = session_id.filter(|_| is_without_answer(e)) {
                    let session = UploadSession::unanswered(params, id);
                    if let Err(e) = self.inventory.insert_upload_session(&session) {
                        warn!(target: "uploader", error = %e, "Failed to note an upload without an answer");
                    }
                }
            })
            .context("failed to create upload session")?;

        debug!(
            target: "uploader",
            session_id = %credential.session_id,
            chunk_size = credential.chunk_size,
            "Upload session created"
        );

        // Create session object
        let mut session = UploadSession::new(
            params.task_id.clone(),
            params.drive_id.clone(),
            params.local_path.to_string_lossy().to_string(),
            params.remote_uri.clone(),
            params.file_size,
            credential,
        );
        session.previous = Some(params.previous_version.clone());
        session.content = params.content.clone();

        // Persist session to database
        self.inventory
            .insert_upload_session(&session)
            .map_err(|e| UploadError::DatabaseError(e.to_string()))?;

        Ok(session)
    }

    /// Create appropriate chunk uploader based on policy type
    fn create_chunk_uploader(&self, session: &UploadSession) -> UploadResult<ChunkUploader> {
        let policy_type = if session.is_relay() {
            providers::PolicyType::Local
        } else {
            session.policy_type()
        };
        let uploader = ChunkUploader::new(
            self.http_client.clone(),
            self.cr_client.clone(),
            policy_type,
            self.config.clone(),
        );
        Ok(uploader)
    }

    /// Complete the upload (provider-specific finalization)
    async fn complete_upload(&self, session: &UploadSession) -> Result<()> {
        let policy_type = session.policy_type();
        debug!(
            target: "uploader",
            session_id = %session.session_id(),
            policy_type = ?policy_type,
            "Completing upload"
        );

        providers::complete_upload(&self.http_client, &self.cr_client, session).await
    }

    /// Clean up session from database
    async fn cleanup_session(&self, session: &UploadSession) -> UploadResult<()> {
        self.inventory
            .delete_upload_session(&session.id)
            .map_err(|e| UploadError::DatabaseError(e.to_string()))?;
        Ok(())
    }

    /// Cancel an upload session on the server. Fylvo: kept here until the server answered, so
    /// the next upload of the file removes what is left of it there. The server would else take
    /// the unfinished file for someone else's.
    async fn remove_session(&self, session: &UploadSession) -> Result<()> {
        self.cancel_session(session).await?;
        self.cleanup_session(session).await?;
        Ok(())
    }

    /// Fylvo: take back what an upload that ended half way (the app was killed, the network went)
    /// left on the server. One that was finished stays, see `own_upload`.
    #[cfg(target_os = "linux")]
    pub(crate) async fn take_back(&self, session: &UploadSession) -> Result<()> {
        if self.is_finished(session).await? {
            return Ok(());
        }
        self.cancel_session(session).await?;
        // It may have been finished at that moment.
        if !self.is_finished(session).await? {
            self.cleanup_session(session).await?;
        }
        Ok(())
    }

    async fn cancel_session(&self, session: &UploadSession) -> Result<()> {
        use cloudreve_api::models::explorer::DeleteUploadSessionService;

        let request = DeleteUploadSessionService {
            id: session.session_id().to_string(),
            uri: session.remote_uri.clone(),
        };
        if let Err(e) = self.cr_client.delete_upload_session(&request).await {
            let e = anyhow::Error::from(e);
            // Whether there is one that was never answered, only the server knows. What it refuses
            // then is not ours (an older server chose another id): the upload goes on without.
            let is_over = session.is_unanswered() && is_refusal(&e);
            if crate::tasks::upload::is_temporary(&e) && !is_over {
                return Err(e.context("failed to delete the upload session"));
            }
            warn!(target: "uploader", session_id = %session.session_id(), error = %e, "The server has no such upload session");
        }
        Ok(())
    }
}

/// Fylvo: whether a request may have reached the server without its answer reaching this PC.
fn is_without_answer(error: &cloudreve_api::error::ApiError) -> bool {
    use cloudreve_api::error::ApiError;
    match error {
        ApiError::RequestError(e) => !e.is_connect() && !e.is_builder(),
        ApiError::JsonError(_) => true,
        _ => false,
    }
}

/// Fylvo: whether the server answered that it does not do it (not that it cannot now).
fn is_refusal(error: &anyhow::Error) -> bool {
    use cloudreve_api::error::ApiError;
    error.chain().any(|cause| match cause.downcast_ref() {
        Some(ApiError::LockConflict { .. }) => true,
        Some(ApiError::ApiError { code, .. }) => (40000..50000).contains(code),
        _ => false,
    })
}
