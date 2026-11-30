package io.github.svenbuild.fylvo.android

import android.net.Uri
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.data.prefs.Incoming
import io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue
import io.github.svenbuild.fylvo.android.data.prefs.ShareTargetStore
import io.github.svenbuild.fylvo.android.work.UploadWorker
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Fylvo: after an expired sign-in the work goes on for the same account on the same server, and for no other. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = FylvoApp::class)
class ExpiredSignInTest {
    private val app get() = RuntimeEnvironment.getApplication() as FylvoApp
    private val queue get() = UploadWorker.queue(app)

    private fun signIn(server: String = "https://one.example", id: String = "u1", email: String = "a@example.com") = runBlocking {
        app.sessionManager.saveServerUrl(server)
        app.sessionManager.saveSession("access", "refresh", 0, email, "A", id)
    }

    /** What an account leaves: a waiting upload, the folder backup, a photo, the last folders, news. */
    private fun leaveWork() = runBlocking {
        app.settleKept()
        java.io.File(app.filesDir, "camera").apply { mkdirs() }.resolve("p.jpg").writeText("photo")
        queue.create(listOf("content://docs/1"), listOf("a.txt"), "cloudreve://my/A", false, account = UploadWorker.currentAccount(app))
        app.syncFolderSettings.setTreeUri("content://tree")
        app.syncFolderSettings.setEnabled(true)
        app.syncFolderSettings.records().put(io.github.svenbuild.fylvo.android.data.BackupRecord("content://x", signature = "s"))
        app.inbox.setEnabled(false)
        ShareTargetStore(app).addRecent("cloudreve://my/A", "id1")
        assertFalse(kept().isEmpty())
    }

    private fun kept(): List<String> = runBlocking {
        listOfNotNull(
            "upload".takeIf { queue.ids().isNotEmpty() },
            "backup".takeIf { app.syncFolderSettings.snapshotNow().enabled },
            "records".takeIf { app.syncFolderSettings.records()["content://x"].signature == "s" },
            "folders".takeIf { ShareTargetStore(app).recent().isNotEmpty() },
            "photo".takeIf { java.io.File(app.filesDir, "camera").listFiles().orEmpty().isNotEmpty() },
            "inbox".takeIf { !app.inbox.enabled.first() },
        )
    }

    private val everything = listOf("upload", "backup", "records", "folders", "photo", "inbox")

    private fun expire() = runBlocking { app.endSession(expired = true) }

    @Before fun start() {
        FakeKeystore.install()
        // Without a network no job runs by itself.
        org.robolectric.Shadows.shadowOf(app.getSystemService(android.net.ConnectivityManager::class.java)).setActiveNetworkInfo(null)
        runCatching { WorkManager.initialize(app, Configuration.Builder().build()) }
        IncomingQueue.waiting = null
        IncomingQueue.pending.value = null
        signIn()
    }

    @Test fun theSameAccountGoesOn() = runBlocking {
        leaveWork()
        expire()
        assertFalse(app.sessionManager.isLoggedIn.first())
        assertEquals(everything, kept())
        // Address and email are there for the sign-in form.
        assertEquals("https://one.example", app.sessionManager.serverUrlNow())
        assertEquals("a@example.com", app.sessionManager.userEmail.first())
        IncomingQueue.waiting = listOf(Uri.parse("content://shared/1"))
        signIn()
        app.settleKept()
        assertEquals(everything, kept())
        assertTrue(IncomingQueue.pending.value is Incoming.Share)
        assertNull(IncomingQueue.waiting)
        val jobs = WorkManager.getInstance(app).getWorkInfosByTag(UploadWorker.TAG).get()
        assertEquals(1, jobs.count { !it.state.isFinished })
        // Settling again starts nothing twice.
        app.settleKept()
        assertEquals(1, WorkManager.getInstance(app).getWorkInfosByTag(UploadWorker.TAG).get().count { !it.state.isFinished })
    }

    private fun removedFor(signInOther: () -> Unit) = runBlocking {
        leaveWork()
        expire()
        IncomingQueue.waiting = listOf(Uri.parse("content://shared/1"))
        signInOther()
        app.settleKept()
        assertEquals(emptyList<String>(), kept())
        assertNull(IncomingQueue.waiting)
        assertNull(IncomingQueue.pending.value)
        assertEquals(0, WorkManager.getInstance(app).getWorkInfosByTag(UploadWorker.TAG).get().count { !it.state.isFinished })
    }

    @Test fun anotherAccountGetsNothing() = removedFor { signIn(id = "u2", email = "b@example.com") }

    @Test fun theSameEmailOfAnotherAccountGetsNothing() = removedFor { signIn(id = "u2") }

    @Test fun anotherServerGetsNothing() = removedFor { signIn(server = "https://two.example") }

    @Test fun anAccountWithoutAnIdGetsNothing() = removedFor { signIn(id = "") }

    @Test fun signingOutRemovesEverything() = runBlocking {
        leaveWork()
        app.endSession()
        assertEquals(emptyList<String>(), kept())
        assertEquals("", app.sessionManager.ownerNow())
        signIn()
        app.settleKept()
        assertEquals(emptyList<String>(), kept())
    }

    @Test fun aSessionThatIsUnreadableAfterARestoreIsNotTakenForAnother() = runBlocking {
        leaveWork()
        // Never ended properly: the tokens are gone, then somebody else signs in.
        signIn(id = "u2", email = "b@example.com")
        app.settleKept()
        assertEquals(emptyList<String>(), kept())
    }

    @Test fun aWorkerNeverUploadsForAnotherAccount() = runBlocking {
        leaveWork()
        expire()
        // Signed in as another account, and the app was not opened since.
        signIn(id = "u2", email = "b@example.com")
        val id = queue.ids().single()
        assertFalse(queue.load(id)!!.account == UploadWorker.currentAccount(app))
        app.settleKept()
        assertNull(queue.load(id))
    }

    @Test fun aSharedFileOpenWhenTheSignInExpiresWaits() = runBlocking {
        app.settleKept()
        IncomingQueue.session = app.sessionManager.sessionTag()
        IncomingQueue.share.value = listOf(Uri.parse("content://shared/1"))
        expire()
        assertNull(IncomingQueue.share.value)
        assertEquals(1, IncomingQueue.waiting?.size)
    }
}
