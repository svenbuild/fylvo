package io.github.svenbuild.fylvo.android.api

import kotlinx.serialization.SerialName
import kotlinx.serialization.Serializable
import kotlinx.serialization.Transient

@Serializable
data class ApiResponse<T>(
    val code: Int = 0,
    val msg: String = "",
    val data: T? = null,
    /** Fylvo: codes of the single failures of a batch answer (40081), see ApiEnvelope. */
    @Transient val innerCodes: List<Int> = emptyList(),
    /** Fylvo: `data.reason` of an error (40925), also from inside a batch answer. */
    @Transient val reason: String? = null,
    /** Fylvo: the addresses that failed in a batch answer (keys of `aggregated_error`). */
    @Transient val failedPaths: Set<String> = emptySet(),
    /** Fylvo: the taken names of a move or copy (40909). */
    @Transient val nameClash: NameClash? = null,
)

/** Fylvo: names a move or copy would meet in its target ([names]; an older server sends only the first 20) and how many. */
@Serializable
data class NameClash(val names: List<String> = emptyList(), val total: Int = 0)

@Serializable
data class Token(
    @SerialName("access_token") val accessToken: String = "",
    @SerialName("refresh_token") val refreshToken: String = "",
    @SerialName("access_expires") val accessExpires: String = "",
    @SerialName("refresh_expires") val refreshExpires: String = "",
)

@Serializable
data class User(
    val id: String = "",
    val email: String = "",
    val nickname: String = "",
    @SerialName("user_name") val userName: String = "",
    val status: String = "",
    val avatar: String = "",
)

@Serializable
data class LoginResponse(
    val user: User = User(),
    val token: Token = Token(),
)

@Serializable
data class PasswordLoginRequest(
    val email: String,
    val password: String,
)

/**
 * Second step of a password login when the account has two-factor auth enabled.
 * [sessionId] is the value the server returned in `data` alongside code 203.
 */
@Serializable
data class OtpLoginRequest(
    val otp: String,
    @SerialName("session_id") val sessionId: String,
)

/** Fylvo: the new password with the ticket of a sign-in that needs a password change. */
@Serializable
data class NewPasswordRequest(
    @SerialName("session_id") val sessionId: String,
    val password: String,
)

@Serializable
data class RefreshTokenRequest(
    @SerialName("refresh_token") val refreshToken: String,
)

@Serializable
data class RefreshTokenResponse(
    @SerialName("access_token") val accessToken: String = "",
    @SerialName("refresh_token") val refreshToken: String = "",
    @SerialName("access_expires") val accessExpires: String = "",
    @SerialName("refresh_expires") val refreshExpires: String = "",
)

@Serializable
data class FileObject(
    val type: Int = 0,
    val id: String = "",
    val name: String = "",
    val permission: String? = null,
    @SerialName("created_at") val createdAt: String = "",
    @SerialName("updated_at") val updatedAt: String = "",
    val size: Long = 0,
    val metadata: Map<String, String>? = null,
    val path: String = "",
    val shared: Boolean? = null,
    /** Fylvo: base64 boolset of what the user may do here; decides inside shares (util/Permissions). */
    val capability: String? = null,
    /** True when the signed-in user owns the file. */
    val owned: Boolean? = null,
    /** Fylvo: id of the file's current version (entity); changes with every new version. */
    @SerialName("primary_entity") val primaryEntity: String = "",
    /** Fylvo: only from `file/info?extended=true`. */
    @SerialName("extended_info") val extendedInfo: ExtendedInfo? = null,
) {
    val isFolder: Boolean get() = type == 1

    /** Fylvo: a "Shared with me" entry points to its share with this URI (`cloudreve://<id>@share`). */
    val sharedRedirect: String? get() = metadata?.get(METADATA_SHARED_REDIRECT)

    /**
     * The list API carries no per-file thumbnail flag. Like the web UI, ask
     * for a thumbnail for every file the server has not yet marked with
     * `thumb:disabled` (set after the first failed generation attempt).
     */
    val mayHaveThumbnail: Boolean
        get() = !isFolder && !isUploading && metadata?.containsKey(METADATA_THUMB_DISABLED) != true

    /** Where a trashed file came from; only set on items listed under cloudreve://trash. */
    val restoreUri: String? get() = metadata?.get(METADATA_RESTORE_URI)

    /**
     * Fylvo: an upload into this file has not finished; the server holds a lock on it until the
     * upload ends or is cleaned up. Same test as the web UI (GridFile.tsx, Metadata.upload_session_id).
     */
    val isUploading: Boolean get() = !isFolder && metadata?.containsKey(METADATA_UPLOAD_SESSION_ID) == true

    companion object {
        const val METADATA_THUMB_DISABLED = "thumb:disabled"
        const val METADATA_RESTORE_URI = "sys:restore_uri"
        const val METADATA_SHARED_REDIRECT = "sys:shared_redirect"
        /** Set while an upload into this file is not finished (pkg/filemanager/fs/dbfs/file.go). */
        const val METADATA_UPLOAD_SESSION_ID = "sys:upload_session_id"
    }
}

