//! Storage provider implementations

mod local;
mod onedrive;
mod s3;

use crate::uploader::chunk::ChunkInfo;
use crate::uploader::session::UploadSession;
use anyhow::Result;
use bytes::Bytes;
use cloudreve_api::Client as CrClient;
use cloudreve_api::models::explorer::PolicyType as ApiPolicyType;
use futures::Stream;
use reqwest::Client as HttpClient;
use std::io;
use std::sync::Arc;

const UNSUPPORTED: &str = "this app cannot upload to the storage of this folder";

/// Supported storage policy types
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PolicyType {
    /// Local storage (upload directly to Cloudreve)
    Local,
    /// Remote slave node
    Remote,
    /// Microsoft OneDrive
    OneDrive,
    /// Amazon S3 (or S3-compatible)
    S3,
    /// Fylvo: a type this app cannot upload to
    Unsupported,
}

impl PolicyType {
    /// Convert from API PolicyType
    pub fn from_api(api_type: &ApiPolicyType) -> Self {
        match api_type {
            ApiPolicyType::Local => PolicyType::Local,
            ApiPolicyType::Remote => PolicyType::Remote,
            ApiPolicyType::Onedrive => PolicyType::OneDrive,
            ApiPolicyType::S3 => PolicyType::S3,
            ApiPolicyType::Unsupported => PolicyType::Unsupported,
            ApiPolicyType::LoadBalance => PolicyType::Local, // Fallback
        }
    }

    /// Convert from string
    pub fn from_str(s: &str) -> Self {
        match s.to_lowercase().as_str() {
            "local" => PolicyType::Local,
            "remote" => PolicyType::Remote,
            "onedrive" => PolicyType::OneDrive,
            "s3" => PolicyType::S3,
            _ => PolicyType::Unsupported,
        }
    }

    /// Convert to string
    pub fn as_str(&self) -> &'static str {
        match self {
            PolicyType::Local => "local",
            PolicyType::Remote => "remote",
            PolicyType::OneDrive => "onedrive",
            PolicyType::S3 => "s3",
            PolicyType::Unsupported => "unsupported",
        }
    }

    /// Check if this is an S3-like provider
    pub fn is_s3_like(&self) -> bool {
        matches!(self, PolicyType::S3)
    }

    /// Check if this provider requires a callback after upload
    pub fn requires_callback(&self) -> bool {
        matches!(self, PolicyType::S3 | PolicyType::OneDrive)
    }

    /// Check if this provider uses per-chunk URLs
    pub fn uses_per_chunk_urls(&self) -> bool {
        self.is_s3_like()
    }
}

/// Upload a chunk to the appropriate provider using streaming with progress tracking
pub async fn upload_chunk_with_progress<S>(
    http_client: &HttpClient,
    cr_client: &Arc<CrClient>,
    policy_type: PolicyType,
    chunk: &ChunkInfo,
    stream: S,
    session: &UploadSession,
) -> Result<Option<String>>
where
    S: Stream<Item = Result<Bytes, io::Error>> + Send + Sync + Unpin + 'static,
{
    match policy_type {
        PolicyType::Local | PolicyType::Remote => {
            local::upload_chunk_generic(http_client, cr_client, chunk, stream, session).await
        }
        PolicyType::S3 => {
            s3::upload_chunk_s3_generic(http_client, chunk, stream, session).await
        }
        PolicyType::OneDrive => {
            onedrive::upload_chunk_generic(http_client, chunk, stream, session).await
        }
        PolicyType::Unsupported => anyhow::bail!(UNSUPPORTED),
    }
}

/// Complete the upload for the appropriate provider
pub async fn complete_upload(
    http_client: &HttpClient,
    cr_client: &Arc<CrClient>,
    session: &UploadSession,
) -> Result<()> {
    let policy_type = if session.is_relay() {
        PolicyType::Local
    } else {
        session.policy_type()
    };

    match policy_type {
        PolicyType::Local | PolicyType::Remote => {
            // Local/Remote uploads are completed automatically by Cloudreve
            Ok(())
        }
        PolicyType::S3 => {
            s3::complete_upload_s3like(http_client, session).await?;
            s3::callback_s3like(cr_client, session, "s3").await
        }
        PolicyType::OneDrive => onedrive::complete_upload(cr_client, session).await,
        PolicyType::Unsupported => anyhow::bail!(UNSUPPORTED),
    }
}

/// Keep the HTTP status for backoff decisions without logging the signed upload URL.
pub(super) fn check_temporary_http_error(response: &reqwest::Response) -> anyhow::Result<()> {
    if cloudreve_api::error::is_temporary_http_status(response.status()) {
        response.error_for_status_ref().map_err(reqwest::Error::without_url)?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use cloudreve_api::models::explorer::StoragePolicy;

    // An older server, or an upload started by an older app, may still name a removed type.
    #[test]
    fn removed_policy_types_are_read_but_not_uploaded_to() {
        for kind in ["oss", "cos", "ks3", "obs", "qiniu", "upyun"] {
            let json = serde_json::json!({ "id": "a", "name": "b", "max_size": 0, "type": kind });
            let policy: StoragePolicy = serde_json::from_value(json).unwrap();
            assert_eq!(PolicyType::from_api(&policy.policy_type), PolicyType::Unsupported);
            assert_eq!(PolicyType::from_str(kind), PolicyType::Unsupported);

            let stored: StoragePolicy =
                serde_json::from_str(&serde_json::to_string(&policy).unwrap()).unwrap();
            assert_eq!(PolicyType::from_api(&stored.policy_type), PolicyType::Unsupported);
        }
    }
}
