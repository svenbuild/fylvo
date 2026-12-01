package io.github.svenbuild.fylvo.android.ui.files

import androidx.annotation.StringRes
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.ConnectedListing
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.NameClash
import io.github.svenbuild.fylvo.android.data.offline.EditEntry
import io.github.svenbuild.fylvo.android.data.offline.OfflineCoverage
import io.github.svenbuild.fylvo.android.data.offline.OfflineEdits
import io.github.svenbuild.fylvo.android.data.offline.OfflineRootInfo
import io.github.svenbuild.fylvo.android.data.SortOrder
import io.github.svenbuild.fylvo.android.data.ViewMode
import io.github.svenbuild.fylvo.android.data.ViewPrefs
import io.github.svenbuild.fylvo.android.util.Connected
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.util.Permissions
import io.github.svenbuild.fylvo.android.util.UiText
import io.github.svenbuild.fylvo.android.work.BackgroundSync
import io.github.svenbuild.fylvo.android.work.UploadStatus
import java.io.File

/** Files-app style categories, each a server-side search over the whole drive. */
enum class Category(val uri: String, @StringRes val label: Int, val filter: String? = null) {
    RECENT("${CrUri.MY_PREFIX}?type=file", R.string.category_recent, "type=file"),
    IMAGES("${CrUri.MY_PREFIX}?category=image", R.string.category_images, "category=image"),
    VIDEOS("${CrUri.MY_PREFIX}?category=video", R.string.category_videos, "category=video"),
    AUDIO("${CrUri.MY_PREFIX}?category=audio", R.string.category_audio, "category=audio"),
    DOCUMENTS("${CrUri.MY_PREFIX}?category=document", R.string.category_documents, "category=document"),
    TRASH("cloudreve://trash", R.string.trash),
    /** Fylvo: folders other people shared with this account. */
    SHARED_WITH_ME(CrUri.SHARED_WITH_ME, R.string.shared_with_me);

    val gallery: Boolean get() = this == IMAGES || this == VIDEOS

    companion object {
        fun fromUri(uri: String): Category? = entries.firstOrNull { it.uri == uri }
    }
}

/** Fylvo: the server address a folder or file is kept offline under (a shared folder's own share). */
fun offlineUriOf(file: FileObject): String = file.sharedRedirect ?: file.path

/** Fylvo: offline is offered in My files and in shared folders, not in the trash. */
fun canKeepOffline(file: FileObject): Boolean {
    val uri = offlineUriOf(file)
    val place = (CrUri.root(uri) == CrUri.MY_PREFIX && !CrUri.isRoot(uri)) || CrUri.isShare(uri)
    // Fylvo 1.6: an address with a share password never goes into the offline store.
    return place && !file.isUploading && !CrUri.hasSecret(uri)
}

/**
 * Fylvo: the question before a folder is kept offline: how much it is and what stays free.
 * [loading] while the folder is counted; [refusal] set when it cannot be kept offline.
 */
data class OfflinePrompt(
    val uri: String,
    val name: String,
    val loading: Boolean = true,
    val files: Int = 0,
    val bytes: Long = 0,
    val freeBytes: Long = 0,
    val refusal: Refusal? = null,
) {
    enum class Refusal { NoRoom, TooManyFolders }
}

/** Fylvo: "Bearbeitung abschliessen" could not upload the changes of [name]: ask what to do. */
data class EditPrompt(
    val entryId: String,
    val name: String,
    val reason: OfflineEdits.NotUploaded,
    /** A kept snapshot (bytes not confirmed on the server) goes too when it is discarded. */
    val unsent: Boolean = false,
    /** The server's code of a refusal. */
    val code: Int = 0,
)

/** Fylvo: switching root [rootId] off while [entries] hold changes the server does not have. */
data class RootEditPrompt(val rootId: String, val name: String, val entries: List<EditEntry>, val busy: Boolean = false)

/** Fylvo: names of a move or copy that are taken in [dst]; nothing was moved yet, the user is asked. */
data class MoveConflict(
    val paths: List<String>, val dst: String, val copy: Boolean, val clash: NameClash = NameClash(), val ids: Map<String, String> = emptyMap(),
) {
    /** Replacing goes through the trash, which only the own files have, and takes only names that were asked about. */
    val canReplace: Boolean get() = CrUri.root(dst) == CrUri.MY_PREFIX && clash.total <= clash.names.size
}

/** Fylvo: how far [FilesViewModel.sendFiles] is: file [index] of [total], [fraction] of it (null: size unknown). */
data class Sending(val name: String, val index: Int, val total: Int, val fraction: Float? = null)

