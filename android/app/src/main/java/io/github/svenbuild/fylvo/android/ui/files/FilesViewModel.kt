package io.github.svenbuild.fylvo.android.ui.files

import android.content.ContentValues
import android.content.Context
import android.os.Build
import android.os.Environment
import android.provider.MediaStore
import androidx.annotation.StringRes
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import androidx.work.WorkInfo
import androidx.work.WorkManager
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.withContext
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.async
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.withPermit
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.ConnectedListing
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.NameClash
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_KEEP_BOTH
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_REPLACE
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_SKIP
import io.github.svenbuild.fylvo.android.data.ApiException
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.data.offline.EditEntry
import io.github.svenbuild.fylvo.android.data.offline.OfflineCoverage
import io.github.svenbuild.fylvo.android.data.offline.OfflineEdits
import io.github.svenbuild.fylvo.android.data.offline.refusalCode
import io.github.svenbuild.fylvo.android.data.offline.OfflineManager
import io.github.svenbuild.fylvo.android.data.offline.OfflineRootInfo
import io.github.svenbuild.fylvo.android.data.offline.hasRoomFor
import io.github.svenbuild.fylvo.android.data.SortBy
import io.github.svenbuild.fylvo.android.data.SortOrder
import io.github.svenbuild.fylvo.android.data.ViewMode
import io.github.svenbuild.fylvo.android.data.ViewPrefs
import io.github.svenbuild.fylvo.android.data.ViewSettings
import io.github.svenbuild.fylvo.android.util.Connected
import io.github.svenbuild.fylvo.android.util.connectedBatches
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.util.ErrorText
import io.github.svenbuild.fylvo.android.util.Permissions
import io.github.svenbuild.fylvo.android.util.UiText
import io.github.svenbuild.fylvo.android.util.userError
import io.github.svenbuild.fylvo.android.work.BackgroundSync
import io.github.svenbuild.fylvo.android.work.UploadStatus
import io.github.svenbuild.fylvo.android.work.UploadWorker
import java.io.File
import java.io.OutputStream
import java.util.concurrent.ConcurrentHashMap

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

