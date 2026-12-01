//! S3 storage provider implementation

use crate::uploader::chunk::{ChunkInfo, ChunkProgress};
use crate::uploader::session::UploadSession;
use anyhow::{Context, Result, bail};
use bytes::Bytes;
use cloudreve_api::Client as CrClient;
use cloudreve_api::api::ExplorerApi;
use futures::Stream;
use reqwest::{Body, Client as HttpClient};
use std::io;
use std::sync::Arc;
use tracing::debug;

/// Upload chunk to S3 using generic stream
pub async fn upload_chunk_s3_generic<S>(
    http_client: &HttpClient,
    chunk: &ChunkInfo,
    stream: S,
    session: &UploadSession,
) -> Result<Option<String>>
where
    S: Stream<Item = Result<Bytes, io::Error>> + Send + Sync + Unpin + 'static,
{
    let url = session
        .upload_url_for_chunk(chunk.index)
        .with_context(|| format!("no upload URL for chunk {}", chunk.index))?;

    debug!(
        target: "uploader::s3",
        chunk = chunk.index,
        size = chunk.size,
        url = %url,
        "Uploading chunk to S3 (streaming)"
    );

    // Create streaming body from the chunk stream
    let body = Body::wrap_stream(stream);

    let response = http_client
        .put(url)
        .header("Content-Type", "application/octet-stream")
        .header("Content-Length", chunk.size)
        .body(body)
        .send()
        .await
        .with_context(|| format!("failed to upload chunk {}", chunk.index))?;

    super::check_temporary_http_error(&response)?;
    if !response.status().is_success() {
        let status = response.status();
        let body = response.text().await.unwrap_or_default();
        bail!(
            "chunk {} upload failed: {}",
            chunk.index,
            format_s3_error(status.as_u16(), &body)
        );
    }

    // Extract ETag from response headers
    let etag = response
        .headers()
        .get("etag")
        .and_then(|v| v.to_str().ok())
        .map(|s| s.trim_matches('"').to_string());

    Ok(etag)
}

/// Complete multipart upload for S3-like providers
pub async fn complete_upload_s3like(
    http_client: &HttpClient,
    session: &UploadSession,
) -> Result<()> {
    let url = session.complete_url();
    let body = build_complete_multipart_xml(&session.chunk_progress);

    debug!(
        target: "uploader::s3",
        url = %url,
        "Completing S3-like multipart upload"
    );

    let response = http_client
        .post(url)
        .header("Content-Type", "application/octet-stream")
        .body(body)
        .send()
        .await
        .context("failed to complete S3-like upload")?;

    super::check_temporary_http_error(&response)?;
    if !response.status().is_success() {
        let status = response.status();
        let body = response.text().await.unwrap_or_default();
        bail!(
            "failed to complete S3-like upload: {}",
            format_s3_error(status.as_u16(), &body)
        );
    }

    Ok(())
}

/// Send callback to Cloudreve after S3-like upload completion
pub async fn callback_s3like(
    cr_client: &Arc<CrClient>,
    session: &UploadSession,
    policy_type: &str,
) -> Result<()> {
    debug!(
        target: "uploader::s3",
        session_id = session.session_id(),
        policy_type,
        "Sending upload callback to Cloudreve"
    );

    cr_client
        .complete_s3_upload(policy_type, session.session_id(), session.callback_secret())
        .await
        .context("upload callback failed")?;

    Ok(())
}

/// Build XML body for CompleteMultipartUpload
fn build_complete_multipart_xml(chunks: &[ChunkProgress]) -> String {
    let mut xml = String::from("<CompleteMultipartUpload>");

    for chunk in chunks {
        if let Some(ref etag) = chunk.etag {
            xml.push_str("<Part>");
            xml.push_str(&format!("<PartNumber>{}</PartNumber>", chunk.index + 1));
            xml.push_str(&format!("<ETag>{}</ETag>", etag));
            xml.push_str("</Part>");
        }
    }

    xml.push_str("</CompleteMultipartUpload>");
    xml
}

/// Format S3 error response for display
fn format_s3_error(status: u16, body: &str) -> String {
    // Try to parse XML error
    if let Some(code) = extract_xml_element(body, "Code") {
        if let Some(message) = extract_xml_element(body, "Message") {
            return format!("S3 error ({}): {}", code, message);
        }
    }

    format!("HTTP {}: {}", status, body)
}

/// Simple XML element extraction (for error parsing)
fn extract_xml_element(xml: &str, tag: &str) -> Option<String> {
    let open_tag = format!("<{}>", tag);
    let close_tag = format!("</{}>", tag);

    let start = xml.find(&open_tag)? + open_tag.len();
    let end = xml[start..].find(&close_tag)?;

    Some(xml[start..start + end].to_string())
}
