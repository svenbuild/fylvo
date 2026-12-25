package io.github.svenbuild.fylvo.android.ui.editor

import androidx.compose.foundation.text.input.TextFieldState
import androidx.compose.foundation.text.input.setTextAndPlaceCursorAtEnd
import androidx.compose.runtime.snapshotFlow
import androidx.lifecycle.ViewModel
import androidx.lifecycle.viewModelScope
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.SessionTag
import io.github.svenbuild.fylvo.android.data.ApiException
import io.github.svenbuild.fylvo.android.data.Draft
import io.github.svenbuild.fylvo.android.data.DraftStore
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.data.TextRepository
import io.github.svenbuild.fylvo.android.util.Connected
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.util.UiText
import io.github.svenbuild.fylvo.android.util.userError
import kotlinx.coroutines.Job
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.flow.update
import kotlinx.coroutines.launch

/** Fylvo 1.6: what the editor opens: an existing file, or a new one that exists only after saving. */
sealed interface EditorTarget {
    val name: String
    data class Existing(val file: FileObject) : EditorTarget { override val name get() = file.name }
    data class New(val parentUri: String, override val name: String) : EditorTarget
}

/**
 * Fylvo 1.6: the text editor's state (design/android-parity-plan.md, 4). The text lives here, so it
 * survives turning the phone, and never in saved screen state (it can be large). What is not saved
 * yet is also kept as a draft on the phone, for when the app is closed or crashes.
 *
 * Every opening is one [Edit]: loads and saves carry it, and an answer for an edit that is no
 * longer the open one (closed, another file opened) changes nothing. All requests belong to the
 * session the edit began in.
 */