class FilesViewModel(
    private val repo: FileRepository,
    private val offline: OfflineManager,
    private val edits: OfflineEdits,
    private val viewSettings: ViewSettings,
    private val workManager: WorkManager,
    /** Invoked when the server no longer accepts our session; the caller returns to login. */
    private val onSessionExpired: suspend () -> Unit,
    /** Fylvo: true while the account syncs a default view (prefs `view` customised, view sync on). */
    private val followAccountView: () -> Boolean = { false },
    /** Fylvo: writes a folder's stored view (AccountPrefsRepository.writeView); null when it worked. */
    private val writeFolderView: suspend (String, (kotlinx.serialization.json.JsonObject) -> kotlinx.serialization.json.JsonObject) -> String? = { _, _ -> "" },
) : ViewModel() {

    private val _state = MutableStateFlow(FilesUiState())
    val state: StateFlow<FilesUiState> = _state

    /** Fylvo: the ids of the selected files, by address: a file that takes the name of one is another file. */
    private val selectedIds = HashMap<String, String>()

    /** Last progress emission per path; download callbacks fire every 256 KB. */
    private val lastProgressAt = ConcurrentHashMap<String, Long>()

    private companion object {
        const val RECENT_COUNT = 12
        const val PREFETCH_THUMBS = 40
        /** Fylvo 1.6: one reload of a folder for stale previews in this time at most. */
        const val STALE_RELOAD_MS = 60_000L
        const val PREFETCH_PARALLELISM = 6
        const val PROGRESS_INTERVAL_MS = 200L
        const val BATCH_SAVE_KEY = "save-batch"
        const val PAGE_SIZE = 50
        /** Fylvo: the most rows a refresh asks for at once, and the pages of "Select all". */
        const val MAX_PAGE_SIZE = 1000
        const val RETURN_REFRESH_MS = 3_000L
    }

    private val downloadJobs = ConcurrentHashMap<String, Job>()

    /** Fylvo: the account's connected storages (Home section, names, status). */
    val connected = ConnectedStorages(repo.connected, viewModelScope) { onSessionExpired() }
    /** Finished upload ids already reported, so a replayed WorkInfo is not announced twice. */
    private val announcedUploads = HashSet<java.util.UUID>()

    init {
        loadRecent()
        observeUploads()
        // Fylvo 1.6: a preview in a connected storage named an older version than the provider
        // has: the folder on screen is read again, at most once per folder in STALE_RELOAD_MS.
        viewModelScope.launch {
            repo.staleThumbFolders.collect { folder ->
                val now = System.currentTimeMillis()
                if (CrUri.canonical(folder) != CrUri.canonical(_state.value.currentUri)) return@collect
                if (now - (staleReloads[folder] ?: 0L) < STALE_RELOAD_MS) return@collect
                staleReloads[folder] = now
                refresh()
            }
        }
        viewModelScope.launch {
            runCatching { offline.start() }
        }
        // Fylvo: the web app's file type colours, once per app start.
        if (FileIcons.claimFetch()) viewModelScope.launch {
            val icons = repo.explorerIcons()
            if (icons == null) FileIcons.fetchFailed() else FileIcons.update(icons)
        }
        viewModelScope.launch {
            offline.roots.collect { list ->
                _state.value = _state.value.copy(offlineRoots = list, offlineCoverage = OfflineCoverage(list.map { it.root }))
            }
        }
        viewModelScope.launch {
            offline.syncing.collect { _state.value = _state.value.copy(offlineSyncing = it) }
        }
        viewModelScope.launch {
            edits.entries.collect { list -> _state.update { it.copy(editEntries = list) } }
        }
        viewModelScope.launch {
            var first = true
            viewSettings.prefs.collect { prefs ->
                val sortChanged = prefs.sort != _state.value.view.sort
                _state.value = _state.value.copy(view = prefs)
                // Sorting is done server-side, so a new order means a new listing.
                if (!first && sortChanged) refresh()
                first = false
            }
        }
    }

    /** Last good listing per folder, so going back (or returning) paints instantly. */
    private val listingCache = HashMap<String, Listing>()
    private data class Listing(
        val files: List<FileObject>,
        val nextToken: String?,
        val sortKey: SortOrder,
        /** Fylvo: the folder's stored view of this listing (account view), shown with it. */
        val serverView: kotlinx.serialization.json.JsonObject? = null,
        val parent: FileObject?,
        val connected: ConnectedListing? = null,
    )

    /** Fylvo: how many rows of each folder were loaded; a refresh loads as many, so the place in the list stays. */
    private val listedRows = HashMap<String, Int>()
    private var refreshedAt = 0L

    /** Fylvo: back in the app or online again: what is on screen is listed again (not a connected storage). */
    fun refreshOnReturn() {
        val s = _state.value
        if (s.searchQuery != null || s.loading || s.revalidating || s.loadingMore || s.selectingAll) return
        if (System.currentTimeMillis() - refreshedAt < RETURN_REFRESH_MS) return
        if (s.home) loadRecent() else if (!s.inConnected) refresh()
    }

    /** Fylvo: after a change: the folder again, and the rows of a search or of Home over it. */
    fun reload() {
        if (_state.value.home) loadRecent()
        val s = _state.value
        if (s.searchQuery != null) runSearch(rows = if (s.selected.isEmpty()) 0 else s.searchResults.size)
        refresh()
    }

    /** Fylvo: counts refreshes; only the newest one may change the listing. */
    private var refreshGeneration = 0
    /** Fylvo: the refresh that restarted a connected listing after 40926; it is not restarted again. */
    private var restartedGeneration = -1

    /** [restart]: Fylvo, a connected listing starts again after its cursor expired (40926). */
    fun refresh(restart: Boolean = false) {
        val uri = _state.value.currentUri
        val generation = ++refreshGeneration
        refreshedAt = System.currentTimeMillis()
        if (restart) restartedGeneration = generation
        val cached = listingCache[uri]?.takeIf { it.sortKey == _state.value.view.sort }
        _state.value = _state.value.copy(
            loading = cached == null,
            revalidating = cached != null,
            error = null,
            errorCode = null,
            files = cached?.files ?: emptyList(),
            serverView = cached?.serverView,
            nextToken = cached?.nextToken,
            parent = cached?.parent,
            connected = cached?.connected,
            loadingMore = false,
            offlineMode = false,
        )
        viewModelScope.launch {
            try {
                val shown = listedRows[uri] ?: 0
                var res = list(uri, pageSize = if (Connected.isConnected(uri)) PAGE_SIZE else shown.coerceIn(PAGE_SIZE, MAX_PAGE_SIZE))
                // Fylvo: more rows than one answer brings, and until all that is selected is found, so
                // nothing selected gets lost (a search over the folder selects other rows).
                val ids = res.files.mapTo(HashSet()) { it.id }
                fun allSelected() = _state.value.let { it.searchQuery != null && !it.localSearch } || ids.containsAll(idsOfSelected())
                while (
                    !Connected.isConnected(uri) && _state.value.selected.isNotEmpty() && (res.files.size < shown || !allSelected()) &&
                    !res.pagination.nextToken.isNullOrEmpty() && _state.value.currentUri == uri && generation == refreshGeneration
                ) {
                    val page = list(uri, res.pagination.nextToken, MAX_PAGE_SIZE)
                    page.files.mapTo(ids) { it.id }
                    res = res.copy(files = res.files + page.files, pagination = page.pagination)
                }
                // The user may have moved on while this was in flight, or a newer refresh started.
                if (_state.value.currentUri != uri || generation != refreshGeneration) return@launch
                rememberShareNames(uri, res)
                Connected.nameFromListing(uri, res.parent?.name)
                val serverView = res.view?.takeIf { follows(uri) }
                val files = sortFiles(res.files, serverView)
                listingCache[uri] = Listing(files, res.pagination.nextToken, _state.value.view.sort, serverView, res.parent, res.connected)
                listedRows[uri] = files.size
                _state.value = _state.value.copy(
                    loading = false,
                    revalidating = false,
                    serverView = serverView,
                    files = files,
                    nextToken = res.pagination.nextToken,
                    parent = res.parent,
                    connected = res.connected,
                    selected = keepListed(files),
                )
                // Fylvo: a kind chip in a folder filters these rows.
                if (_state.value.localSearch) runSearch()
                prefetchThumbs(files)
            } catch (e: Exception) {
                if (_state.value.currentUri != uri || generation != refreshGeneration) return@launch
                if (handleSessionExpiry(e)) return@launch
                // Fylvo: a connected storage that is gone or must be connected again shows its error,
                // never rows of it from before; the Home section learns the new state.
                if (Connected.isConnected(uri) && Connected.isStorageTrouble(e)) {
                    showStorageTrouble(uri, e)
                    return@launch
                }
                // Fylvo: no connection inside an offline folder: show the copies on this phone.
                val local = if (e is CancellationException || (e is ApiException && !e.isTransient)) null else offline.browse(uri)
                if (local != null && _state.value.currentUri == uri && generation == refreshGeneration) {
                    _state.value = _state.value.copy(
                        loading = false, revalidating = false, files = local, nextToken = null, parent = null, offlineMode = true,
                        selected = keepListed(local),
                    )
                    return@launch
                }
                // Fylvo: the offline lookup may have taken a while; the user may be elsewhere now.
                if (_state.value.currentUri != uri || generation != refreshGeneration) return@launch
                // Fylvo: the cursor of a cached connected listing may have expired; never use it.
                val dropToken = cached != null && Connected.isConnected(uri)
                if (dropToken) listingCache[uri] = cached!!.copy(nextToken = null)
                // Keep showing the cached files if we had them; only surface the error otherwise.
                _state.value = _state.value.copy(
                    loading = false,
                    revalidating = false,
                    nextToken = if (dropToken) null else _state.value.nextToken,
                    error = if (cached == null) userError(e) else null,
                    errorCode = if (cached == null) Connected.codeOf(e) else null,
                    // Fylvo: a message still waiting (an upload's result) is not dropped.
                    snackbar = if (cached != null) failure(e) else _state.value.snackbar,
                    // Fylvo: nothing listed to act on behind the error screen.
                    selected = if (cached == null && _state.value.searchQuery == null) emptySet() else _state.value.selected,
                )
            }
        }
    }

    /**
     * Fylvo: the selection after a real listing landed: only files that are still listed. The
     * placeholder a refresh shows first never prunes it, so a selection survives a refresh.
     */
    private fun keepListed(files: List<FileObject>): Set<String> {
        val selected = _state.value.selected
        // Fylvo: a selection in the search results has nothing to do with the folder behind them.
        return if (selected.isEmpty() || _state.value.searchQuery != null) selected else selectedIn(files)
    }

    fun loadMore(pageSize: Int = PAGE_SIZE) {
        val s = _state.value
        val token = s.nextToken ?: return
        val uri = s.currentUri
        // Fylvo: while a refresh runs, the token belongs to the cached listing it will replace.
        if (s.loadingMore || s.revalidating) return
        val generation = refreshGeneration
        _state.value = s.copy(loadingMore = true)
        viewModelScope.launch {
            try {
                val res = list(uri, token, pageSize)
                // The user may have navigated away; the page belongs to the old folder. Fylvo: a
                // refresh since then has a newer first page; this one would bring back old rows.
                if (_state.value.currentUri != uri || generation != refreshGeneration) return@launch
                // Fylvo: the sort changed on the web meanwhile: the cursor belongs to the old one.
                val shownView = _state.value.serverView
                if (shownView != null && res.view != null && (res.view["order"] != shownView["order"] || res.view["order_direction"] != shownView["order_direction"])) {
                    _state.value = _state.value.copy(loadingMore = false)
                    listingCache.remove(uri)
                    refresh()
                    return@launch
                }
                val files = sortFiles(_state.value.files + res.files, shownView)
                listingCache[uri] = Listing(files, res.pagination.nextToken, _state.value.view.sort, shownView, _state.value.parent, _state.value.connected)
                listedRows[uri] = files.size
                _state.value = _state.value.copy(
                    loadingMore = false,
                    files = files,
                    nextToken = res.pagination.nextToken,
                    selected = keepListed(files),
                )
            } catch (e: Exception) {
                if (_state.value.currentUri != uri || generation != refreshGeneration) return@launch
                if (handleSessionExpiry(e)) return@launch
                if (Connected.isConnected(uri)) {
                    when {
                        // Fylvo: the cursor expired: the listing starts again, once.
                        Connected.codeOf(e) == Connected.CODE_LISTING_EXPIRED && generation != restartedGeneration -> {
                            listingCache.remove(uri)
                            refresh(restart = true)
                            return@launch
                        }
                        Connected.isStorageTrouble(e) -> {
                            showStorageTrouble(uri, e)
                            return@launch
                        }
                        // A cursor that failed is not sent again; pull to refresh starts anew.
                        Connected.codeOf(e) == Connected.CODE_LISTING_EXPIRED -> {
                            listingCache[uri]?.let { listingCache[uri] = it.copy(nextToken = null) }
                            _state.value = _state.value.copy(loadingMore = false, nextToken = null, snackbar = failure(e))
                            return@launch
                        }
                    }
                }
                _state.value = _state.value.copy(loadingMore = false, snackbar = failure(e))
            }
        }
    }

    /** Fylvo: shared folders are shown by their name, also in paths and the folder picker. */
    private fun rememberShareNames(uri: String, res: io.github.svenbuild.fylvo.android.api.ListFileResponse) {
        res.files.forEach { f -> f.sharedRedirect?.let { CrUri.nameShare(it, f.name) } }
        if (CrUri.isShare(uri) && CrUri.isRoot(uri)) res.parent?.let { CrUri.nameShare(uri, it.name) }
    }

    /** Fylvo: a normal folder below My files whose stored view the phone follows (no sort sent). */
    private fun follows(uri: String): Boolean =
        followAccountView() && uri.startsWith(CrUri.MY_PREFIX) && !CrUri.isSearch(uri) && Category.fromUri(uri) == null

    private suspend fun list(uri: String, token: String? = null, pageSize: Int = PAGE_SIZE) =
        if (follows(uri)) {
            // Fylvo: the server sorts by the folder's stored (or inherited) view.
            repo.list(uri, pageToken = token, pageSize = pageSize)
        } else if (Category.fromUri(uri) != null) {
            // Categories read like a timeline, as in the Files app.
            repo.list(uri, pageToken = token, orderBy = "updated_at", orderDirection = "desc", pageSize = pageSize)
        } else {
            val by = _state.value.view.sort.by
            repo.list(
                uri,
                pageToken = token,
                // Fylvo: connected storages sort by name, size and modification time only.
                orderBy = (if (Connected.isConnected(uri)) Connected.sortFor(by) else by).apiName,
                orderDirection = _state.value.view.sort.apiDirection,
                pageSize = pageSize,
            )
        }

    /** True (and session torn down) when the error means we must log in again. */
    private suspend fun handleSessionExpiry(e: Exception): Boolean {
        if (e is ApiException && e.code == ApiException.CODE_LOGIN_REQUIRED) {
            onSessionExpired()
            return true
        }
        return false
    }

    fun navigateTo(file: FileObject) {
        if (!file.isFolder) return
        // Fylvo: a "Shared with me" entry opens the share it points to.
        file.sharedRedirect?.let { CrUri.nameShare(it, file.name) }
        val target = file.sharedRedirect ?: file.path
        val s = _state.value
        // Fylvo: going deeper keeps the way back of the opened place; elsewhere it ends.
        val origin = s.origin.takeIf { !s.home && !s.virtual && target.startsWith(s.currentUri) }
        _state.value = s.copy(
            currentUri = target, home = false, selected = emptySet(), placeTitle = null, origin = origin,
            placeRoot = s.placeRoot.takeIf { origin != null },
        )
        refresh()
    }

    /**
     * Fylvo: opens [uri] (a folder, a category, a search such as a tag) as a place of its own with
     * [title]; "up" from its top leads to [origin] ([ORIGIN_HOME], a URI, or null for the usual way).
     */
    fun openPlace(uri: String, title: String? = null, origin: String? = null) {
        _state.value = _state.value.copy(
            currentUri = uri, home = false, selected = emptySet(), placeTitle = title, origin = origin, placeRoot = uri.takeIf { origin != null },
        )
        refresh()
    }

    /** Up one folder; from the root folder or a category back to the home page. */
    fun navigateUp(): Boolean {
        val s = _state.value
        if (s.home) return false
        // Fylvo: from the top of a shared folder back to the list of shared folders.
        if (CrUri.isShare(s.currentUri) && CrUri.isRoot(s.currentUri)) {
            openCategory(Category.SHARED_WITH_ME)
            return true
        }
        // Fylvo: back to where the place was opened from (chip, home, a page).
        val origin = s.origin
        if (origin != null && s.atPlaceRoot) {
            if (origin == ORIGIN_HOME) goHome() else openPlace(origin)
            return true
        }
        if (s.category == Category.TRASH) {
            openMyFiles()
            return true
        }
        if (CrUri.isRoot(s.currentUri) || s.virtual) {
            goHome()
            return true
        }
        _state.value = s.copy(currentUri = CrUri.parent(s.currentUri), selected = emptySet())
        refresh()
        return true
    }

    fun goHome() {
        _state.value = _state.value.copy(home = true, currentUri = CrUri.MY_PREFIX, selected = emptySet(), placeTitle = null, origin = null, placeRoot = null)
        loadRecent()
    }

    fun openMyFiles() {
        _state.value = _state.value.copy(home = false, currentUri = CrUri.MY_PREFIX, selected = emptySet(), placeTitle = null, origin = null, placeRoot = null)
        refresh()
    }

    fun openCategory(category: Category, origin: String? = null) {
        _state.value = _state.value.copy(home = false, currentUri = category.uri, selected = emptySet(), placeTitle = null, origin = origin, placeRoot = null)
        refresh()
    }

    /** Newest files across the drive for the home page's Recent strip. */
    fun loadRecent() {
        connected.load()
        if (_state.value.recentLoading) return
        refreshedAt = System.currentTimeMillis()
        _state.value = _state.value.copy(recentLoading = true)
        viewModelScope.launch {
            runCatching {
                repo.list(Category.RECENT.uri, orderBy = "updated_at", orderDirection = "desc", pageSize = RECENT_COUNT)
            }.onSuccess { res ->
                _state.value = _state.value.copy(recent = res.files.filter { !it.isFolder }, recentLoading = false, recentFailed = false)
            }.onFailure { e ->
                _state.value = _state.value.copy(recentLoading = false, recentFailed = true)
                if (!handleSessionExpiry(e as? Exception ?: Exception(e))) {
                    // Fylvo: a waiting message (an upload's result) is not replaced.
                    _state.update { it.copy(snackbar = it.snackbar ?: failure(e)) }
                }
            }
        }
    }

    // ---- transfers --------------------------------------------------------

    private fun observeUploads() {
        viewModelScope.launch {
            workManager.getWorkInfosByTagFlow(BackgroundSync.TAG).collect { infos ->
                val syncs = infos.mapNotNull(BackgroundSync::statusOf)
                _state.value = _state.value.copy(backgroundSyncs = syncs)
            }
        }
        viewModelScope.launch {
            workManager.getWorkInfosByTagFlow(UploadWorker.TAG).collect { infos ->
                val statuses = infos.map(UploadStatus::from)
                _state.value = _state.value.copy(uploads = statuses.filter { it.active })
                statuses.filter { !it.active && announcedUploads.add(it.id) }.forEach(::announceUpload)
                if (statuses.any { !it.active }) workManager.pruneWork()
            }
        }
    }

    private fun announceUpload(u: UploadStatus) {
        val message = when {
            u.state == WorkInfo.State.CANCELLED -> UiText.Res(R.string.upload_cancelled)
            u.failed == 0 -> UiText.Plural(R.plurals.uploaded_files, u.uploaded, u.uploaded)
            u.uploaded == 0 -> u.error?.let { UiText.Res(R.string.upload_failed_reason, it) }
                ?: UiText.Res(R.string.upload_failed)
            // Fylvo: in a connected folder the reason is told too (an unknown outcome must not get lost).
            Connected.isConnected(u.parentUri) && u.error != null ->
                UiText.Res(R.string.uploaded_some_failed_reason, u.uploaded, u.failed, u.error)
            else -> UiText.Res(R.string.uploaded_some_failed, u.uploaded, u.failed)
        }
        _state.value = _state.value.copy(
            snackbar = UiMessage(message, long = Connected.isConnected(u.parentUri) && u.failed > 0),
            uploadsFailed = _state.value.uploadsFailed + if (u.failed > 0 || u.state != WorkInfo.State.SUCCEEDED) 1 else 0,
        )
        // Fylvo: a connected folder is listed again after any upload into it (an unknown outcome too).
        if (Connected.isConnected(u.parentUri)) listingCache.remove(u.parentUri)
        if (u.uploaded > 0 || Connected.isConnected(u.parentUri)) {
            if (_state.value.home) loadRecent() else if (u.parentUri == _state.value.currentUri) refresh()
        }
    }

    /**
     * Every name in [folderUri] for the upload conflict check, not only the loaded pages; falls
     * back to the loaded ones when the server cannot be asked.
     */
    suspend fun namesInFolder(folderUri: String): Set<String> =
        runCatching { repo.namesIn(folderUri) }.getOrElse { e ->
            if (e is kotlinx.coroutines.CancellationException) throw e
            // Fylvo: the loaded names only when they are of that folder.
            if (_state.value.currentUri == folderUri) _state.value.files.map { it.name }.toSet() else emptySet()
        }

    fun cancelUpload(context: android.content.Context, id: java.util.UUID) {
        // Off the main thread and beyond this screen; a waiting batch also gets its server
        // session cleaned up.
        @OptIn(kotlinx.coroutines.DelicateCoroutinesApi::class)
        kotlinx.coroutines.GlobalScope.launch(kotlinx.coroutines.Dispatchers.IO) {
            runCatching { UploadWorker.cancel(context, id) }
        }
    }

    /**
     * Fetches [file] into the app cache, reusing a previous copy when the size
     * still matches, and reports progress in [FilesUiState.downloading]. A
     * second call for a file already in flight cancels that download.
     */
    fun fetchForOpen(context: Context, file: FileObject, onReady: (File) -> Unit) {
        downloadJobs.remove(file.path)?.let {
            it.cancel()
            return
        }
        // Fylvo: already being saved by a download of several files.
        if (file.path in batchPaths) return
        // Fylvo: a file kept offline opens from its copy on this phone when that is the current
        // version (or there is no connection); otherwise from the server like any file. An edited
        // file opens from its working copy.
        if (state.value.isOffline(file) || state.value.editOf(file) != null) {
            viewModelScope.launch {
                val local = currentOfflineCopy(file)
                if (local != null) onReady(local) else fetchFromServer(context, file, onReady)
            }
            return
        }
        fetchFromServer(context, file, onReady)
    }

    private fun fetchFromServer(context: Context, file: FileObject, onReady: (File) -> Unit) {
        val dest = cacheFileFor(context, file)
        if (cachedCopy(dest, file)) {
            onReady(dest)
            return
        }
        // Fylvo: a download of several files may have claimed it while the offline copy was checked.
        if (file.path in batchPaths) return
        setDownloading(file.path, null)
        val job = viewModelScope.launch {
            try {
                // The exact version, so the cache under its version key holds that version.
                val url = repo.downloadUrl(file.path, entity = file.primaryEntity)
                repo.downloadToFile(url, dest) { done, total ->
                    setDownloading(file.path, if (total > 0) done.toFloat() / total else null)
                }
                markFresh(file)
                onReady(dest)
            } catch (_: CancellationException) {
                // user cancelled; nothing to say
            } catch (e: Exception) {
                // Fylvo: no connection: an older copy kept offline is better than nothing.
                val local = anyOfflineCopy(file)
                if (local != null) onReady(local)
                else {
                    val message = downloadFailure(file, e)
                    _state.update { it.copy(snackbar = message) }
                }
            } finally {
                releaseSingle(file.path, file.path, coroutineContext[Job])
            }
        }
        downloadJobs[file.path] = job
    }

    private fun setDownloading(path: String, fraction: Float?) {
        // Progress callbacks arrive every 256 KB; emitting each one recomposes
        // the whole file list. Throttle to ~5 updates a second; null (start)
        // and 1.0 (done) always pass through.
        val now = System.currentTimeMillis()
        val last = lastProgressAt[path] ?: 0L
        if (fraction != null && fraction < 1f && now - last < PROGRESS_INTERVAL_MS) return
        lastProgressAt[path] = now
        // Fylvo: atomic, progress arrives from download threads.
        _state.update { it.copy(downloading = it.downloading + (path to fraction)) }
    }

    private fun clearDownloading(path: String) {
        lastProgressAt.remove(path)
        _state.update { it.copy(downloading = it.downloading - path) }
    }

    /**
     * Fylvo: keyed by the file's version too, so an older copy of the same size is never reused.
     * A Google document is stored under its export name (Budget.xlsx), so apps know the type.
     */
    private fun cacheFileFor(context: Context, file: FileObject): File =
        File(File(context.cacheDir, "downloads"), file.id).resolve(file.primaryEntity.ifEmpty { "unknown" }).resolve(Connected.downloadName(file))

    /**
     * A cached download of exactly this version (none when the version is unknown). Fylvo: never
     * when the size is unknown (an export of a connected storage): a short copy could not be told.
     */
    private fun cachedCopy(dest: File, file: FileObject): Boolean =
        file.primaryEntity.isNotEmpty() && !Connected.sizeUnknown(file) && dest.exists() && dest.length() == file.size

    /**
     * Fylvo: the message for a failed download. Inside a connected storage a changed file
     * refreshes the listing, and trouble with the storage reloads the overview first, so a
     * storage that must be connected again says so.
     */
    private suspend fun downloadFailure(file: FileObject, e: Exception): UiMessage =
        failure(connectedError(file, e), fallback = R.string.download_failed)

    /**
     * Fylvo: [e] of a request for [file] as the app shows it. Outside connected storages it stays
     * as it is. Inside, content answers get their meaning (busy, changed); a changed file refreshes
     * the listing on screen, so opening it again asks for the new version; trouble with the storage
     * reloads the overview first, so a storage that must be connected again says so.
     */
    private suspend fun connectedError(file: FileObject, e: Throwable): Throwable {
        if (!Connected.isConnected(file.path)) return e
        val normalized = Connected.normalize(e)
        if (Connected.isChanged(normalized)) {
            refreshIfShowing(file)
        } else if (Connected.isStorageTrouble(e)) {
            connected.reload()
            if (connected.storageOf(file.path)?.needsReconnect == true) return ApiException(Connected.CODE_RECONNECT, e.message.orEmpty())
        }
        return normalized
    }

    /**
     * Fylvo: a viewer (image, video) got HTTP [status] for the content of [file]. Inside a
     * connected storage the text says what it means, and a changed file refreshes the listing;
     * null elsewhere (the viewer keeps its own text).
     */
    suspend fun contentFailed(file: FileObject, status: Int): UiText? {
        if (!Connected.isConnected(file.path)) return null
        return userError(connectedError(file, ApiException(status, "HTTP $status")))
    }

    /** Fylvo: refreshes the listing when the folder of [file] is on screen. */
    private fun refreshIfShowing(file: FileObject) {
        val s = _state.value
        // One refresh is enough (several viewer pages can report a change at once).
        if (s.loading || s.revalidating) return
        if (!s.home && s.searchQuery == null && CrUri.canonical(s.currentUri) == CrUri.canonical(CrUri.parent(file.path))) refresh()
    }

    /** Fylvo: the version to ask for when saving: pinned inside connected storages (the listed file). */
    private fun saveEntity(file: FileObject): String =
        if (Connected.isConnected(file.path)) file.primaryEntity else ""

    /**
     * Downloads [file] somewhere the user can actually find it: the MediaStore
     * Downloads collection on API 29+, the app's external files dir below that.
     * Folders come down as a server-built zip named "<folder>.zip". Progress
     * shows in [FilesUiState.downloading]; the snackbar reports the saved name.
     */
    /** Fylvo 1.6: [entity] saves that older version instead of the current one. */
    fun saveToDevice(context: Context, file: FileObject, entity: String? = null) {
        val key = "save:${file.path}"
        downloadJobs.remove(key)?.cancel()
        // Fylvo: already being saved by a download of several files.
        if (file.path in batchPaths) return
        setDownloading(file.path, null)
        val job = viewModelScope.launch {
            try {
                val saved = withContext(Dispatchers.IO) { saveToDeviceIo(context, file, entity) }
                _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.saved_file, saved.name), UiText.Res(R.string.open).takeIf { saved.uri != null }, saved.uri?.let { uri -> { openSaved(context, uri) } })) }
            } catch (_: CancellationException) {
                // user cancelled; nothing to say
            } catch (e: Exception) {
                val message = downloadFailure(file, e)
                _state.update { it.copy(snackbar = message) }
            } finally {
                releaseSingle(key, file.path, coroutineContext[Job])
            }
        }
        downloadJobs[key] = job
    }

    /** Fylvo: a download as it was saved; [uri] for other apps (null when there is none). */
    private class Saved(val name: String, val uri: android.net.Uri?)

    private fun openSaved(context: Context, uri: android.net.Uri) {
        if (!openWithSystem(context.applicationContext, uri)) _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.no_app_for_file))) }
    }

    /**
     * Fylvo: end of a single open or save job [me]. A replaced (cancelled) job must not drop the
     * entry or the progress mark of the job that took over the same file.
     */
    private fun releaseSingle(key: String, path: String, me: Job?) {
        if (downloadJobs[key] === me) downloadJobs.remove(key)
        val busy = downloadJobs[path] != null || downloadJobs["save:$path"] != null || path in batchPaths
        if (!busy) clearDownloading(path)
    }

    /**
     * Fylvo: paths claimed by the running download of several files (main thread only). Each is
     * released when its file is done; single open/save leave them alone meanwhile.
     */
    private val batchPaths = HashSet<String>()

    /**
     * Fylvo: saves several selected [files] one after another like [saveToDevice], with one
     * message at the end. One such download at a time; files already being fetched are skipped.
     */
    fun saveAllToDevice(context: Context, files: List<FileObject>) {
        if (_state.value.batchSaving) return
        val mine = files.filter { it.path !in _state.value.downloading }
        if (mine.isEmpty()) return
        // Claimed right away, before anything suspends, so a single open/save sees them.
        batchPaths += mine.map { it.path }
        _state.update { s -> s.copy(batchSaving = true, downloading = s.downloading + mine.map { it.path to null }) }
        val job = viewModelScope.launch {
            var saved = 0
            var lastError: Exception? = null
            var lastFailed: FileObject? = null
            var changedFile: FileObject? = null
            var changedError: Exception? = null
            try {
                for (file in mine) {
                    try {
                        withContext(Dispatchers.IO) { saveToDeviceIo(context, file) }
                        saved++
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        lastError = e
                        lastFailed = file
                        if (changedFile == null && Connected.isConnected(file.path) && Connected.isChanged(Connected.normalize(e))) {
                            changedFile = file
                            changedError = e
                        }
                    } finally {
                        batchPaths -= file.path
                        clearDownloading(file.path)
                    }
                }
                val failed = lastError
                // Fylvo: a file of a connected storage changed meanwhile: the listing is refreshed once
                // and the message says to try again.
                val changedOne = changedFile
                val changedCause = changedError
                val message = when {
                    saved == mine.size -> UiMessage(UiText.Plural(R.plurals.saved_files, saved, saved))
                    changedOne != null && changedCause != null -> downloadFailure(changedOne, changedCause).let {
                        // Some files were saved: the count stays the message, the changed one is to try again.
                        if (saved == 0) it else UiMessage(UiText.Res(R.string.saved_some_files, saved, mine.size), long = true)
                    }
                    saved == 0 && failed != null -> lastFailed?.let { downloadFailure(it, failed) } ?: failure(failed, fallback = R.string.download_failed)
                    else -> UiMessage(UiText.Res(R.string.saved_some_files, saved, mine.size))
                }
                _state.update { it.copy(snackbar = message) }
            } finally {
                // Cancelled: release what is left.
                mine.forEach { if (batchPaths.remove(it.path)) clearDownloading(it.path) }
                downloadJobs.remove(BATCH_SAVE_KEY)
                _state.update { it.copy(batchSaving = false) }
            }
        }
        downloadJobs[BATCH_SAVE_KEY] = job
    }

    // ---- Fylvo: sending the files themselves to another app ---------------------------------

    private var sendJob: Job? = null

    /** Fetches [files] (a copy on the phone is used) and hands them over in [FilesUiState.toSend], all or none. */
    fun sendFiles(context: Context, files: List<FileObject>) {
        if (sendJob?.isActive == true) return
        sendJob = viewModelScope.launch {
            var current = files.first()
            try {
                val ready = files.mapIndexed { i, file ->
                    current = file
                    var shown = -1
                    _state.update { it.copy(sending = Sending(file.name, i, files.size)) }
                    localCopy(context, file) { part ->
                        val percent = ((part ?: 0f) * 100).toInt()
                        if (percent != shown) {
                            shown = percent
                            _state.update { s -> s.copy(sending = s.sending?.copy(fraction = part)) }
                        }
                    }
                }
                _state.update { it.copy(toSend = ready) }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                val message = downloadFailure(current, e)
                _state.update { it.copy(snackbar = message) }
            } finally {
                _state.update { it.copy(sending = null) }
            }
        }
    }

    fun cancelSending() {
        sendJob?.cancel()
    }

    fun sendTaken() = _state.update { it.copy(toSend = null) }

    private suspend fun saveToDeviceIo(context: Context, file: FileObject, entity: String? = null): Saved {
        val archive = file.isFolder
        val url = repo.downloadUrl(file.path, archive = archive, entity = entity ?: saveEntity(file))
        val displayName = if (archive) "${file.name}.zip" else Connected.downloadName(file)
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            val mime = if (archive) "application/zip"
            else java.net.URLConnection.guessContentTypeFromName(displayName) ?: "application/octet-stream"
            val uri = io.github.svenbuild.fylvo.android.util.saveToDownloads(context, displayName, mime) { out -> streamTo(url, out, file.path) }
            return Saved(displayName, uri)
        }
        // API 28: no MediaStore Downloads collection; the app-specific external
        // dir needs no permission and survives cache eviction.
        val dir = context.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS)
            ?: File(context.filesDir, "downloads")
        dir.mkdirs()
        var dest = File(dir, displayName)
        var n = 1
        // Fylvo: the name is taken at once (createNewFile is atomic), so two saves of files with the
        // same name running at the same time never write into the same file.
        while (!dest.createNewFile()) {
            dest = File(dir, if (archive) "${file.name} ($n).zip" else numberedName(displayName, n))
            n++
        }
        try {
            repo.downloadToFile(url, dest) { done, total ->
                setDownloading(file.path, if (total > 0) done.toFloat() / total else null)
            }
        } catch (e: Exception) {
            dest.delete()
            throw e
        }
        return Saved(dest.name, runCatching { androidx.core.content.FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", dest) }.getOrNull())
    }

    /** Fylvo: "Budget (1).xlsx" for a taken "Budget.xlsx"; a name without extension gets " (1)" at the end. */
    private fun numberedName(name: String, n: Int): String {
        val dot = name.lastIndexOf('.')
        return if (dot > 0) "${name.substring(0, dot)} ($n)${name.substring(dot)}" else "$name ($n)"
    }

    /** Streams a download [url] into [out] with throttled progress for [path]. */
    private suspend fun streamTo(url: String, out: OutputStream, path: String) {
        val resp = repo.download(url)
        if (!resp.isSuccessful) {
            resp.errorBody()?.close()
            throw ApiException(resp.code(), "Download failed: HTTP ${resp.code()}")
        }
        val body = resp.body() ?: throw ApiException(-1, "Empty download")
        val total = body.contentLength()
        var done = 0L
        val buffer = ByteArray(256 * 1024)
        body.byteStream().use { input ->
            out.use { output ->
                while (true) {
                    currentCoroutineContext().ensureActive()
                    val read = input.read(buffer)
                    if (read < 0) break
                    output.write(buffer, 0, read)
                    done += read
                    setDownloading(path, if (total > 0) done.toFloat() / total else null)
                }
            }
        }
    }

    /** Signed inline URL for streaming a preview (image, video, audio). */
    suspend fun previewUrl(file: FileObject): String {
        currentOfflineCopy(file)?.let { return android.net.Uri.fromFile(it).toString() }
        return try {
            // Fylvo: inside a connected storage the listed version, so a replaced file is not shown.
            repo.contentUrl(file.path, entity = saveEntity(file)).also { markFresh(file) }
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            anyOfflineCopy(file)?.let { android.net.Uri.fromFile(it).toString() } ?: throw connectedError(file, e)
        }
    }

    /**
     * Fylvo: the copy on this phone of a file kept offline when it is the version the listing
     * shows (any copy while the folder is shown from the phone); null otherwise.
     */
    private suspend fun currentOfflineCopy(file: FileObject): File? = when {
        // Fylvo: the working copy first (also outside an offline root, it may have outlived it).
        _state.value.editOf(file) != null -> edits.workingCopy(file.id) ?: offline.localCopy(file.path, entity = file.primaryEntity.ifEmpty { null })
        !_state.value.isOffline(file) -> null
        _state.value.offlineMode -> offline.localCopy(file.path)
        file.primaryEntity.isNotEmpty() -> offline.localCopy(file.path, entity = file.primaryEntity)
        else -> null
    }

    /**
     * Fylvo: any copy on this phone, for when the server answered with an error or cannot be
     * reached; says that it may be outdated.
     */
    private suspend fun anyOfflineCopy(file: FileObject): File? {
        if (!_state.value.isOffline(file)) return null
        val local = offline.localCopy(file.path) ?: return null
        _state.value = _state.value.copy(
            snackbar = UiMessage(UiText.Res(R.string.offline_copy_may_be_outdated)),
            staleCopies = _state.value.staleCopies + file.path,
        )
        return local
    }

    /** The server answered for [file] again: no "may be outdated" note for it any more. */
    private fun markFresh(file: FileObject) {
        if (file.path in _state.value.staleCopies) _state.value = _state.value.copy(staleCopies = _state.value.staleCopies - file.path)
    }

    /** Local copy for renderers that need a file (PDF, text); downloads if missing. */
    suspend fun localCopy(context: Context, file: FileObject, onProgress: (Float?) -> Unit): File {
        currentOfflineCopy(file)?.let { return it }
        val dest = cacheFileFor(context, file)
        if (cachedCopy(dest, file)) return dest
        return try {
            val url = repo.downloadUrl(file.path, entity = file.primaryEntity)
            repo.downloadToFile(url, dest) { done, total -> onProgress(if (total > 0) done.toFloat() / total else null) }
            markFresh(file)
            dest
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            anyOfflineCopy(file) ?: throw connectedError(file, e)
        }
    }

    /** Files of [rows] (the list on screen) that open in the in-app viewer with [file], in list order. */
    fun previewableSiblings(file: FileObject, rows: List<FileObject>): List<FileObject> {
        val kind = FileKind.of(file)
        val gallery = kind == FileKind.IMAGE || kind == FileKind.VIDEO
        return rows.filter {
            // Fylvo: inside a connected storage only rows that may be opened in the app.
            !it.isFolder && !it.isUploading &&
                (!Connected.isConnected(it.path) || (Connected.tapAction(it) == Connected.Tap.OPEN && !Connected.sizeUnknown(it))) && if (gallery) FileKind.of(it).let { k -> k == FileKind.IMAGE || k == FileKind.VIDEO } else FileKind.of(it) == kind
        }.ifEmpty { listOf(file) }
    }

    // ---- view preferences -------------------------------------------------

    fun toggleViewMode() {
        val s = _state.value
        val next = if (s.effectiveMode == ViewMode.LIST) ViewMode.GRID else ViewMode.LIST
        // Fylvo: following the account: the folder's view is saved on the server, like the web app.
        if (s.serverView != null) {
            writeViewHere { io.github.svenbuild.fylvo.android.data.prefs.MobileView.withLayout(it, if (next == ViewMode.LIST) "list" else "grid") }
            return
        }
        viewModelScope.launch {
            if (s.category?.gallery == true) viewSettings.setGalleryMode(next) else viewSettings.setMode(next)
        }
    }

    /** Picking the active key again flips the direction, like the Files app. */
    fun sortBy(by: SortBy) {
        val cur = _state.value.activeSort
        // Fylvo: inside a connected storage a saved "created" sort counts as the "modified" it is shown as.
        val shown = if (_state.value.inConnected) Connected.sortFor(cur.by) else cur.by
        val next = if (shown == by) SortOrder(by, ascending = !cur.ascending)
        else SortOrder(by, ascending = by == SortBy.NAME)
        if (_state.value.serverView != null) {
            writeViewHere { io.github.svenbuild.fylvo.android.data.prefs.MobileView.withSort(it, next.by.apiName, next.ascending) }
            return
        }
        viewModelScope.launch { viewSettings.setSort(next) }
    }

    /** Fylvo: saves the view of the folder on screen on the server, then lists it again. */
    private fun writeViewHere(change: (kotlinx.serialization.json.JsonObject) -> kotlinx.serialization.json.JsonObject) {
        val uri = _state.value.currentUri
        viewModelScope.launch {
            val failed = writeFolderView(uri, change)
            if (failed != null) {
                _state.value = _state.value.copy(snackbar = UiMessage(if (failed.isEmpty()) UiText.Res(R.string.customize_save_failed) else UiText.Raw(failed)))
                return@launch
            }
            listingCache.remove(uri)
            if (!viewSettings.viewSyncHintShown.first()) {
                viewSettings.setViewSyncHintShown()
                _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.view_saved_account)))
            }
            if (_state.value.currentUri == uri) refresh()
        }
    }

    // ---- selection --------------------------------------------------------

    private fun idsOfSelected(): Set<String> = _state.value.selected.mapNotNullTo(HashSet()) { selectedIds[it]?.ifEmpty { null } }

    /** Fylvo: the selection after [rows] were listed anew: the same files, under the address they have now. */
    private fun selectedIn(rows: List<FileObject>): Set<String> {
        val ids = idsOfSelected()
        // Of an address listed twice the later row is the newer one.
        return rows.associateBy { it.path }.values.filter { it.id in ids }.mapTo(LinkedHashSet()) { row -> row.path.also { selectedIds[it] = row.id } }
    }

    fun toggleSelected(file: FileObject) {
        val cur = _state.value.selected
        select(if (file.path in cur) cur - file.path else cur + file.path, listOf(file))
    }

    /** Fylvo: the selection while a finger drags over the list. */
    fun setSelected(paths: Set<String>) = select(paths, _state.value.shownFiles)

    /** [rows]: what [paths] newly selects is among them. */
    private fun select(paths: Set<String>, rows: List<FileObject>) {
        val cur = _state.value.selected
        selectedIds.keys.retainAll(cur)
        rows.forEach { if (it.path in paths && it.path !in cur) selectedIds[it.path] = it.id }
        _state.update { it.copy(selected = paths) }
    }

    /** Select or clear a whole date group from its header control; unfinished uploads stay out. */
    fun toggleGroup(files: List<FileObject>) {
        val paths = files.filter { !it.isUploading }.map { it.path }
        val cur = _state.value.selected
        select(if (paths.all { it in cur }) cur - paths.toSet() else cur + paths, files)
    }

    /**
     * Every file except unfinished uploads (only a direct long press selects one of those). Fylvo:
     * also those not loaded yet; not in a connected storage, where every page costs the provider a
     * request. Ends when the selection is cleared or another place is opened.
     */
    fun selectAll() {
        val seen = HashSet<String>()
        // Only rows that are new here: one deselected meanwhile stays so.
        fun select() {
            val rows = _state.value.shownFiles.filter { !it.isUploading && seen.add(it.path) }
            select(_state.value.selected + rows.map { it.path }, rows)
        }
        select()
        val start = _state.value
        if (start.selected.isEmpty() || start.selectingAll) return
        // A kind chip in a folder filters its rows: the folder is what has more pages.
        val local = start.localSearch
        val search = start.searchQuery != null && !local
        if (if (search) start.searchNextToken == null else start.nextToken == null || start.inConnected) return
        _state.update { it.copy(selectingAll = true) }
        viewModelScope.launch {
            try {
                val round = searchRound
                var before: Any? = null
                while (true) {
                    val s = _state.first { if (search) !it.searchLoading && !it.searchLoadingMore else !it.loading && !it.revalidating && !it.loadingMore }
                    if (s.selected.isEmpty() || s.localSearch != local || (s.searchQuery != null) != (search || local) || if (search) round != searchRound else s.currentUri != start.currentUri) break
                    val token = (if (search) s.searchNextToken else s.nextToken)
                    if (local) runSearch()
                    select()
                    if (token == null) break
                    // Nothing new came: the page failed. Never a part that looks like everything.
                    val now = token to (if (search) s.searchResults else s.files).size
                    if (now == before) {
                        _state.update { it.copy(snackbar = UiMessage(UiText.Plural(R.plurals.select_all_partly, it.selected.size, it.selected.size), long = true)) }
                        break
                    }
                    before = now
                    if (search) searchMore() else loadMore(MAX_PAGE_SIZE)
                }
            } finally {
                _state.update { it.copy(selectingAll = false) }
            }
        }
    }

    fun clearSelection() {
        _state.value = _state.value.copy(selected = emptySet())
    }

    /**
     * Fylvo: a move or delete inside a connected storage. The row ids are those taken when the
     * action started ([ids]) or, if none were given, those of the listed rows. At most
     * [Connected.BATCH_LIMIT] addresses per request, one request after the other; the first
     * failure stops the rest. Afterwards the done paths leave the selection, the listings of the
     * folders involved are dropped and the folder on screen is listed again from the start (a
     * write ends its paging); the message counts only what was done.
     */
    private fun connectedWrite(
        paths: List<String>,
        ids: Map<String, String>?,
        target: String?,
        done: (Int) -> UiText,
        send: suspend (List<String>, Map<String, String>) -> Unit,
    ) {
        val rowIds = ids ?: Connected.idsOf(_state.value.files.filter { it.path in paths })
        viewModelScope.launch {
            val result = connectedBatches(paths) { chunk -> send(chunk, rowIds.filterKeys { it in chunk }) }
            val folders = paths.map(CrUri::parent).toSet() + listOfNotNull(target)
            listingCache.keys.removeAll { it in folders }
            val n = result.done.size
            val message = when (val e = result.error) {
                null -> UiMessage(done(n))
                else -> if (n == 0) failure(e, paths)
                else UiMessage(UiText.Res(R.string.connected_partly_done, n, paths.size, failure(e, paths).text), long = true)
            }
            _state.update { it.copy(selected = it.selected - result.done.toSet(), snackbar = message) }
            if (result.error != null && handleSessionExpiry(result.error)) return@launch
            val shown = _state.value
            if (!shown.home && shown.currentUri in folders) refresh()
        }
    }

    /**
     * Fylvo: a failed request on [paths]. A batch that failed only in part changed the folder
     * anyway, and one that names files that are not there (any more) shows that the lists are old:
     * what is on screen is loaded again (the message stays).
     */
    private fun reportFailure(e: Throwable, paths: List<String>) {
        _state.value = _state.value.copy(snackbar = failure(e, paths))
        if (isOutdated(e)) reload()
    }

    private fun isOutdated(e: Throwable): Boolean =
        (e as? ApiException)?.code in setOf(ErrorText.CODE_BATCH_NOT_COMPLETED, ErrorText.CODE_OTHER_FILE, ApiException.CODE_PATH_NOT_EXIST, 409)

    /** Fylvo: true once the one-time selection hint was asked for in this run. */
    private var selectionHintAsked = false

    /**
     * Fylvo: shows the one-time hint about long press and drag, unless it was shown before. When
     * another message is waiting it does nothing; the screen asks again once that one is gone.
     */
    fun showSelectionHint() {
        if (selectionHintAsked || _state.value.snackbar != null) return
        selectionHintAsked = true
        viewModelScope.launch {
            if (viewSettings.selectionHintShown.first()) return@launch
            if (_state.value.snackbar != null) {
                selectionHintAsked = false
                return@launch
            }
            _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.selection_hint), long = true))
            viewSettings.setSelectionHintShown()
        }
    }

    /**
     * Move or copy [paths] into [dst]; the list refreshes and the cache for both folders is dropped.
     * Fylvo: inside a connected storage [ids] are the row ids taken when the action started (the
     * listed rows are asked otherwise) and [dstId] the id of the target folder as listed. Copy is
     * never offered there.
     */
    fun moveTo(paths: List<String>, dst: String, copy: Boolean, ids: Map<String, String>? = null, dstId: String? = null) {
        if (paths.isEmpty()) return
        if (Connected.isConnected(dst) || paths.any(Connected::isConnected)) {
            val target = dstId?.takeIf { it.isNotEmpty() }?.let { mapOf(dst to it) }.orEmpty()
            connectedWrite(paths, ids, dst, done = { n -> UiText.Plural(R.plurals.moved_items, n, n, CrUri.displayName(dst)) }) { chunk, chunkIds ->
                repo.move(chunk, dst, copy = false, ids = chunkIds + target)
            }
            return
        }
        // Fylvo: what is in the target already: a copy gets a free name, a move has nothing to do.
        val (here, others) = paths.partition { CrUri.canonical(CrUri.parent(it)) == CrUri.canonical(dst) }
        if (!copy && others.isEmpty()) {
            _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.move_already_here))) }
            return
        }
        viewModelScope.launch {
            // All in one request, so none of them replaces another one.
            val sent = if (copy) paths else others
            val all = MoveConflict(sent, dst, copy, ids = idsFor(sent, ids))
            transfer(all, ON_CONFLICT_KEEP_BOTH.takeIf { others.isEmpty() }, own = if (copy) here.size else 0)
        }
    }

    /** Fylvo: the answer to [FilesUiState.moveConflict] (one of ON_CONFLICT_*, for all names); null cancels. */
    fun resolveMoveConflict(onConflict: String?) {
        val conflict = _state.value.moveConflict ?: return
        _state.update { it.copy(moveConflict = null) }
        if (onConflict != null) viewModelScope.launch { transfer(conflict, onConflict) }
    }

    /**
     * Fylvo: moves or copies what [m] names, outside connected storages. Without [onConflict] taken names
     * are asked about (an older server answers with its error instead), as are those that were taken after
     * the user chose to replace the others. [own]: how many are copied into the folder they are in;
     * those need no question, they get a free name.
     */
    private suspend fun transfer(m: MoveConflict, onConflict: String?, own: Int = 0) {
        val (paths, dst, copy) = m
        val count = paths.size - if (onConflict == ON_CONFLICT_SKIP) m.clash.total else 0
        // Undo of a replacing move would leave the replaced file in the trash.
        val undo = !copy && onConflict != ON_CONFLICT_REPLACE
        val rows = if (undo && (paths + dst).all { CrUri.root(it) == CrUri.MY_PREFIX }) rowIds(paths) else null
        try {
            repo.move(
                paths, dst, copy, ids = m.ids, onConflict = onConflict, reportConflicts = onConflict == null,
                replaceNames = m.clash.names.takeIf { onConflict == ON_CONFLICT_REPLACE },
            )
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            val clash = (e as? ApiException)?.nameClash
            when {
                clash == null -> reportFailure(e, paths)
                onConflict == null && clash.total == own -> transfer(m, ON_CONFLICT_KEEP_BOTH)
                else -> _state.update { it.copy(moveConflict = m.copy(clash = clash)) }
            }
            return
        }
        listingCache.remove(dst)
        if (!copy) dropRows(paths)
        val text = if (copy) R.plurals.copied_items else R.plurals.moved_items
        val message = UiMessage(
            UiText.Plural(text, count, count, CrUri.displayName(dst)),
            actionLabel = UiText.Res(R.string.undo).takeIf { rows != null },
            action = rows?.let { { undoMove(it, dst, count) } },
        )
        // Fylvo: moved files leave the selection; after a copy it is done.
        _state.update { it.copy(selected = if (copy) emptySet() else it.selected - paths.toSet(), snackbar = if (count > 0) message else null) }
        reload()
    }

    /**
     * Fylvo: moves back what a move of [rows] (id to old address) put into [dst]: only the files with
     * the same ids that are still there. One whose name is taken there comes back under a free one, nothing
     * is replaced. A folder that refuses its files does not hold up the others.
     */
    private fun undoMove(rows: Map<String, String>, dst: String, count: Int) {
        viewModelScope.launch {
            try {
                val found = ArrayList<FileObject>()
                var token: String? = null
                do {
                    val page = repo.list(dst, pageToken = token, pageSize = 500)
                    found += page.files.filter { it.id in rows }
                    token = page.pagination.nextToken
                } while (found.size < rows.size && !token.isNullOrEmpty())
                var moved = 0
                var refused: Exception? = null
                found.groupBy { CrUri.parent(rows.getValue(it.id)) }.forEach { (parent, files) ->
                    listingCache.remove(parent)
                    try {
                        repo.move(files.map { it.path }, parent, copy = false, ids = Connected.idsOf(files), onConflict = ON_CONFLICT_KEEP_BOTH)
                    } catch (e: CancellationException) {
                        throw e
                    } catch (e: Exception) {
                        refused = refused ?: e
                        return@forEach
                    }
                    moved += files.size
                    // "Keep both" had given it another name, or just now gave it one.
                    files.forEach { f ->
                        val name = CrUri.fileName(rows.getValue(f.id))
                        if (f.name == name) return@forEach
                        try {
                            repo.fileById(f.id)?.let { repo.rename(it.path, name, Connected.idsOf(listOf(it))) }
                        } catch (e: CancellationException) {
                            throw e
                        } catch (e: Exception) {
                            // It is back all the same, under the other name.
                        }
                    }
                }
                val error = refused
                val message = when {
                    error != null && moved == 0 -> failure(error)
                    moved < count -> UiMessage(UiText.Res(R.string.moved_back_some, moved, count))
                    else -> UiMessage(UiText.Plural(R.plurals.moved_back_items, moved, moved))
                }
                _state.update { it.copy(snackbar = message) }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                _state.update { it.copy(snackbar = failure(e)) }
            }
            listingCache.remove(dst)
            reload()
        }
    }

    /** Fylvo: the ids of rows on screen, to their addresses; null unless all are known. */
    private fun rowIds(paths: List<String>): Map<String, String>? {
        val s = _state.value
        val known = (if (s.home && s.searchQuery == null) s.recent else s.shownFiles).associate { it.path to it.id }
        return paths.associateBy { known[it].orEmpty() }.takeIf { "" !in it && it.size == paths.size }
    }

    /** Fylvo: the ids to send for [paths]: those taken when the action started ([taken]), else those of the rows on screen. */
    private fun idsFor(paths: List<String>, taken: Map<String, String>?): Map<String, String> {
        val s = _state.value
        val ids = taken ?: Connected.idsOf(if (s.home && s.searchQuery == null) s.recent else s.shownFiles)
        val wanted = paths.toSet()
        return ids.filterKeys { it in wanted }
    }

    /** Fylvo: [paths] are not where they were any more: they leave every list at once. */
    private fun dropRows(paths: List<String>) {
        val gone = paths.toSet()
        fun List<FileObject>.left() = filter { it.path !in gone }
        listingCache.replaceAll { _, l -> if (l.files.any { it.path in gone }) l.copy(files = l.files.left()) else l }
        _state.update { it.copy(files = it.files.left(), searchResults = it.searchResults.left(), recent = it.recent.left()) }
    }

    /**
     * Subfolders of [uri] for the folder picker. Fylvo: inside a connected storage only folders that
     * may be entered, and the listed folder itself is kept for [pickerAllowsMoveInto].
     */
    suspend fun listFolders(uri: String): List<FileObject> {
        // Only what this listing says counts: an earlier one is forgotten first. Fylvo: kept for
        // every folder, so a share target chosen in the picker has its id.
        val key = CrUri.canonical(uri)
        pickerFolders.remove(key)
        val (folders, parent) = repo.listFoldersWithParent(uri)
        if (parent != null) pickerFolders[key] = parent
        return if (Connected.isConnected(uri)) folders.filter(Connected::canEnter) else folders
    }

    /**
     * Fylvo: folders the picker listed inside connected storages, by address. A state map, so the
     * picker's buttons follow when a listing arrives (written on the main thread by the picker).
     */
    private val pickerFolders = androidx.compose.runtime.mutableStateMapOf<String, FileObject>()

    /** Fylvo: the picker may move into (and create in) [uri]: always outside connected storages. */
    fun pickerAllowsMoveInto(uri: String): Boolean =
        !Connected.isConnected(uri) || Connected.canCreateIn(pickerFolders[CrUri.canonical(uri)])

    /** Fylvo 1.6: the folder [uri] as the picker listed it (its rights decide archive targets). */
    fun pickerFolder(uri: String): FileObject? = pickerFolders[CrUri.canonical(uri)]

    /** Fylvo: the id of the folder [uri] as the picker listed it (sent with a move), or null. */
    fun pickerFolderId(uri: String): String? = pickerFolders[CrUri.canonical(uri)]?.id?.takeIf { it.isNotEmpty() }

    // ---- search -----------------------------------------------------------
    //
    // Name search through the listing API's ?name= filter (case-folded), not
    // the /file/search full-text endpoint: that one is off unless the admin
    // enabled FTS, and answered "feature not enabled" on a stock server.

    private var searchJob: Job? = null
    /** Fylvo 1.6: when each folder was last read again for a stale preview. */
    private val staleReloads = mutableMapOf<String, Long>()
    /** Fylvo 1.6: counts every new or ended search; a later page counts only for its own one. */
    private var searchRound = 0

    /** Opens search; scoped to the current folder when inside one, otherwise everywhere. */
    fun openSearch() {
        val s = _state.value
        val scope = if (!s.home && !s.virtual && CrUri.isSearchScope(s.currentUri)) s.currentUri else null
        _state.value = s.copy(
            searchQuery = "", searchScope = scope, searchType = null, searchResults = emptyList(), selected = emptySet(),
            searchFilters = io.github.svenbuild.fylvo.android.util.SearchFilters(), searchFullText = false,
            searchSnippets = emptyMap(), searchFullTextTotal = 0,
        )
    }

    /** Fylvo 1.6: the search's filters. */
    fun setSearchFilters(filters: io.github.svenbuild.fylvo.android.util.SearchFilters) {
        _state.value = _state.value.copy(searchFilters = filters)
        runSearch()
    }

    /** Fylvo 1.6: search inside file contents instead of names. */
    fun setSearchFullText(on: Boolean) {
        _state.value = _state.value.copy(searchFullText = on, searchResults = emptyList(), searchSnippets = emptyMap())
        runSearch()
    }

    fun setSearchScope(folder: String?) {
        _state.value = _state.value.copy(searchScope = folder)
        runSearch()
    }

    fun setSearchType(type: Category?) {
        _state.value = _state.value.copy(searchType = type)
        runSearch()
    }

    /** Called as the user types; results are fetched after a short pause. */
    fun search(query: String) {
        _state.value = _state.value.copy(searchQuery = query)
        // Fylvo 1.6: a pasted link is offered to open (FilesScreen), never searched for.
        if (io.github.svenbuild.fylvo.android.util.ShareLinks.looksLikeLink(query)) {
            searchJob?.cancel()
            searchRound++
            _state.update { it.copy(searchResults = emptyList(), searchNextToken = null, searchLoading = false, searchLoadingMore = false, searchError = null) }
            return
        }
        runSearch(debounceMs = 300)
    }

    /**
     * Fylvo 1.6: the search address with every filter (util/SearchQuery). In full-text mode the
     * key is "fulltext:<query>" (that search has no address). A category replaces the name on the
     * server; its results are matched by name in the app ([matchSearch]).
     */
    private fun searchUri(): String? {
        val s = _state.value
        val q = s.searchQuery?.trim().orEmpty()
        if (io.github.svenbuild.fylvo.android.util.ShareLinks.looksLikeLink(q)) return null
        if (s.searchFullText) return if (q.length >= 2) "fulltext:$q" else null
        val base = s.searchScope ?: CrUri.MY_PREFIX
        val category = s.searchType?.filter?.substringAfter("category=", "")?.ifEmpty { null }
        return io.github.svenbuild.fylvo.android.util.SearchQuery.build(base, q, s.searchFilters, category)
    }

    /** Fylvo 1.6: pages asked for by themselves (a category filtered in the app can leave a page short). */
    private var autoPages = 0

    /** A short filtered list cannot be scrolled to load more: the next pages come by themselves (at most 10). */
    private fun fillShortPage() {
        val s = _state.value
        if (s.searchType != null && s.searchResults.size < 20 && s.searchNextToken != null && autoPages < 10) {
            autoPages++
            searchMore()
        }
    }

    /** Fylvo 1.6: category results hold only names with every word of the query. */
    private fun matchSearch(files: List<FileObject>): List<FileObject> {
        val s = _state.value
        val q = s.searchQuery?.trim().orEmpty()
        return if (s.searchType != null && q.isNotEmpty()) files.filter { io.github.svenbuild.fylvo.android.util.SearchQuery.matches(it.name, q) } else files
    }

    /** Fylvo 1.6: one page of the full-text search, as rows and their snippets. */
    private suspend fun fullTextPage(query: String, offset: Int): Triple<List<FileObject>, Map<String, String>, io.github.svenbuild.fylvo.android.api.FullTextResult> {
        val res = repo.fullTextSearch(query, offset)
        return Triple(res.hits.map { it.file }, res.hits.associate { it.file.path to it.content }, res)
    }

    private fun localKinds(category: Category): Set<FileKind> = when (category) {
        Category.IMAGES -> setOf(FileKind.IMAGE)
        Category.VIDEOS -> setOf(FileKind.VIDEO)
        Category.AUDIO -> setOf(FileKind.AUDIO)
        else -> setOf(FileKind.DOCUMENT, FileKind.PDF, FileKind.SPREADSHEET, FileKind.PRESENTATION, FileKind.CODE)
    }

    /** [rows]: the same search again: at least so many results and all that is selected, so nothing selected gets lost. */
    private fun runSearch(debounceMs: Long = 0, rows: Int = 0) {
        searchJob?.cancel()
        searchRound++
        // A kind chip inside a folder only filters the rows of that folder; nothing is searched.
        val localKind = _state.value.searchType
        if (localKind != null && _state.value.localSearch) {
            val q = _state.value.searchQuery?.trim().orEmpty()
            val rows = _state.value.files.filter { !it.isFolder && FileKind.of(it) in localKinds(localKind) }
            val found = if (q.isEmpty()) rows else rows.filter { io.github.svenbuild.fylvo.android.util.SearchQuery.matches(it.name, q) }
            _state.value = _state.value.copy(
                searchResults = found, selected = selectedIn(found),
                searchNextToken = null, searchLoading = false, searchLoadingMore = false, searchError = null,
            )
            return
        }
        val uri = searchUri()
        if (uri == null) {
            _state.value = _state.value.copy(searchResults = emptyList(), selected = emptySet(), searchNextToken = null, searchLoading = false, searchLoadingMore = false, searchError = null)
            return
        }
        _state.value = _state.value.copy(searchLoading = true, searchError = null, searchLoadingMore = false)
        searchJob = viewModelScope.launch {
            if (debounceMs > 0) kotlinx.coroutines.delay(debounceMs)
            try {
                if (uri.startsWith("fulltext:")) {
                    var (files, snippets, res) = fullTextPage(uri.removePrefix("fulltext:"), 0)
                    val total = res.total
                    while (wantsMore(rows, files)) {
                        val token = res.nextToken(files.size < total) ?: break
                        val page = fullTextPage(uri.removePrefix("fulltext:"), token.toIntOrNull() ?: files.size)
                        val more = page.first.filter { f -> files.none { it.path == f.path } }
                        res = page.third
                        if (more.isEmpty() && res.next == null) break
                        files = files + more
                        snippets = snippets + page.second
                    }
                    _state.value = _state.value.copy(
                        searchLoading = false, searchResults = files, searchSnippets = snippets, searchFullTextTotal = total, selected = selectedIn(files),
                        searchNextToken = res.nextToken(files.size < total),
                    )
                    prefetchThumbs(files)
                    return@launch
                }
                var res = repo.list(uri, orderBy = "updated_at", orderDirection = "desc")
                autoPages = 0
                var found = matchSearch(res.files)
                while (wantsMore(rows, found) && !res.pagination.nextToken.isNullOrEmpty()) {
                    res = repo.list(uri, pageToken = res.pagination.nextToken, orderBy = "updated_at", orderDirection = "desc", pageSize = MAX_PAGE_SIZE)
                    found = found + matchSearch(res.files)
                }
                _state.value = _state.value.copy(
                    searchLoading = false,
                    searchResults = found,
                    selected = selectedIn(found),
                    searchNextToken = res.pagination.nextToken,
                )
                prefetchThumbs(found)
                fillShortPage()
            } catch (_: CancellationException) {
            } catch (e: Exception) {
                if (!handleSessionExpiry(e)) _state.value = _state.value.copy(searchLoading = false, searchError = userError(e))
            }
        }
    }

    private fun wantsMore(rows: Int, found: List<FileObject>): Boolean =
        rows > 0 && (found.size < rows || !found.mapTo(HashSet()) { it.id }.containsAll(idsOfSelected()))

    fun searchMore() {
        val s = _state.value
        val token = s.searchNextToken ?: return
        val uri = searchUri() ?: return
        if (s.searchLoadingMore || s.searchLoading) return
        _state.value = s.copy(searchLoadingMore = true)
        // The same search still (a category search has one address for every text; A, B, A again is a new one).
        val round = searchRound
        fun sameSearch() = searchRound == round && searchUri() == uri
        viewModelScope.launch {
            try {
                if (uri.startsWith("fulltext:")) {
                    val shown = _state.value.searchResults
                    val (files, snippets, res) = fullTextPage(uri.removePrefix("fulltext:"), token.toIntOrNull() ?: shown.size)
                    if (!sameSearch()) return@launch
                    val all = shown + files.filter { f -> shown.none { it.path == f.path } }
                    _state.value = _state.value.copy(
                        searchLoadingMore = false, searchResults = all,
                        searchSnippets = _state.value.searchSnippets + snippets, searchFullTextTotal = res.total,
                        searchNextToken = res.nextToken(files.isNotEmpty() && all.size < res.total),
                    )
                    return@launch
                }
                val res = repo.list(uri, pageToken = token, orderBy = "updated_at", orderDirection = "desc")
                // A newer query replaced this one while the page was in flight.
                if (!sameSearch()) return@launch
                val found = _state.value.searchResults + matchSearch(res.files)
                _state.value = _state.value.copy(
                    searchLoadingMore = false,
                    searchResults = found,
                    selected = selectedIn(found),
                    searchNextToken = res.pagination.nextToken,
                )
                fillShortPage()
            } catch (e: Exception) {
                if (sameSearch()) {
                    _state.value = _state.value.copy(searchLoadingMore = false, snackbar = failure(e))
                }
            }
        }
    }

    fun clearSearch() {
        searchJob?.cancel()
        searchRound++
        _state.value = _state.value.copy(
            searchQuery = null,
            searchScope = null,
            searchType = null,
            searchFilters = io.github.svenbuild.fylvo.android.util.SearchFilters(),
            searchFullText = false,
            searchSnippets = emptyMap(),
            searchFullTextTotal = 0,
            searchResults = emptyList(),
            searchNextToken = null,
            searchLoading = false,
            searchLoadingMore = false,
            searchError = null,
            selected = emptySet(),
        )
    }

    // ---- file operations --------------------------------------------------

    fun mkdir(name: String) = mkdirIn(_state.value.currentUri, name)

    /** Creates [name] under [parent]; refreshes if that is the folder on screen. */
    fun mkdirIn(parent: String, name: String) {
        if (name.isBlank()) return
        viewModelScope.launch { createFolder(parent, name) }
    }

    /**
     * Fylvo: creates [name] under [parent] and tells whether it worked (the folder picker lists
     * again only then). Inside a connected storage a name with "/" is refused (it would address a
     * folder further down).
     */
    suspend fun createFolder(parent: String, name: String): Boolean {
        if (name.isBlank()) return false
        if (Connected.isConnected(parent) && '/' in name) {
            _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.error_bad_name))) }
            return false
        }
        // In the view model's scope: a confirmed folder is created also when the picker closes.
        return viewModelScope.async {
            try {
                repo.mkdir(CrUri.join(parent, name))
                listingCache.remove(parent)
                if (parent == _state.value.currentUri) refresh()
                true
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                _state.update { it.copy(snackbar = failure(e)) }
                // The folder may exist although the answer was lost: show the folder as it is now.
                if (Connected.isConnected(parent)) {
                    listingCache.remove(parent)
                    if (parent == _state.value.currentUri) refresh()
                }
                false
            }
        }.await()
    }

    fun rename(file: FileObject, newName: String) {
        if (newName.isBlank() || newName == file.name) return
        if (Connected.isConnected(file.path) && '/' in newName) {
            _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.error_bad_name))) }
            return
        }
        viewModelScope.launch {
            // Fylvo: inside a connected storage the row's id goes along (taken from the row acted on).
            runCatching { repo.rename(file.path, newName, Connected.idsOf(listOf(file))) }
                .also { if (Connected.isConnected(file.path)) listingCache.remove(CrUri.parent(file.path)) }
                .onSuccess {
                    // Fylvo: the old name leaves the selection.
                    _state.value = _state.value.copy(selected = _state.value.selected - file.path)
                    reload()
                }
                .onFailure {
                    _state.value = _state.value.copy(snackbar = failure(it, listOf(file.path)))
                    // Fylvo: a row that changed meanwhile is shown as it is now.
                    if (Connected.isConnected(file.path)) refresh() else if (isOutdated(it)) reload()
                }
        }
    }

    fun delete(file: FileObject) = deletePaths(listOf(file.path), Connected.idsOf(listOf(file)), listOf(file))

    /**
     * Moves to trash and offers Undo, which restores from the trash by origin path. Fylvo: inside a
     * connected storage into the provider's trash, without Undo; [ids] as for [moveTo].
     */
    fun deletePaths(paths: List<String>, ids: Map<String, String>? = null, rows: List<FileObject> = emptyList()) {
        if (paths.isEmpty()) return
        if (paths.any(Connected::isConnected)) {
            val storage = CrUri.rootLabel(paths[0])
            connectedWrite(paths, ids, null, done = { n ->
                if (n == 1) UiText.Res(R.string.connected_deleted_one, CrUri.fileName(paths[0]), storage)
                else UiText.Res(R.string.connected_deleted_many, n, storage)
            }) { chunk, chunkIds -> repo.delete(chunk, ids = chunkIds) }
            return
        }
        // Fylvo: known before the rows go, so Undo takes back exactly these files.
        val trashed = rows.filter { it.id.isNotEmpty() }.associate { it.id to it.path }.ifEmpty { rowIds(paths) }
        val sentIds = idsFor(paths, ids)
        // Own files are not asked about: the same files cannot be deleted twice while it runs.
        if (hasOwnTrash(paths[0])) _state.update { it.copy(selected = it.selected - paths.toSet()) }
        viewModelScope.launch {
            runCatching { repo.delete(paths, ids = sentIds) }
                .onSuccess {
                    dropRows(paths)
                    val n = paths.size
                    // Fylvo: inside a share the items go to the owner's trash, which a member
                    // cannot list, so there is no Undo there.
                    val inShare = CrUri.isShare(paths[0])
                    _state.value = _state.value.copy(
                        selected = _state.value.selected - paths.toSet(),
                        snackbar = UiMessage(
                            text = when {
                                n == 1 && inShare -> UiText.Res(R.string.moved_to_owner_trash_one, CrUri.fileName(paths[0]))
                                n == 1 -> UiText.Res(R.string.moved_to_trash_one, CrUri.fileName(paths[0]))
                                inShare -> UiText.Res(R.string.moved_to_owner_trash_many, n)
                                else -> UiText.Res(R.string.moved_to_trash_many, n)
                            },
                            actionLabel = if (inShare) null else UiText.Res(R.string.undo),
                            action = if (inShare) null else ({ undoDelete(paths, trashed?.keys) }),
                        ),
                    )
                    reload()
                }
                .onFailure {
                    reportFailure(it, paths)
                    if (!CrUri.isShare(paths[0])) offerUndoOfRest(it, paths, trashed)
                }
        }
    }

    /** Fylvo: a deletion refused in part says what is still there, and Undo takes back the rest. */
    private fun offerUndoOfRest(e: Throwable, paths: List<String>, trashed: Map<String, String>?) {
        if (e !is ApiException || e.code != ErrorText.CODE_BATCH_NOT_COMPLETED) return
        val failed = e.failedPaths.mapTo(HashSet(), CrUri::canonical)
        val (left, gone) = paths.partition { CrUri.canonical(it) in failed }
        // Without the files' ids Undo could take back an older file of the same name.
        val ids = trashed?.filterValues { it in gone }?.keys.orEmpty()
        if (left.size != failed.size || gone.isEmpty() || ids.size != gone.size) return
        val names = left.take(3).joinToString { CrUri.fileName(it) } + if (left.size > 3) ", …" else ""
        _state.update {
            it.copy(
                selected = it.selected - gone.toSet(),
                snackbar = UiMessage(
                    text = UiText.Res(R.string.moved_to_trash_some, gone.size, names, failure(e, left).text),
                    actionLabel = UiText.Res(R.string.undo),
                    action = { undoDelete(gone, ids) },
                ),
            )
        }
    }

    /** [ids]: of the deleted files; an older file of the same name in the trash stays there. */
    private fun undoDelete(originalPaths: List<String>, ids: Set<String>?) {
        viewModelScope.launch {
            runCatching {
                val wanted = originalPaths.toSet()
                // The just-deleted items sit at the top of the trash; page
                // through in case they are more than one page.
                val trashed = mutableMapOf<String, String>()
                var token: String? = null
                do {
                    val page = repo.list(
                        Category.TRASH.uri, pageToken = token,
                        orderBy = "updated_at", orderDirection = "desc", pageSize = 200,
                    )
                    trashed += page.files.filter { if (ids != null) it.id in ids else it.restoreUri in wanted }.associate { it.path to it.id }
                    token = page.pagination.nextToken
                } while (trashed.size < wanted.size && !token.isNullOrEmpty())
                if (trashed.isNotEmpty()) repo.restore(trashed.keys.toList(), trashed)
                trashed.size
            }
                .onSuccess { found ->
                    if (found == 0) {
                        _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.trash_items_not_found)))
                        return@onSuccess
                    }
                    listingCache.clear()
                    val count = originalPaths.size
                    val text = if (found < count) UiText.Res(R.string.restored_some, found, count) else UiText.Res(R.string.restored)
                    _state.value = _state.value.copy(snackbar = UiMessage(text))
                    reload()
                }
                .onFailure { _state.value = _state.value.copy(snackbar = failure(it)) }
        }
    }

    /**
     * Fylvo: switches offline on or off for [file]. A file becomes a single-file root at once (when
     * at least 1 GB stays free); a folder is counted first and asked about ([FilesUiState.offlinePrompt]).
     */
    fun toggleOffline(file: FileObject) {
        val s = _state.value
        val uri = offlineUriOf(file)
        s.offlineCoverage.rootAt(uri)?.let { root ->
            removeOffline(root.id, root.name)
            return
        }
        // Inside an offline folder the folder's copy is used; nothing to switch.
        if (s.offlineCoverage.coveringFolder(uri) != null || !canKeepOffline(file)) return
        if (!file.isFolder) {
            viewModelScope.launch {
                if (!hasRoomFor(file.size, offline.freeBytes())) {
                    _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.offline_no_room)))
                    return@launch
                }
                if (offline.addRoot(uri, file.name, folder = false)) {
                    _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.offline_switched_on, file.name)))
                }
            }
            return
        }
        _state.value = s.copy(offlinePrompt = OfflinePrompt(uri = uri, name = file.name))
        viewModelScope.launch {
            try {
                val tree = repo.listTree(uri)
                val bytes = tree.files.sumOf { it.size }
                val free = offline.freeBytes()
                val refusal = when {
                    !tree.complete -> OfflinePrompt.Refusal.TooManyFolders
                    !hasRoomFor(bytes, free) -> OfflinePrompt.Refusal.NoRoom
                    else -> null
                }
                if (_state.value.offlinePrompt?.uri == uri) {
                    _state.value = _state.value.copy(
                        offlinePrompt = OfflinePrompt(uri, file.name, loading = false, files = tree.files.size, bytes = bytes, freeBytes = free, refusal = refusal),
                    )
                }
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                if (handleSessionExpiry(e)) return@launch
                _state.value = _state.value.copy(offlinePrompt = null, snackbar = failure(e))
            }
        }
    }

    /** The person agreed to keep the counted folder offline. */
    fun confirmOffline() {
        val prompt = _state.value.offlinePrompt ?: return
        _state.value = _state.value.copy(offlinePrompt = null)
        if (prompt.loading || prompt.refusal != null) return
        viewModelScope.launch {
            if (offline.addRoot(prompt.uri, prompt.name, folder = true)) {
                _state.value = _state.value.copy(snackbar = UiMessage(UiText.Res(R.string.offline_switched_on, prompt.name)))
            }
        }
    }

    fun dismissOfflinePrompt() {
        _state.value = _state.value.copy(offlinePrompt = null)
    }

    /**
     * Switches an offline root off: its copies on this phone are deleted. Fylvo: when files edited
     * in it hold changes the server does not have, it asks first ([FilesUiState.rootPrompt]).
     */
    fun removeOffline(rootId: String, name: String) {
        viewModelScope.launch {
            val open = edits.rootBlockers(rootId)
            if (open.isNotEmpty()) {
                _state.update { it.copy(rootPrompt = RootEditPrompt(rootId, name, open)) }
                return@launch
            }
            switchOff(rootId, name)
        }
    }

    private suspend fun switchOff(rootId: String, name: String) {
        offline.removeRoot(rootId)
        _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.offline_switched_off, name))) }
    }

    /** Fylvo: the answer to [FilesUiState.rootPrompt]: upload first (true) or discard (false); the root goes after. */
    fun resolveRootPrompt(upload: Boolean) {
        val prompt = _state.value.rootPrompt ?: return
        if (prompt.busy) return
        _state.update { it.copy(rootPrompt = prompt.copy(busy = true)) }
        viewModelScope.launch {
            // Why it did not work, or null when the root can go.
            val problem = if (upload) {
                edits.upload(prompt.entries)?.let { reason ->
                    val ids = prompt.entries.mapTo(HashSet()) { it.id }
                    val code = _state.value.editEntries.filter { it.id in ids }.map(::refusalCode).firstOrNull { it > 0 } ?: 0
                    UiText.Res(R.string.edit_upload_failed, notUploadedText(reason, code))
                }
            } else {
                UiText.Res(R.string.edit_discard_failed, prompt.name).takeUnless { edits.discardAll(prompt.entries.mapTo(HashSet()) { it.id }) }
            }
            _state.update { it.copy(rootPrompt = null) }
            if (problem == null) switchOff(prompt.rootId, prompt.name)
            else _state.update { it.copy(snackbar = UiMessage(problem)) }
        }
    }

    fun dismissRootPrompt() {
        if (_state.value.rootPrompt?.busy == true) return
        _state.update { it.copy(rootPrompt = null) }
    }

    /**
     * Fylvo: "Bearbeiten": makes (or reopens) the working copy of [file], then [open] hands it to an
     * editor. Not offered for a copy that is not the current version yet.
     */
    fun startEditing(file: FileObject, open: suspend (File) -> Unit) {
        viewModelScope.launch {
            // Fylvo 1.6: a file not kept offline gets its working copy from the server first.
            val standalone = !_state.value.isOffline(file) && _state.value.editOf(file) == null
            if (standalone) _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.edit_fetching))) }
            when (val result = edits.startEditing(file, _state.value.offlineMode, standalone)) {
                is OfflineEdits.StartResult.Ready -> {
                    open(result.file)
                    edits.opened(result.entryId)
                }
                OfflineEdits.StartResult.NotReady ->
                    _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.edit_not_ready))) }
            }
        }
    }

    /** Fylvo: "Bearbeitung abschliessen" for [entry]; asks what to do when the changes could not go up. */
    fun finishEditing(entry: EditEntry) {
        _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.edit_uploading_now))) }
        viewModelScope.launch {
            when (val result = edits.finish(entry.id)) {
                OfflineEdits.FinishResult.Done -> {
                    _state.update { it.copy(snackbar = UiMessage(UiText.Res(R.string.edit_finished, entry.name))) }
                    // Fylvo 1.6: the list shows the new version.
                    if (!_state.value.offlineMode) refresh()
                }
                is OfflineEdits.FinishResult.Failed -> _state.update { s ->
                    val now = s.editEntries.firstOrNull { it.id == entry.id }
                    s.copy(
                        editPrompt = EditPrompt(
                            entry.id, entry.name, result.reason,
                            unsent = now != null && (now.pending != null || now.refusedSnapshots.isNotEmpty()),
                            code = now?.let(::refusalCode) ?: 0,
                        ),
                    )
                }
            }
        }
    }

    /** Fylvo: "Änderungen verwerfen" (asked before): the working copy goes. */
    fun discardEditing(entryId: String, name: String) {
        _state.update { it.copy(editPrompt = null) }
        viewModelScope.launch {
            val text = if (edits.discard(entryId)) R.string.edit_discarded else R.string.edit_discard_failed
            _state.update { it.copy(snackbar = UiMessage(UiText.Res(text, name))) }
        }
    }

    /** Fylvo: "Später erneut versuchen": the working copy stays, a check comes soon. */
    fun retryEditLater() {
        _state.update { it.copy(editPrompt = null) }
        viewModelScope.launch { edits.checkSoon() }
    }

    fun dismissEditPrompt() {
        _state.update { it.copy(editPrompt = null) }
    }

    fun dismissEditNotice(entry: EditEntry) {
        viewModelScope.launch { edits.dismissNotice(entry.id) }
    }

    /** Fylvo: the working copy of [entry] for the Offline screen, to open it. */
    suspend fun editedFile(entry: EditEntry): File? = edits.workingCopy(entry.fileId)

    fun syncOfflineNow() {
        viewModelScope.launch { offline.syncNow() }
    }

    /** The copy on this phone of a single offline file, for the Offline screen. */
    suspend fun offlineFile(uri: String): File? = offline.localCopy(uri)

    /** Trash: put items back where they were. */
    fun restore(paths: List<String>, ids: Map<String, String>? = null) {
        if (paths.isEmpty()) return
        val sentIds = idsFor(paths, ids)
        viewModelScope.launch {
            runCatching { repo.restore(paths, sentIds) }
                .onSuccess {
                    listingCache.clear()
                    _state.value = _state.value.copy(
                        selected = _state.value.selected - paths.toSet(),
                        snackbar = UiMessage(UiText.Plural(R.plurals.restored_items, paths.size, paths.size)),
                    )
                    refresh()
                }
                .onFailure { reportFailure(it, paths) }
        }
    }

    /** Trash: remove for good. */
    fun deleteForever(paths: List<String>, ids: Map<String, String>? = null) {
        if (paths.isEmpty()) return
        val sentIds = idsFor(paths, ids)
        viewModelScope.launch {
            runCatching { repo.delete(paths, permanently = true, ids = sentIds) }
                .onSuccess {
                    _state.value = _state.value.copy(
                        selected = _state.value.selected - paths.toSet(),
                        snackbar = UiMessage(UiText.Plural(R.plurals.deleted_items_permanently, paths.size, paths.size)),
                    )
                    refresh()
                }
                .onFailure { reportFailure(it, paths) }
        }
    }

    /**
     * Resolve thumbnail URLs for the first screenfuls in parallel right after
     * a listing lands, so rows do not each pay a round trip as they scroll in.
     */
    private fun prefetchThumbs(files: List<FileObject>) {
        // Fylvo 1.6: never ahead in a connected storage (each preview costs the provider a request).
        val wanted = files.filter { !repo.hasNoThumb(it) && !Connected.isConnected(it.path) }.take(PREFETCH_THUMBS)
        if (wanted.isEmpty()) return
        viewModelScope.launch {
            val gate = kotlinx.coroutines.sync.Semaphore(PREFETCH_PARALLELISM)
            wanted.forEach { f ->
                launch { gate.withPermit { thumbUrl(f) } }
            }
        }
    }

    /** Fylvo: one request per file at a time and the cache live in the repository (shared with the file picker). */
    suspend fun thumbUrl(file: FileObject): String? = repo.cachedThumbUrl(file)

    /** Fylvo: true once the server said this version of the file has no preview. */
    fun hasNoThumb(file: FileObject): Boolean = repo.hasNoThumb(file)

    fun consumeSnackbar() {
        _state.value = _state.value.copy(snackbar = null)
    }

    /**
     * Fylvo: a connected storage that is gone or must be connected again: its cached listings and
     * the rows on screen go, the error screen shows (with the way to the web app for 40921), and
     * the Home section learns the new state.
     */
    private fun showStorageTrouble(uri: String, e: Exception) {
        val root = CrUri.root(uri)
        listingCache.keys.removeAll { CrUri.root(it) == root }
        connected.load()
        _state.update {
            it.copy(
                loading = false, revalidating = false, loadingMore = false, files = emptyList(), nextToken = null,
                parent = null, connected = null, selected = emptySet(), error = userError(e), errorCode = Connected.codeOf(e),
            )
        }
    }

    /**
     * Fylvo: a human sentence for a failed request on [paths]. When one of them is a file whose
     * upload has not finished, a lock answer also says that such uploads go away by themselves.
     */
    private fun failure(e: Throwable, paths: List<String> = emptyList(), @StringRes fallback: Int? = null): UiMessage {
        val involvesUpload = paths.isNotEmpty() && paths.any { it in uploadingPaths() }
        return UiMessage(userError(e, involvesUpload, fallback))
    }

    /** Paths of the files on screen whose upload has not finished (FileObject.isUploading). */
    private fun uploadingPaths(): Set<String> {
        val s = _state.value
        return (s.files + s.searchResults + s.recent).filter { it.isUploading }.mapTo(HashSet()) { it.path }
    }

    /**
     * Folders always stay on top like the Files app. The server's name order is
     * case-sensitive (uppercase first), which reads as random to people, so the
     * name sort is redone here case-insensitively; size and date come as-is.
     */
    private fun sortFiles(files: List<FileObject>, serverView: kotlinx.serialization.json.JsonObject? = _state.value.serverView): List<FileObject> {
        // Fylvo: a connected listing keeps the server order (folders first, pages fit together).
        if (Connected.isConnected(_state.value.currentUri)) return files
        val sort = _state.value.copy(serverView = serverView).activeSort
        val byType = compareByDescending<FileObject> { it.isFolder }
        if (sort.by != SortBy.NAME) return files.sortedWith(byType)
        val byName = compareBy<FileObject, String>(String.CASE_INSENSITIVE_ORDER) { it.name }
        return files.sortedWith(byType.then(if (sort.ascending) byName else byName.reversed()))
    }
}