@Serializable
data class Pagination(
    @SerialName("next_token") val nextToken: String? = null,
    @SerialName("page_size") val pageSize: Int = 0,
    @SerialName("is_cursor") val isCursor: Boolean = false,
)

@Serializable
data class ListFileResponse(
    val files: List<FileObject> = emptyList(),
    val pagination: Pagination = Pagination(),
    @SerialName("storage_policy") val storagePolicy: StoragePolicy? = null,
    val parent: FileObject? = null,
    /** False: folders come before all files. */
    @SerialName("mixed_type") val mixedType: Boolean = true,
    /** Fylvo: a subtree search stopped early (too many folders); the result is incomplete. */
    @SerialName("recursion_limit_reached") val recursionLimitReached: Boolean = false,
    /** Fylvo: set inside a connected storage (util/Connected). */
    val connected: ConnectedListing? = null,
    /** Fylvo: the folder's stored view (layout and sort), followed when the account syncs views. */
    val view: kotlinx.serialization.json.JsonObject? = null,
)

@Serializable
data class StoragePolicy(
    val id: String = "",
    val name: String = "",
    val type: String = "",
)

@Serializable
data class FileUrlRequest(
    val uris: List<String>,
    val download: Boolean = false,
    /** Server-side zip of a folder; the returned URL points at the archive. */
    val archive: Boolean = false,
    /** Fylvo: this exact version (entity id) of a single file; empty = the current one. */
    val entity: String = "",
)

@Serializable
data class CapacityResponse(
    val used: Long = 0,
    val total: Long = 0,
)

@Serializable
data class FileUrlResponse(
    val urls: List<FileUrl> = emptyList(),
)

@Serializable
data class FileUrl(
    val url: String = "",
)

@Serializable
data class CreateFileRequest(
    val uri: String,
    val type: String,
    @SerialName("err_on_conflict") val errOnConflict: Boolean = false,
)

@Serializable
data class RenameFileRequest(
    val uri: String,
    @SerialName("new_name") val newName: String,
    /** Fylvo: the row id per address (`{uri: id}`), see Connected.idsOf. */
    val ids: Map<String, String>? = null,
)

@Serializable
data class MoveFileRequest(
    val uris: List<String>,
    val dst: String,
    val copy: Boolean = false,
    /** Fylvo: the row id per address, inside a connected storage also for [dst]. */
    val ids: Map<String, String>? = null,
    /** Fylvo: what happens to taken names (see [ON_CONFLICT_KEEP_BOTH]); an older server ignores it. */
    @SerialName("on_conflict") val onConflict: String? = null,
    /** Fylvo: taken names are answered with 40909 and nothing is moved. */
    @SerialName("report_conflicts") val reportConflicts: Boolean = false,
    /** Fylvo: with "replace" the names the user was asked about; any other taken one is answered with 40909. */
    @SerialName("replace_names") val replaceNames: List<String>? = null,
)

/** Fylvo: the answers of [MoveFileRequest.onConflict]. */
const val ON_CONFLICT_KEEP_BOTH = "keep_both"
const val ON_CONFLICT_SKIP = "skip"
const val ON_CONFLICT_REPLACE = "replace"

@Serializable
data class DeleteFileRequest(
    val uris: List<String>,
    val unlink: Boolean = false,
    /** Bypass the trash and remove right away (used from the trash view). */
    @SerialName("skip_soft_delete") val skipSoftDelete: Boolean = false,
    /** Fylvo: the row id per address. */
    val ids: Map<String, String>? = null,
)