/** One-off message for the snackbar, optionally with an action such as Undo. [long]: stays longer (hints). */
data class UiMessage(val text: UiText, val actionLabel: UiText? = null, val action: (() -> Unit)? = null, val long: Boolean = false)

private fun kotlinx.serialization.json.JsonObject.text(key: String): String? =
    (this[key] as? kotlinx.serialization.json.JsonPrimitive)?.let { if (it.isString) it.content else null }

/** Fylvo: [FilesUiState.origin] for "back to the home page". */
const val ORIGIN_HOME = "home"

data class FilesUiState(
    /**
     * Fylvo: the stored view of the folder on screen while the phone follows the account's views
     * (see FilesViewModel.followAccountView); null: the phone's own view and sort.
     */
    val serverView: kotlinx.serialization.json.JsonObject? = null,
    /** Fylvo: title of a place opened from a chip or widget (a tag search, a shortcut). */
    val placeTitle: String? = null,
    /**
     * Fylvo: where "up" leads from the top of the place on screen ([ORIGIN_HOME] or a URI); set
     * when a place is opened from a chip, the home page or a page of the app.
     */
    val origin: String? = null,
    /** Fylvo: the folder a place was opened at; "up" from there leads to [origin]. */
    val placeRoot: String? = null,
    /** Landing page with Recent and Categories; false while browsing a folder or category. */
    val home: Boolean = true,
    val recent: List<FileObject> = emptyList(),
    val recentLoading: Boolean = false,
    val recentFailed: Boolean = false,
    val currentUri: String = CrUri.MY_PREFIX,
    val files: List<FileObject> = emptyList(),
    /** No usable listing yet: show a spinner instead of files. */
    val loading: Boolean = false,
    /** A cached listing is on screen while a fresh one is fetched. */
    val revalidating: Boolean = false,
    val loadingMore: Boolean = false,
    val nextToken: String? = null,
    val error: UiText? = null,
    /** Fylvo: the code that caused [error] (connected storages show a way to the web app for 40921). */
    val errorCode: Int? = null,
    val snackbar: UiMessage? = null,
    val view: ViewPrefs = ViewPrefs(),
    /** Paths of files picked in selection mode; empty means not selecting. */
    val selected: Set<String> = emptySet(),
    /** Upload batches still running, newest last. */
    val uploads: List<UploadStatus> = emptyList(),
    /** Fylvo: how many batches ended with files that are not on the server (sign-out asks then). */
    val uploadsFailed: Int = 0,
    /** Periodic folder mirror runs in progress. */
    val backgroundSyncs: List<BackgroundSync.Status> = emptyList(),
    /** Files being fetched for open/download: path to fraction (null = size unknown). */
    val downloading: Map<String, Float?> = emptyMap(),
    /** Fylvo: files being fetched to send them to another app, and the fetched ones (until they are taken). */
    val sending: Sending? = null,
    val toSend: List<File>? = null,
    /** Fylvo: several selected files are being saved one after another. */
    val batchSaving: Boolean = false,
    /** Non-null while the search UI is open (even with an empty query). */
    val searchQuery: String? = null,
    /** Folder the search is limited to; null = whole drive. */
    val searchScope: String? = null,
    val searchType: Category? = null,
    /** Fylvo 1.6: filters of the search (type, size, date, tags) and the full-text mode. */
    val searchFilters: io.github.svenbuild.fylvo.android.util.SearchFilters = io.github.svenbuild.fylvo.android.util.SearchFilters(),
    val searchFullText: Boolean = false,
    /** Full-text snippets by path, and how many hits there are in all. */
    val searchSnippets: Map<String, String> = emptyMap(),
    val searchFullTextTotal: Long = 0,
    val searchResults: List<FileObject> = emptyList(),
    val searchNextToken: String? = null,
    val searchLoading: Boolean = false,
    val searchLoadingMore: Boolean = false,
    val searchError: UiText? = null,
    /** Fylvo: offline folders and files of this account. */
    val offlineRoots: List<OfflineRootInfo> = emptyList(),
    val offlineCoverage: OfflineCoverage = OfflineCoverage(),
    /** Id of the offline root being synced right now. */
    val offlineSyncing: String? = null,
    /** The folder on screen comes from the copies on this phone (no connection). */
    val offlineMode: Boolean = false,
    val offlinePrompt: OfflinePrompt? = null,
    /** Paths opened from the copy on this phone because the server failed: maybe outdated. */
    val staleCopies: Set<String> = emptySet(),
    /** Fylvo: the folder on screen as the server describes it, with its capability set. */
    val parent: FileObject? = null,
    /** Fylvo: the `connected` block of the listing on screen (inside a connected storage). */
    val connected: ConnectedListing? = null,
    /** Fylvo: every working copy of this account (also finished ones), see OfflineEdits. */
    val editEntries: List<EditEntry> = emptyList(),
    val editPrompt: EditPrompt? = null,
    val rootPrompt: RootEditPrompt? = null,
    /** Fylvo: taken names of a move or copy, waiting for an answer. */
    val moveConflict: MoveConflict? = null,
    /** Fylvo: "Select all" still loads the rest of the list. */
    val selectingAll: Boolean = false,
) {
    /** Fylvo: a kind chip inside a folder: the rows of that folder are filtered, nothing is searched. */
    val localSearch: Boolean get() = searchQuery != null && searchType != null && searchScope != null && !searchFullText
    /** Fylvo: the rows on screen: the search results, else the folder's. */
    val shownFiles: List<FileObject> get() = if (searchQuery != null) searchResults else files
    /** Fylvo: working copies in use, by server file id. */
    private val editsById: Map<String, EditEntry> by lazy { editEntries.filter { it.active }.associateBy { it.fileId } }
    /** Fylvo: the working copy in use of [file], or null. */
    fun editOf(file: FileObject): EditEntry? = if (file.isFolder || file.id.isEmpty()) null else editsById[file.id]
    /**
     * Fylvo: "Bearbeiten" is offered for a file of an offline root (reopens a working copy that
     * exists): in the person's own files, in a share with the right to change it (online only).
     */
    fun canEdit(file: FileObject): Boolean = !file.isFolder && !file.isUploading && !inTrash && file.id.isNotEmpty() &&
        (editOf(file) != null || (isOffline(file) && if (offlineMode) !CrUri.isShare(file.path) else Permissions.canModifyFile(file)) ||
            // Fylvo 1.6: also without keeping it offline (a working copy from the server).
            (!offlineMode && !isOffline(file) && file.primaryEntity.isNotEmpty() && Permissions.canSaveContent(file)))
    /** Fylvo: kept on this phone, as a root or inside an offline folder (shown with a pin). */
    fun isOffline(file: FileObject): Boolean = offlineCoverage.isOffline(offlineUriOf(file))
    /** Fylvo: kept offline as its own root. */
    fun offlineOn(file: FileObject): Boolean = offlineCoverage.rootAt(offlineUriOf(file)) != null
    /** Fylvo: inside an offline folder; uses the folder's copy and cannot be switched separately. */
    fun offlineCovered(file: FileObject): Boolean = offlineCoverage.coveringFolder(offlineUriOf(file)) != null
    /** Fylvo: offline can be switched here (My files, shared folders, with a connection). */
    fun offlineAllowed(file: FileObject): Boolean = canKeepOffline(file) && !offlineMode
    val selecting: Boolean get() = selected.isNotEmpty()
    /** Fylvo: at the folder a place was opened at (or at a root, or in a search): "up" goes back. */
    val atPlaceRoot: Boolean get() = currentUri == placeRoot || CrUri.isRoot(currentUri) || virtual
    /** Fylvo: the folder on screen is inside a connected storage. */
    val inConnected: Boolean get() = !home && Connected.isConnected(currentUri)
    /** Uploads landing in the folder on screen; shown inline above the files. */
    val uploadsHere: List<UploadStatus> get() = uploads.filter { it.parentUri == currentUri }
    val category: Category? get() = Category.fromUri(currentUri)
    /** Category listings mix folders; the row subtitle names each file's folder. */
    val virtual: Boolean get() = category != null || CrUri.isSearch(currentUri)
    val inTrash: Boolean get() = category == Category.TRASH
    /** Fylvo: may upload and create folders here (share capability or ownership). */
    val canAddHere: Boolean get() = !home && !virtual && !offlineMode && Permissions.canAddTo(parent)
    /** Effective display mode: galleries keep their own preference. */
    val effectiveMode: ViewMode get() = serverView?.let { io.github.svenbuild.fylvo.android.data.prefs.MobileView.modeOf(it.text("view")) }
        ?: if (category?.gallery == true) view.galleryMode else view.mode
    /** Fylvo: the sort shown and used: the folder's stored one when following the account, else the phone's. */
    val activeSort: SortOrder get() = serverView?.let {
        io.github.svenbuild.fylvo.android.data.prefs.MobileView.sortOf(it.text("order"), it.text("order_direction"))
    } ?: view.sort
}
