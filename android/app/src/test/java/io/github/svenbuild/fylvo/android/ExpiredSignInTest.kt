package io.github.svenbuild.fylvo.android

import android.content.ContentProvider
import android.content.ContentValues
import android.net.Uri
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.data.prefs.Incoming
import io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue
import io.github.svenbuild.fylvo.android.data.prefs.ShareTargetStore
import io.github.svenbuild.fylvo.android.work.CameraPhotos
import io.github.svenbuild.fylvo.android.work.InboxWorker
import io.github.svenbuild.fylvo.android.work.UploadItem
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
import org.robolectric.Shadows.shadowOf
import org.robolectric.shadows.ShadowContentResolver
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

    private fun records(folder: String = "cloudreve://my/Sync") = app.syncFolderSettings.records(folder)

    private fun takePhoto(): Uri = CameraPhotos.create(app).also { CameraPhotos.fileOf(app, it)!!.writeText("photo") }
    private val exported get() = shadowOf(app.contentResolver).insertStatements.count { it.uri.authority == "media" }

    /** The phone's storage takes nothing ([full]), or it does again. */
    private fun storage(full: Boolean) = ShadowContentResolver.registerProviderInternal(
        "media",
        object : ContentProvider() {
            override fun onCreate() = true
            override fun query(uri: Uri, p: Array<String>?, s: String?, a: Array<String>?, o: String?): android.database.Cursor? = null
            override fun getType(uri: Uri): String? = null
            override fun insert(uri: Uri, values: ContentValues?): Uri? = if (full) null else Uri.withAppendedPath(uri, "1")
            override fun delete(uri: Uri, s: String?, a: Array<String>?) = 1
            override fun update(uri: Uri, values: ContentValues?, s: String?, a: Array<String>?) = 1
        },
    )

    /** What an account leaves: a waiting upload, the folder backup, a photo, the last folders, news. */
    private fun leaveWork() = runBlocking {
        app.settleKept()
        val photo = takePhoto()
        queue.create(listOf("content://docs/1", photo.toString()), listOf("a.txt", "p.jpg"), "cloudreve://my/A", false, account = UploadWorker.currentAccount(app))
        app.syncFolderSettings.setTreeUri("content://tree")
        app.syncFolderSettings.setEnabled(true)
        records().put(io.github.svenbuild.fylvo.android.data.BackupRecord("content://x", signature = "s"))
        app.inbox.setEnabled(false)
        ShareTargetStore(app).addRecent("cloudreve://my/A", "id1")
        assertFalse(kept().isEmpty())
    }

    private fun kept(): List<String> = runBlocking {
        listOfNotNull(
            "upload".takeIf { queue.ids().isNotEmpty() },
            "backup".takeIf { app.syncFolderSettings.snapshotNow().enabled },
            "records".takeIf { records()["content://x"].signature == "s" },
            "folders".takeIf { ShareTargetStore(app).recent().isNotEmpty() },
            "photo".takeIf { java.io.File(app.filesDir, "camera").listFiles().orEmpty().isNotEmpty() },
            "inbox".takeIf { !app.inbox.enabled.first() },
        )
    }

    private val everything = listOf("upload", "backup", "records", "folders", "photo", "inbox")

    private fun expire() = runBlocking { app.endSession(expired = true) }

    @Before fun start() {
        // It remembers the folder of the test before.
        androidx.core.content.FileProvider::class.java.getDeclaredField("sCache").apply { isAccessible = true }.let { (it.get(null) as MutableMap<*, *>).clear() }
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
        assertEquals(0, exported)
        signInOther()
        app.settleKept()
        assertEquals(emptyList<String>(), kept())
        assertEquals(1, exported)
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
        assertEquals(1, exported)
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

    private fun staysWhenTheStorageIsFull(end: suspend () -> Unit) = runBlocking {
        leaveWork()
        storage(full = true)
        end()
        assertEquals(listOf("photo"), kept())
        // The next starts of the app try again, also while signed out.
        UploadWorker.cleanUpOldBatches(app)
        assertEquals(listOf("photo"), kept())
        storage(full = false)
        UploadWorker.cleanUpOldBatches(app)
        assertEquals(emptyList<String>(), kept())
    }

    @Test fun aPhotoStaysWhenTheStorageIsFullAtSignOut() = staysWhenTheStorageIsFull { app.endSession() }

    @Test fun aPhotoStaysWhenTheStorageIsFullForAnotherAccount() = staysWhenTheStorageIsFull {
        expire()
        signIn(id = "u2")
        app.settleKept()
    }

    @Test fun aPhotoThatWaitsForItsAccountIsLeftAlone() = runBlocking {
        leaveWork()
        expire()
        java.io.File(app.filesDir, "camera").listFiles()!!.single().setLastModified(0)
        UploadWorker.cleanUpOldBatches(app)
        assertEquals(everything, kept())
        assertEquals(0, exported)
    }

    @Test fun aPhotoBeingTakenWhileSigningOutStays() = runBlocking {
        app.settleKept()
        takePhoto()
        app.endSession()
        assertEquals(listOf("photo"), kept())
    }

    @Test fun anUploadedPhotoGoesWithoutACopy() = runBlocking {
        app.settleKept()
        val photo = takePhoto()
        val batch = queue.create(listOf(photo.toString()), listOf("p.jpg"), "cloudreve://my", false, account = UploadWorker.currentAccount(app))
        queue.save(batch.with(0) { it.copy(state = UploadItem.State.Done) })
        app.endSession()
        assertEquals(emptyList<String>(), kept())
        assertEquals(0, exported)
    }

    @Test fun signingOutLeavesTheUnsavedTextOfAnotherAccount() = runBlocking {
        val draft = io.github.svenbuild.fylvo.android.data.Draft("a.txt", "cloudreve://my/a.txt", "f1", "v1", text = "text")
        app.drafts.put(app.accountPrefs.accountHash(), draft)
        expire()
        signIn(id = "u2", email = "b@example.com")
        app.settleKept()
        val other = app.accountPrefs.accountHash()
        app.drafts.put(other, draft)
        app.endSession()
        assertEquals(0, app.drafts.list(other).size)
        signIn()
        assertEquals("text", app.drafts.ofFile(app.accountPrefs.accountHash(), "f1")?.text)
    }

    @Test fun anotherBackupFolderStartsAfresh() = runBlocking {
        leaveWork()
        val before = app.syncFolderSettings.snapshotNow()
        assertTrue(app.syncFolderSettings.isStill(before))
        app.syncFolderSettings.setRemoteFolder("cloudreve://my/B")
        assertFalse(app.syncFolderSettings.isStill(before))
        assertEquals("", records("cloudreve://my/B")["content://x"].signature)
        assertEquals("s", records()["content://x"].signature)
        app.endSession()
        assertEquals("", records()["content://x"].signature)
    }

    @Test fun videoPositionsStayForTheSameAccountOnly() {
        runBlocking { app.settleKept() }
        app.playback.set("v", 100_000, 600_000)
        expire()
        signIn()
        runBlocking { app.settleKept() }
        assertEquals(100_000, app.playback.get("v"))
        expire()
        signIn(id = "u2")
        runBlocking { app.settleKept() }
        assertEquals(0, app.playback.get("v"))
    }

    @Test fun newsTheAppReadItselfAreToldToo() = runBlocking {
        FakeServer { _, _ ->
            """{"code":0,"data":{"now":"T","items":[{"kind":"share","id":"s1","at":"a","who":"Anna","name":"Fotos","uri":"cloudreve://s1@share","count":1}]}}"""
        }.use { server ->
            signIn(server = server.url)
            InboxWorker.check(app)
            val told = shadowOf(app.getSystemService(android.app.NotificationManager::class.java))
            assertEquals(1, told.size())
            InboxWorker.check(app)
            assertEquals(1, told.size())
            app.inbox.clear()
        }
    }

    @Test fun onlyWaitingSharedFilesTheAppMayStillReadAreHandedOn() = runBlocking {
        val mine = Uri.parse("content://docs/open")
        assertEquals(emptyList<Uri>(), UploadWorker.borrowedUris(app))
        queue.create(listOf(mine.toString(), takePhoto().toString()), listOf("a", "b"), "cloudreve://my", false)
        assertEquals(listOf(mine), UploadWorker.borrowedUris(app))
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