@Serializable
data class RestoreFileRequest(
    val uris: List<String>,
    /** Fylvo: the row id per address. */
    val ids: Map<String, String>? = null,
)

@Serializable
data class CreateUploadSessionRequest(
    val uri: String,
    val size: Long,
    @SerialName("last_modified") val lastModified: Long = 0,
    @SerialName("mime_type") val mimeType: String = "",
    @SerialName("policy_id") val policyId: String = "",
    @SerialName("entity_type") val entityType: String = "",
    /** Fylvo: the version (entity id) an edit is based on; the server refuses with 40076 when it is not current. */
    val previous: String = "",
    /** Fylvo: with [previous], fail with 40904 instead of creating the file when it is gone. */
    @SerialName("previous_required") val previousRequired: Boolean = false,
    /** Fylvo: the file to replace; the server refuses with 40076 when another one is there. */
    @SerialName("file_id") val fileId: String = "",
)

@Serializable
data class DeleteUploadSessionRequest(
    val id: String,
    val uri: String,
)

@Serializable
data class UploadSessionResponse(
    @SerialName("session_id") val sessionId: String = "",
    @SerialName("upload_id") val uploadId: String = "",
    @SerialName("chunk_size") val chunkSize: Long = 0,
    val expires: Long = 0,
    @SerialName("upload_urls") val uploadUrls: List<String>? = null,
    @SerialName("completeURL") val completeUrl: String = "",
    val uri: String = "",
    @SerialName("storage_policy") val storagePolicy: StoragePolicy? = null,
    @SerialName("callback_secret") val callbackSecret: String = "",
    @SerialName("rapid_uploaded") val rapidUploaded: Boolean = false,
    /** Fylvo: the entity (version) this upload becomes once it is finished. */
    @SerialName("entity_id") val entityId: String = "",
)

@Serializable
data class ThumbResponse(
    val url: String = "",
    val expires: String? = null,
)

@Serializable
data class ShareCreateRequest(
    val uri: String,
    val downloads: Int = 0,
    @SerialName("is_private") val isPrivate: Boolean = false,
    val password: String = "",
    val expire: Int = 0,
    @SerialName("share_view") val shareView: Boolean = false,
    @SerialName("show_readme") val showReadme: Boolean = false,
    /** Fylvo: visitors of a folder link may upload; with [hideContent] they only upload. */
    @SerialName("allow_upload") val allowUpload: Boolean = false,
    @SerialName("hide_content") val hideContent: Boolean = false,
    /** Fylvo: bytes visitors may upload in total; 0 = no limit. */
    @SerialName("upload_limit") val uploadLimit: Long = 0,
    /** Fylvo: a share with chosen people only; [members] null keeps the existing ones on an edit. */
    @SerialName("member_only") val memberOnly: Boolean = false,
    val members: List<ShareMemberDto>? = null,
)

@Serializable
data class SiteConfig(
    val authn: Boolean = false,
    @SerialName("register_enabled") val registerEnabled: Boolean = false,
    @SerialName("invitation_code") val invitationCode: Boolean = false,
    @SerialName("tos_url") val tosUrl: String = "",
    @SerialName("privacy_policy_url") val privacyPolicyUrl: String = "",
)

@Serializable
data class TaskItem(
    val id: String = "",
    val status: String = "",
    val type: String = "",
    val error: String? = null,
    @SerialName("updated_at") val updatedAt: String = "",
    /** Fylvo 1.6: what the task works on (`props.src`, `props.src_multiple`, `props.dst`) and its phase. */
    @SerialName("created_at") val createdAt: String = "",
    val summary: TaskSummary? = null,
)

@Serializable
data class TaskSummary(
    val phase: String = "",
    val props: kotlinx.serialization.json.JsonObject? = null,
)

@Serializable
data class TaskListResponse(
    val tasks: List<TaskItem> = emptyList(),
    val pagination: Pagination? = null,
)

/** Fylvo: an Android release the server offers for in-app updates (data/AppUpdater). */
@Serializable
data class AndroidRelease(
    @SerialName("version_code") val versionCode: Int = 0,
    @SerialName("version_name") val versionName: String = "",
    /** Lowercase hex SHA-256 of the APK. */
    val sha256: String = "",
    val size: Long = 0,
)