class TextEditorViewModel(
    private val texts: TextRepository,
    private val session: SessionManager,
    private val drafts: DraftStore,
    /** The account drafts belong to (a hash). */
    private val accountHash: suspend () -> String,
    /** Ends the session the server no longer accepts; the app returns to the sign-in. */
    private val onSessionExpired: suspend () -> Unit,
    /** A working copy of the offline editing is open for this file (then the app does not save). */
    private val hasWorkingCopy: (FileObject) -> Boolean,
) : ViewModel() {

    /** A question after a failed save. */
    enum class Conflict { CHANGED, GONE, NAME_TAKEN }

    data class State(
        val target: EditorTarget? = null,
        val loading: Boolean = true,
        /** Loading failed for good (no text, too large, gone): the editor shows only this. */
        val loadError: UiText? = null,
        val saving: Boolean = false,
        /** Text of the last successful load or save; changes are compared against it. */
        val saved: String = "",
        /** What is on the server could not be read: [saved] says nothing about it. */
        val unread: Boolean = false,
        /** Nothing is on the server yet (a new file before its first save). */
        val unsavedNew: Boolean = false,
        val conflict: Conflict? = null,
        val message: UiText? = null,
        /** The sign-in expired, the app is on its way to it: the text is kept and does not change any more. */
        val expired: Boolean = false,
        /** True once something was saved (the list behind is refreshed on close). */
        val wroteSomething: Boolean = false,
    )

    /** One opened file: what was loaded or saved last, and the session it belongs to. */
    private class Edit(val tag: SessionTag) {
        var uri = ""
        var fileId = ""
        var entity = ""
        var bom = false
        var file: FileObject? = null
        /** The account and the draft kept for this edit ("": none). */
        var account = ""
        var draftKey = ""
    }

    val text = TextFieldState()
    private val _state = MutableStateFlow(State(loading = false))
    val state: StateFlow<State> = _state.asStateFlow()

    private var edit: Edit? = null
    /** What the screen asked to open (the editor may move on to a copy it saved). */
    private var opened: EditorTarget? = null
    private var job: Job? = null
    private var draftJob: Job? = null
    private val keepOpen = ::keepDraft

    init {
        drafts.keepOpen = keepOpen
    }

    override fun onCleared() {
        if (drafts.keepOpen === keepOpen) drafts.keepOpen = null
    }

    val dirty: Boolean get() = text.text.toString() != _state.value.saved || _state.value.unsavedNew || _state.value.unread

    fun open(target: EditorTarget) {
        if (opened == target) return
        job?.cancel()
        draftJob?.cancel()
        opened = target
        val e = Edit(session.sessionTag())
        edit = e
        text.setTextAndPlaceCursorAtEnd("")
        _state.value = State(target = target, loading = true, unsavedNew = target is EditorTarget.New)
        job = viewModelScope.launch {
            e.account = runCatching { accountHash() }.getOrDefault("")
            when (target) {
                is EditorTarget.New -> {
                    val draft = drafts.list(e.account).firstOrNull { it.key == newDraft(target, "").key }
                    if (edit !== e) return@launch
                    if (draft != null) restore(e, draft)
                    _state.update { it.copy(loading = false) }
                }
                is EditorTarget.Existing -> load(e, target.file)
            }
            if (_state.value.loadError == null) keepDrafts()
        }
    }

    private suspend fun load(e: Edit, file: FileObject) {
        val draft = drafts.ofFile(e.account, file.id)
        e.file = file
        e.uri = file.path
        // Also one that turns out to be saved already: it goes when the editor has settled.
        e.draftKey = draft?.key.orEmpty()
        try {
            val loaded = texts.load(file, e.tag)
            if (edit !== e) return
            e.fileId = loaded.fileId
            e.entity = loaded.entity
            e.bom = loaded.bom
            text.setTextAndPlaceCursorAtEnd(loaded.text)
            if (draft != null && draft.text != loaded.text) restore(e, draft)
            _state.update { it.copy(loading = false, saved = loaded.text) }
        } catch (ex: kotlinx.coroutines.CancellationException) {
            throw ex
        } catch (ex: Exception) {
            if (edit !== e || signInAgain(e, ex)) return
            // The file cannot be read, its unsaved text can.
            if (draft != null) {
                e.fileId = draft.fileId
                e.bom = draft.bom
                restore(e, draft)
                _state.update { it.copy(loading = false, unread = true) }
                return
            }
            val error = when (ex) {
                is TextRepository.NotText -> UiText.Res(R.string.editor_not_text)
                is TextRepository.TooLarge -> UiText.Res(R.string.editor_too_large)
                else -> userError(ex)
            }
            _state.update { it.copy(loading = false, loadError = error) }
        }
    }

    // ---- drafts ---------------------------------------------------------------

    private fun newDraft(target: EditorTarget.New, content: String) = Draft(target.name, target.parentUri, text = content)

    /**
     * The text of [draft] instead of the loaded one. It stays based on its own version, so saving it
     * over a newer one asks first.
     */
    private fun restore(e: Edit, draft: Draft) {
        e.draftKey = draft.key
        e.entity = draft.entity
        text.setTextAndPlaceCursorAtEnd(draft.text)
        _state.update { it.copy(message = UiText.Res(R.string.editor_draft_restored)) }
    }

    /** Keeps the draft up to date while the editor is open, also while somebody types without a pause. */
    private fun keepDrafts() {
        draftJob?.cancel()
        draftJob = viewModelScope.launch {
            snapshotFlow { text.text.toString() }.collect {
                kotlinx.coroutines.delay(DRAFT_DELAY_MS)
                keepDraft()
            }
        }
    }

    /** Writes the draft of unsaved text now, or removes it when everything is saved. */
    fun keepDraft() {
        val e = edit ?: return
        val s = _state.value
        val target = s.target ?: return
        if (s.loading || s.loadError != null || !session.isCurrent(e.tag)) return
        val content = text.text.toString()
        val draft = when {
            content == s.saved && !s.unread -> null
            // An address with a share password is never stored.
            target is EditorTarget.New && e.file == null -> newDraft(target, content).takeUnless { CrUri.hasSecret(it.uri) }
            e.fileId.isEmpty() || CrUri.hasSecret(e.uri) -> null
            else -> Draft(target.name, e.uri, e.fileId, e.entity, e.bom, content)
        }
        if (e.draftKey != draft?.key.orEmpty()) dropDraft(e)
        if (draft != null) {
            drafts.put(e.account, draft)
            e.draftKey = draft.key
        }
    }

    private fun dropDraft(e: Edit) {
        if (e.draftKey.isNotEmpty()) drafts.remove(e.account, e.draftKey)
        e.draftKey = ""
    }

    /** What was kept when the app was closed or crashed, the newest first; empty while the editor is open. */
    suspend fun leftDrafts(): List<Draft> = if (_state.value.target != null) emptyList() else drafts.list(accountHash())

    fun discardDraft(draft: Draft) {
        viewModelScope.launch { drafts.remove(accountHash(), draft.key) }
    }

    fun save() = run { e, current, content ->
        val made = e.file
        when {
            current is EditorTarget.New && made == null -> texts.createNew(current.parentUri, current.name, content, tag = e.tag)
            made == null -> null
            hasWorkingCopy(made) -> {
                _state.update { it.copy(message = UiText.Res(R.string.editor_working_copy)) }
                null
            }
            else -> texts.save(e.uri, e.fileId, content, e.bom, e.entity, e.tag)
        }
    }

    /** After [Conflict.CHANGED]: replace the newer version (only while it is still the same file). */
    fun overwrite() = run { e, _, content -> texts.overwrite(e.uri, e.fileId, content, e.bom, e.tag) }

    /** After a conflict: the text as a new file next to the old one; the editor then edits the copy. */
    fun saveAsCopy() = run { e, current, content ->
        val parent = (current as? EditorTarget.New)?.parentUri ?: CrUri.parent(e.uri)
        texts.saveCopy(parent, current.name, content, e.bom, tag = e.tag)
    }

    /** A new file whose name was taken: try again with [name]. */
    fun rename(name: String) {
        val current = _state.value.target as? EditorTarget.New ?: return
        _state.update { it.copy(target = current.copy(name = name), conflict = null) }
        save()
    }

    /** The editor closes: nothing of the text stays, and no answer of this edit arrives any more. */
    fun close() {
        job?.cancel()
        job = null
        draftJob?.cancel()
        draftJob = null
        // One that was not shown yet, or waits for the sign-in, was not discarded.
        edit?.takeUnless { _state.value.loading || _state.value.expired }?.let(::dropDraft)
        edit = null
        opened = null
        text.setTextAndPlaceCursorAtEnd("")
        _state.value = State(target = null, loading = false)
    }

    /**
     * After an expired sign-in back to it, once the unsaved text is written as a draft. False: the
     * sign-in did not expire, or the text cannot be kept (then the editor stays with it).
     */
    private suspend fun signInAgain(e: Edit, ex: Exception): Boolean {
        // The request for the text's address answers it as the reason of one file.
        val refused = ex is ApiException && ApiException.CODE_LOGIN_REQUIRED in ex.innerCodes + ex.code
        if (!refused || !texts.signInExpired(e.tag)) return false
        _state.update { it.copy(expired = true) }
        keepDraft()
        val content = text.text.toString()
        if (content != _state.value.saved && drafts.list(e.account).none { it.key == e.draftKey && it.text == content }) {
            _state.update { it.copy(expired = false) }
            return false
        }
        onSessionExpired()
        return true
    }

    fun dismissConflict() = _state.update { it.copy(conflict = null) }
    fun messageShown() = _state.update { it.copy(message = null) }

    /**
     * Runs one save step of the open edit. [block] answers the saved file (null: nothing was
     * saved). An answer that arrives after the editor closed or moved on is dropped.
     */
    private fun run(block: suspend (Edit, EditorTarget, String) -> FileObject?) {
        val e = edit ?: return
        val current = _state.value.target ?: return
        if (_state.value.saving || _state.value.loading) return
        val content = text.text.toString()
        // Connected storages take no empty file.
        if (content.isEmpty() && Connected.isConnected(e.uri)) {
            _state.update { it.copy(message = UiText.Res(R.string.editor_empty_connected)) }
            return
        }
        _state.update { it.copy(saving = true, conflict = null) }
        job = viewModelScope.launch {
            try {
                if (!session.isCurrent(e.tag)) return@launch
                val saved = block(e, current, content) ?: return@launch
                if (edit !== e) return@launch
                e.file = saved
                e.uri = saved.path
                e.fileId = saved.id
                e.entity = saved.primaryEntity
                _state.update {
                    it.copy(
                        saved = content, conflict = null, wroteSomething = true, unsavedNew = false, unread = false,
                        // From now on the editor edits the saved file (also a copy it just made).
                        target = EditorTarget.Existing(saved),
                        message = UiText.Res(R.string.editor_saved),
                    )
                }
                keepDraft()
            } catch (ex: kotlinx.coroutines.CancellationException) {
                throw ex
            } catch (ex: ApiException) {
                if (edit !== e || signInAgain(e, ex)) return@launch
                val conflict = when {
                    ex.code == ApiException.CODE_STALE_VERSION -> Conflict.CHANGED
                    ex.code == TextRepository.CODE_GONE -> Conflict.GONE
                    current is EditorTarget.New && e.file == null &&
                        (ex.code == ApiException.CODE_OBJECT_EXISTS || ex.code == ApiException.CODE_NAME_CASE_TAKEN) -> Conflict.NAME_TAKEN
                    else -> null
                }
                if (conflict != null) _state.update { it.copy(conflict = conflict) }
                else _state.update { it.copy(message = if (ex.code == Connected.CODE_OUTCOME_UNKNOWN) UiText.Res(R.string.editor_outcome_unknown) else userError(ex)) }
            } catch (ex: Exception) {
                if (edit === e) _state.update { it.copy(message = userError(ex)) }
            } finally {
                if (edit === e) _state.update { it.copy(saving = it.expired) }
            }
        }
    }

    private companion object {
        const val DRAFT_DELAY_MS = 800L
    }
}
