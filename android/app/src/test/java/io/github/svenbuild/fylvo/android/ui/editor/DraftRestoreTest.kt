package io.github.svenbuild.fylvo.android.ui.editor

import android.app.Application
import android.os.Looper
import androidx.compose.foundation.text.input.setTextAndPlaceCursorAtEnd
import androidx.compose.runtime.snapshots.Snapshot
import io.github.svenbuild.fylvo.android.FakeKeystore
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.Draft
import io.github.svenbuild.fylvo.android.data.DraftStore
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.data.TextRepository
import io.github.svenbuild.fylvo.android.waitUntil
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import java.time.Duration

/** Fylvo: unsaved text survives the app being closed, and nothing newer is overwritten by it. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class DraftRestoreTest {
    @get:Rule val tmp = TemporaryFolder()
    private val drafts by lazy { DraftStore(tmp.root.resolve("drafts")) }
    private var gone = false
    /** The server refuses the sign-in ([expired]), or only the request for the text ([refused]). */
    private var expired = false
    private var refused = false
    /** The drafts at the moment the session was ended. */
    private var keptAtEnd: List<Draft>? = null
    private val server: FakeServer = FakeServer { request, _ -> answer(request) }

    private fun answer(request: String): String = when {
        expired && request.startsWith("POST /api/v4/file/url") -> """{"code":40081,"msg":"batch","aggregated_error":{"cloudreve://my/a.txt":{"code":401,"msg":"login required"}}}"""
        expired || refused && "/file/content" in request -> """{"code":401,"msg":"login required"}"""
        gone -> """{"code":40016,"msg":"gone"}"""
        request.startsWith("POST /api/v4/file/url") -> """{"code":0,"data":{"urls":[{"url":"${server.url}/text"}],"expires":""}}"""
        request.startsWith("GET /text") -> "on the server"
        request.startsWith("PUT /api/v4/file/content") -> """{"code":0,"data":{"type":0,"id":"f1","name":"a.txt","path":"cloudreve://my/a.txt","primary_entity":"v3"}}"""
        request.startsWith("GET /api/v4/file/info") -> """{"code":0,"data":{"type":1,"id":"r","name":"","path":"cloudreve://my"}}"""
        else -> """{"code":404,"msg":"none"}"""
    }

    private val session by lazy { SessionManager(RuntimeEnvironment.getApplication()) }

    private fun editor(account: String = "acc"): TextEditorViewModel {
        runBlocking { session.saveServerUrl(server.url) }
        val api = ApiClient(session)
        return TextEditorViewModel(TextRepository(api, FileRepository(api), tmp.root, session), session, drafts, { account }, {
            keptAtEnd = drafts.list("acc")
            session.endGeneration()
        }) { false }
    }

    private val file = FileObject(type = 0, id = "f1", name = "a.txt", path = "cloudreve://my/a.txt", size = 13, primaryEntity = "v2", owned = true)
    private fun list() = runBlocking { drafts.list("acc") }

    private fun TextEditorViewModel.opened(target: EditorTarget) = apply {
        open(target)
        waitUntil("opened") { !state.value.loading }
    }

    private fun TextEditorViewModel.type(content: String) {
        text.setTextAndPlaceCursorAtEnd(content)
        Snapshot.sendApplyNotifications()
    }

    @Before fun start() = FakeKeystore.install()
    @After fun stop() = server.close()

    @Test fun typedTextIsKeptByItselfAndComesBack() {
        editor().opened(EditorTarget.Existing(file)).apply {
            assertEquals("on the server", text.text.toString())
            type("my change")
            waitUntil("kept") { list().isNotEmpty() }
        }
        // Another start of the app.
        val again = editor().opened(EditorTarget.Existing(file))
        assertEquals("my change", again.text.text.toString())
        assertTrue(again.dirty)
        assertEquals("v2", list().single().entity)
    }

    @Test fun typingWithoutAPauseIsKeptToo() {
        val e = editor().opened(EditorTarget.Existing(file))
        repeat(8) {
            e.type("typed $it")
            shadowOf(Looper.getMainLooper()).idleFor(Duration.ofMillis(300))
        }
        assertTrue(list().single().text.startsWith("typed "))
        waitUntil("the last key") { list().single().text == "typed 7" }
    }

    @Test fun whatWasTypedLastIsKeptWhenTheSessionExpires() {
        val e = editor().opened(EditorTarget.Existing(file))
        e.type("just now")
        assertEquals(0, list().size)
        drafts.keepOpen!!()
        session.endGeneration()
        assertEquals("just now", list().single().text)
        // Nothing of the ended session is written any more.
        e.type("too late")
        drafts.keepOpen!!()
        assertEquals("just now", list().single().text)
    }

    @Test fun savingAfterTheSignInExpiredKeepsTheTextAndGoesToTheSignIn() {
        val e = editor().opened(EditorTarget.Existing(file))
        expired = true
        e.type("my change")
        e.save()
        waitUntil("ended") { keptAtEnd != null }
        assertEquals("my change", keptAtEnd!!.single().text)
        assertEquals(null, e.state.value.message)
        assertTrue(e.state.value.expired)
        // Whatever closes it on the way there: the text stays.
        e.close()
        assertEquals("my change", list().single().text)
        // It comes back for this account, and for no other.
        expired = false
        runBlocking { session.saveSession("a", "r", 0, "a@example.com", "A", "u1") }
        assertEquals("my change", editor().opened(EditorTarget.Existing(file)).text.text.toString())
        assertEquals("on the server", editor("other").opened(EditorTarget.Existing(file)).text.text.toString())
    }

    @Test fun aNewFileIsKeptToo() {
        val target = EditorTarget.New("cloudreve://my", "n.txt")
        val e = editor().opened(target)
        expired = true
        e.type("note")
        e.save()
        waitUntil("ended") { keptAtEnd != null }
        assertEquals("note", keptAtEnd!!.single().text)
    }

    @Test fun openingWithAnExpiredSignInKeepsTheDraft() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = "only here"))
        expired = true
        val e = editor()
        e.open(EditorTarget.Existing(file))
        waitUntil("ended") { keptAtEnd != null }
        e.close()
        assertEquals("only here", list().single().text)
    }

    @Test fun textThatCannotBeKeptStaysInTheEditor() {
        val e = editor().opened(EditorTarget.Existing(file.copy(path = "cloudreve://abc:pw@share/a.txt")))
        expired = true
        e.type("my change")
        e.save()
        waitUntil("answered") { e.state.value.message != null && !e.state.value.saving }
        assertEquals(null, keptAtEnd)
        assertEquals("my change", e.text.text.toString())
        assertFalse(e.state.value.expired)
    }

    @Test fun aRefusalOfSomethingElseIsNoExpiredSignIn() {
        val e = editor().opened(EditorTarget.Existing(file))
        refused = true
        e.type("my change")
        e.save()
        waitUntil("answered") { e.state.value.message != null && !e.state.value.saving }
        assertEquals(null, keptAtEnd)
        assertFalse(e.state.value.expired)
    }

    @Test fun closingBeforeADraftIsShownKeepsIt() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = "only here"))
        val e = editor()
        e.open(EditorTarget.Existing(file))
        waitUntil("loading") { e.state.value.loading }
        e.close()
        assertEquals("only here", list().single().text)
    }

    @Test fun itStaysBasedOnItsOwnVersion() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = "older change"))
        val e = editor().opened(EditorTarget.Existing(file))
        e.save()
        waitUntil("saved") { !e.state.value.saving && e.state.value.wroteSomething }
        // The server decides by the version of the draft, so a newer one is never replaced unasked.
        assertTrue(server.requests.any { it.first.startsWith("PUT") && "previous=v1" in it.first })
        assertFalse(e.dirty)
        waitUntil("draft gone") { list().isEmpty() }
    }

    @Test fun aFileThatIsGoneStillGivesItsText() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = "only here"))
        gone = true
        val e = editor().opened(EditorTarget.Existing(file))
        assertEquals("only here", e.text.text.toString())
        assertEquals(null, e.state.value.loadError)
    }

    @Test fun anEmptiedFileThatCannotBeReadStaysADraft() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = ""))
        gone = true
        val e = editor().opened(EditorTarget.Existing(file))
        assertTrue(e.dirty)
        e.keepDraft()
        assertEquals("", list().single().text)
        // Once it is saved, there is nothing left to keep.
        gone = false
        e.save()
        waitUntil("saved") { !e.state.value.saving && e.state.value.wroteSomething }
        assertFalse(e.dirty)
        waitUntil("draft gone") { list().isEmpty() }
    }

    @Test fun closingDropsTheDraft() {
        val e = editor().opened(EditorTarget.Existing(file))
        e.type("discarded")
        e.keepDraft()
        assertEquals(1, list().size)
        e.close()
        waitUntil("gone") { list().isEmpty() }
    }

    @Test fun aDraftThatIsAlreadyOnTheServerIsDropped() {
        drafts.put("acc", Draft("a.txt", file.path, "f1", "v1", text = "on the server"))
        val e = editor().opened(EditorTarget.Existing(file))
        assertFalse(e.dirty)
        waitUntil("gone") { list().isEmpty() }
    }

    @Test fun aNewFileComesBackAndAnEmptyOneLeavesNothing() {
        val target = EditorTarget.New("cloudreve://my", "n.txt")
        editor().opened(target).apply { keepDraft() }
        assertEquals(0, list().size)
        editor().opened(target).apply { type("note"); keepDraft() }
        assertEquals("note", list().single().text)
        assertEquals("note", editor().opened(target).text.text.toString())
        // Another account gets nothing of it.
        assertEquals("", editor("other").opened(target).text.text.toString())
    }

    @Test fun anAddressWithASharePasswordIsNeverStored() {
        editor().opened(EditorTarget.New("cloudreve://abc:pw@share", "n.txt")).apply { type("note"); keepDraft() }
        editor().opened(EditorTarget.Existing(file.copy(path = "cloudreve://abc:pw@share/a.txt"))).apply { type("change"); keepDraft() }
        assertEquals(0, list().size)
    }
}