/** Fylvo: `site/config/explorer`; `icons` is a JSON string of a list (or a list). */
@Serializable
data class ExplorerConfig(
    val icons: kotlinx.serialization.json.JsonElement? = null,
    /** Fylvo: "none" or empty = no map; the app then offers no map app either. */
    @SerialName("map_provider") val mapProvider: String = "",
    /** Fylvo: the server can search inside file contents (`GET /file/search`). */
    @SerialName("full_text_search") val fullTextSearch: Boolean = false,
)

/** Fylvo: `extended_info` of `GET /file/info?extended=true`. */
@Serializable
data class ExtendedInfo(
    /** The owner's shares of the file. */
    val shares: List<ShareInfo> = emptyList(),
    /** Stored versions (type 0), thumbnails (1) and live photos (2). */
    val entities: List<EntityDto> = emptyList(),
    @SerialName("storage_used") val storageUsed: Long = 0,
)

@Serializable
data class EntityDto(
    val id: String = "",
    val size: Long = 0,
    val type: Int = 0,
    @SerialName("created_at") val createdAt: String = "",
)

/** Fylvo 1.6: one version (entity) of a file. */
@Serializable
data class VersionRequest(val uri: String, val version: String)

/** Fylvo 1.6: a page of a file's or the account's history; [next] 0 = no more. */
@Serializable
data class ActivityList(
    val entries: List<ActivityEntry> = emptyList(),
    val next: Int = 0,
)

@Serializable
data class ActivityEntry(
    val id: Int = 0,
    val type: Int = 0,
    @SerialName("created_at") val createdAt: String = "",
    val actor: ActivityUser? = null,
    val guest: Boolean = false,
    val system: Boolean = false,
    /** "webdav", "office", "link", "system" or empty. */
    val via: String = "",
    val ip: String = "",
    @SerialName("user_agent") val userAgent: String = "",
    val content: ActivityContent? = null,
)

@Serializable
data class ActivityUser(val id: String = "", val nickname: String = "")

@Serializable
data class ActivityContent(
    val name: String = "",
    @SerialName("old_name") val oldName: String = "",
    @SerialName("is_folder") val isFolder: Boolean = false,
    @SerialName("from_folder") val fromFolder: String = "",
    @SerialName("to_folder") val toFolder: String = "",
    val method: String = "",
    val target: String = "",
)

/** Fylvo 1.6: hits of the full-text search; [FullTextHit.content] marks matches with `<em>`. */
@Serializable
data class FullTextResult(val hits: List<FullTextHit> = emptyList(), val total: Long = 0, val next: Int? = null) {
    /** The token of the next page: [next] (0: none) if the search engine tells it, else the sign that there [isMore]. */
    fun nextToken(isMore: Boolean): String? = if (next != null) next.takeIf { it > 0 }?.toString() else if (isMore) "more" else null
}

@Serializable
data class FullTextHit(val file: FileObject = FileObject(), val content: String = "")

/** Fylvo 1.6: one entry of an archive's listing. */
@Serializable
data class ArchiveEntry(
    val name: String = "",
    val size: Long = 0,
    @SerialName("updated_at") val updatedAt: String? = null,
    @SerialName("is_directory") val isDirectory: Boolean = false,
)

@Serializable
data class ArchiveListing(val files: List<ArchiveEntry> = emptyList())

/** Fylvo 1.6.5: the password only for this one request, never stored or logged. */
@Serializable
data class ArchiveListRequest(val uri: String, val password: String)

/** Fylvo 1.6: sources and target of an archive task (never a password, see the plan). */
@Serializable
data class WorkflowRequest(val src: List<String>, val dst: String)

/** Fylvo: `fylvo/inbox`: what others did for the account since [InboxAnswer.now] of the answer before. */
@Serializable
data class InboxAnswer(val now: String = "", val items: List<InboxItem> = emptyList())

/** A folder shared with the account, or files uploaded through one of its links ([count], per folder). */
@Serializable
data class InboxItem(
    val kind: String = "",
    val id: String = "",
    val at: String = "",
    /** Empty: a visitor without an account, or several people. */
    val who: String = "",
    val name: String = "",
    val uri: String = "",
    val count: Int = 0,
) {
    val notificationId: Int get() = "$kind $id".hashCode()

    companion object {
        const val UPLOAD = "upload"
    }
}
