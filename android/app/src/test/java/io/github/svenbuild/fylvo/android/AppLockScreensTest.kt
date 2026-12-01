package io.github.svenbuild.fylvo.android

import android.app.Activity
import android.app.AuthenticationRequiredException
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Intent
import android.net.Uri
import android.os.Bundle
import android.view.WindowManager
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.data.AppLock
import io.github.svenbuild.fylvo.android.data.ConnectAttempt
import io.github.svenbuild.fylvo.android.data.ConnectAttemptStore
import io.github.svenbuild.fylvo.android.data.prefs.FylvoActions
import io.github.svenbuild.fylvo.android.data.prefs.Incoming
import io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue
import io.github.svenbuild.fylvo.android.provider.FylvoDocumentsProvider
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowContentResolver
import java.io.FileNotFoundException

/** The app lock: nothing of a locked app gets out, and what came in meanwhile goes on after the unlock. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [28, 29, 34], application = FylvoApp::class)
class AppLockScreensTest {
    private val app get() = RuntimeEnvironment.getApplication() as FylvoApp
    /** What happens while the server answers. */
    private var meanwhile = {}
    private val server: FakeServer = FakeServer { request, _ -> answer(request) }
    private fun answer(request: String): String {
        if ("file/url" in request) return """{"code":0,"data":{"urls":[{"url":"${server.url}/content/x"}]}}"""
        if ("file/thumb" in request) return """{"code":0,"data":{"url":"${server.url}/content/x"}}"""
        meanwhile()
        return if ("content" in request) "SECRET"
        else """{"code":0,"data":{"files":[{"type":0,"id":"f1","name":"plan.md","path":"$file"}],"pagination":{}}}"""
    }

    private fun signIn() = runBlocking {
        app.sessionManager.saveServerUrl(server.url)
        app.sessionManager.saveSession("access", "refresh", System.currentTimeMillis() + 3_600_000, "a@example.com", "A", "u1")
    }

    @Before fun start() {
        FakeKeystore.install()
        shadowOf(app.getSystemService(android.net.ConnectivityManager::class.java)).setActiveNetworkInfo(null)
        runCatching { WorkManager.initialize(app, Configuration.Builder().build()) }
        IncomingQueue.waiting = null
        IncomingQueue.clear()
        ShadowContentResolver.registerProviderInternal("docs", object : ContentProvider() {
            override fun onCreate() = true
            override fun query(uri: Uri, p: Array<String>?, s: String?, a: Array<String>?, o: String?) = null
            override fun getType(uri: Uri): String? = null
            override fun insert(uri: Uri, values: ContentValues?): Uri? = null
            override fun delete(uri: Uri, s: String?, a: Array<String>?) = 0
            override fun update(uri: Uri, values: ContentValues?, s: String?, a: Array<String>?) = 0
        })
        signIn()
    }

    @After fun stop() {
        org.robolectric.shadows.ShadowBinder.reset()
        server.close()
    }

    private fun lockOn() {
        app.appLock.setEnabled(true)
        assertTrue("no screen is visible", app.appLock.isLocked())
    }

    private fun main(intent: Intent = Intent(Intent.ACTION_MAIN)) = Robolectric.buildActivity(MainActivity::class.java, intent)
    private val Activity.secure get() = window.attributes.flags and WindowManager.LayoutParams.FLAG_SECURE != 0
    private fun share(name: String) = Intent(Intent.ACTION_SEND).putExtra(Intent.EXTRA_STREAM, Uri.parse("content://docs/$name"))
    private fun shared() = (IncomingQueue.pending.value as? Incoming.Share)?.uris?.map { it.lastPathSegment }

    @Test fun aLockedStartAsksAndBuildsNothing() {
        lockOn()
        val activity = main().create().start().get()
        assertEquals(LockActivity::class.java.name, shadowOf(activity).nextStartedActivity?.component?.className)
        assertTrue(activity.secure)
        val content = activity.findViewById<android.view.ViewGroup>(android.R.id.content).getChildAt(0) as android.view.ViewGroup
        assertEquals("nothing is composed", 0, content.childCount.let { if (it == 0) 0 else (content.getChildAt(0) as android.view.ViewGroup).childCount })
    }

    @Test fun offItNeitherAsksNorHides() {
        val controller = main().create().start().resume()
        val activity = controller.get()
        activity.findViewById<android.view.View>(android.R.id.content).alpha = 0.5f
        controller.pause().stop().restart().resume()
        assertEquals("not touched", 0.5f, activity.findViewById<android.view.View>(android.R.id.content).alpha)
        assertNull(shadowOf(activity).nextStartedActivity)
        assertFalse(activity.secure)
    }

    @Test fun theWindowFollowsTheSwitch() {
        val activity = main().create().start().get()
        app.appLock.setEnabled(true)
        shadowOf(android.os.Looper.getMainLooper()).idle()
        assertTrue(activity.secure)
        app.appLock.setEnabled(false)
        shadowOf(android.os.Looper.getMainLooper()).idle()
        assertFalse(activity.secure)
    }

    @Test fun leavingAndComingBackAsks() {
        val controller = main().create().start().resume()
        app.appLock.setEnabled(true)
        controller.pause().stop()
        assertEquals(0f, controller.get().findViewById<android.view.View>(android.R.id.content).alpha)
        controller.restart()
        assertEquals(LockActivity::class.java.name, shadowOf(controller.get()).nextStartedActivity?.component?.className)
        assertEquals(0f, controller.get().findViewById<android.view.View>(android.R.id.content).alpha)
        // LockActivity unlocks.
        controller.stop()
        app.appLock.entered()
        app.appLock.unlock()
        controller.restart()
        assertEquals(1f, controller.get().findViewById<android.view.View>(android.R.id.content).alpha)
        assertNull(shadowOf(controller.get()).nextStartedActivity)
    }

    /** The system ends the app while a share waits; the activity itself was started by another share before. */
    @Test fun aShareThatWaitsForTheUnlockIsNotLost() {
        val first = main(share("old.txt")).create().start()
        waitUntil("the first share") { shared() == listOf("old.txt") }
        IncomingQueue.pending.value = null
        first.stop()
        lockOn()
        first.newIntent(share("new.txt")).restart()
        waitUntil("the second share") { shared() == listOf("new.txt") }
        val state = Bundle()
        first.saveInstanceState(state).stop()

        IncomingQueue.pending.value = null
        main(share("old.txt")).create(state)
        waitUntil("the second share again") { shared() == listOf("new.txt") }
    }

    @Test fun aShareTakenIsNotTakenAgain() {
        val first = main(share("old.txt")).create().start()
        waitUntil("the share") { shared() == listOf("old.txt") }
        app.appLock.setEnabled(true)
        IncomingQueue.pending.value = null
        val state = Bundle()
        first.stop().saveInstanceState(state)
        main(share("old.txt")).create(state)
        shadowOf(android.os.Looper.getMainLooper()).idleFor(java.time.Duration.ofSeconds(1))
        assertNull(IncomingQueue.pending.value)
    }

    private fun idle() = shadowOf(android.os.Looper.getMainLooper()).idleFor(java.time.Duration.ofSeconds(1))
    private val search = Intent(FylvoActions.SEARCH)
    private fun link(password: String = "") = Intent(Intent.ACTION_SEND).putExtra(Intent.EXTRA_TEXT, "look: ${server.url}/s/AbCd$password")

    @Test fun aWaitingShareIsNotReplacedByAnotherRequest() {
        lockOn()
        listOf(search to Incoming.Search, link("/pw1") to Incoming.ShareLink("AbCd", "pw1")).forEach { (intent, request) ->
            val activity = main(share("a.txt")).create().start()
            waitUntil("the share") { shared() == listOf("a.txt") }
            activity.newIntent(intent)
            waitUntil("the request") { IncomingQueue.request == request }
            assertEquals(listOf("a.txt"), shared())
            IncomingQueue.taken()
            assertEquals(request, IncomingQueue.pending.value)
            IncomingQueue.taken()
            assertNull(IncomingQueue.pending.value)
        }
    }

    @Test fun aRequestThatWaitsIsNotReplacedByAShare() {
        lockOn()
        val activity = main(search).create().start()
        waitUntil("the request") { IncomingQueue.pending.value == Incoming.Search }
        activity.newIntent(share("a.txt"))
        waitUntil("the share") { shared() == listOf("a.txt") }
        IncomingQueue.taken()
        assertEquals(Incoming.Search, IncomingQueue.pending.value)
    }

    @Test fun withTheLockOffTheLastRequestCounts() {
        val activity = main(share("a.txt")).create()
        waitUntil("the share") { shared() == listOf("a.txt") }
        activity.newIntent(search)
        waitUntil("the request") { IncomingQueue.pending.value == Incoming.Search }
        IncomingQueue.taken()
        assertNull(IncomingQueue.pending.value)
    }

    @Test fun aSignOutDropsEverythingThatWaits() = runBlocking {
        IncomingQueue.ask(Incoming.Share(emptyList()), lock = true)
        IncomingQueue.ask(Incoming.Search, lock = true)
        app.endSession()
        assertNull(IncomingQueue.pending.value)
        assertNull(IncomingQueue.request)
    }

    /** The system ends the app while a share and a request wait. */
    @Test fun requestsThatWaitSurviveTheEndOfTheProcess() {
        lockOn()
        listOf(search to Incoming.Search, link("/pw1") to Incoming.ShareLink("AbCd", "")).forEach { (intent, request) ->
            listOf(true, false).forEach { withShare ->
                val first = main(if (withShare) share("a.txt") else intent).create().start()
                waitUntil("the first") { IncomingQueue.pending.value != null }
                if (withShare) {
                    first.newIntent(intent)
                    waitUntil("the second") { IncomingQueue.request != null }
                }
                val state = Bundle()
                first.saveInstanceState(state).stop()
                IncomingQueue.clear()
                assertFalse("the password stays in memory", android.os.Parcel.obtain().run { writeBundle(state); String(marshall(), Charsets.UTF_16LE) + String(marshall()) }.contains("pw1"))

                main().create(state)
                waitUntil("again") { IncomingQueue.request == request && (!withShare || shared() == listOf("a.txt")) }
                IncomingQueue.clear()
            }
        }
    }

    @Test fun aRequestTakenIsNotTakenAgain() {
        val first = main(search).create().start()
        waitUntil("the request") { IncomingQueue.pending.value == Incoming.Search }
        app.appLock.setEnabled(true)
        IncomingQueue.taken()
        val state = Bundle()
        first.stop().saveInstanceState(state)
        main(search).create(state)
        idle()
        assertNull(IncomingQueue.pending.value)
    }

    // ---- the sign-in at a storage -----------------------------------------------------------------

    private val attempts by lazy { ConnectAttemptStore(app) }
    private val code = "f".repeat(32)
    private fun finishes() = server.requests.filter { "connected/finish" in it.first }.map { it.second }
    private fun reconnecting(yes: Boolean = false) = attempts.save(
        ConnectAttempt(
            server.url, runBlocking { app.apiClient.accountTag() }, "a".repeat(16), "v".repeat(43), "drive", reconnect = "s1",
            startedAt = System.currentTimeMillis(), code = code.takeIf { yes }, yes = yes,
        ),
    )
    private val back get() = Intent(Intent.ACTION_VIEW, Uri.parse("fylvo://connected?attempt=${"a".repeat(16)}&finish=$code"))

    private fun unlockAndResume() {
        app.appLock.entered()
        app.appLock.unlock()
        resume()
    }

    /** Not blocking the main thread, where the link back may still be handled. */
    private fun resume() {
        val resumed = kotlinx.coroutines.CoroutineScope(kotlinx.coroutines.Dispatchers.IO).launch { app.connect.resume() }
        waitUntil("resumed") { resumed.isCompleted }
    }

    @Test fun theLinkBackChangesNothingBeforeTheUnlock() {
        listOf(true, false).forEach { cold ->
            server.requests.clear()
            reconnecting()
            val activity = main(if (cold) back else Intent(Intent.ACTION_MAIN)).create()
            lockOn()
            activity.start()
            if (!cold) activity.newIntent(back)
            waitUntil("the code is kept") { attempts.load()?.code == code }
            idle()
            resume()
            assertEquals(emptyList<String>(), finishes())
            app.appLock.unlock()
            resume()
            assertEquals(2, finishes().size)
            assertTrue("\"preview\":true" in finishes()[0])
            assertNull(attempts.load())
            activity.stop()
            app.appLock.setEnabled(false)
        }
    }

    @Test fun aYesOfBeforeIsNotSentBeforeTheUnlock() {
        lockOn()
        reconnecting(yes = true)
        main(back).create().start()
        idle()
        Thread.sleep(300)
        idle()
        assertEquals(emptyList<String>(), finishes())
        unlockAndResume()
        assertEquals(1, finishes().size)
    }

    @Test fun withTheLockOffTheLinkBackGoesOnAtOnce() {
        reconnecting()
        main(back).create()
        waitUntil("preview and save") { finishes().size == 2 && attempts.load() == null }
    }

    private val provider by lazy {
        // Asked by another app.
        org.robolectric.shadows.ShadowBinder.setCallingUid(android.os.Process.myUid() + 1)
        Robolectric.buildContentProvider(FylvoDocumentsProvider::class.java).create(
            android.content.pm.ProviderInfo().apply {
                authority = "${app.packageName}.documents"
                exported = true
                grantUriPermissions = true
                readPermission = android.Manifest.permission.MANAGE_DOCUMENTS
                writePermission = android.Manifest.permission.MANAGE_DOCUMENTS
            },
        ).get()
    }
    private val file = "cloudreve://my/plan.md"

    @Test fun lockedDocumentsAreRefusedAndOfferFylvo() {
        lockOn()
        val asked = listOf<() -> Unit>(
            { provider.queryChildDocuments("cloudreve://my", null, null as String?) },
            { provider.queryDocument(file, null) },
            { provider.querySearchDocuments("cloudreve://my", "plan", null) },
            { provider.openDocument(file, "r", null) },
            { provider.deleteDocument(file) },
            { provider.renameDocument(file, "other.md") },
            { provider.getDocumentType(file) },
        )
        asked.forEach {
            assertThrows(AuthenticationRequiredException::class.java) { it() }
        }
        assertThrows(FileNotFoundException::class.java) { provider.openDocumentThumbnail(file, null, null) }
        assertEquals("nothing was asked of the server", emptyList<Any>(), server.requests.toList())
        // The entry itself stays, so that it can be unlocked.
        assertEquals(1, provider.queryRoots(null).count)
        assertEquals(1, provider.queryDocument("cloudreve://my", null).count)
    }

    /** The folder backup reads a folder of Fylvo through the provider, also while the app is locked. */
    @Test fun theAppItselfReadsItsDocumentsWhileLocked() {
        lockOn()
        val documents = provider
        org.robolectric.shadows.ShadowBinder.setCallingUid(android.os.Process.myUid())
        assertEquals(1, documents.queryChildDocuments("cloudreve://my", null, null as String?).count)
        assertEquals(1, documents.queryDocument(file, null).count)
    }

    /** The app is left while the server answers. */
    private fun leaveMeanwhile() {
        app.appLock.entered()
        app.appLock.setEnabled(true)
        assertFalse(app.appLock.isLocked())
        meanwhile = {
            meanwhile = {}
            app.appLock.left(false)
        }
    }

    @Test fun whatArrivesAfterTheLockIsRefused() {
        val asked = listOf<() -> Unit>(
            { provider.queryChildDocuments("cloudreve://my", null, null as String?) },
            { provider.queryDocument(file, null) },
            { provider.querySearchDocuments("cloudreve://my", "plan", null) },
            { provider.openDocument(file, "r", null) },
        )
        asked.forEach {
            leaveMeanwhile()
            assertThrows(AuthenticationRequiredException::class.java) { it() }
        }
        leaveMeanwhile()
        val e = assertThrows(FileNotFoundException::class.java) { provider.openDocumentThumbnail(file, null, null) }
        assertEquals("Fylvo is locked", e.message)
    }

    @Test fun withTheLockOffDocumentsAreDelivered() {
        meanwhile = { app.appLock.left(false) }
        assertEquals(1, provider.queryChildDocuments("cloudreve://my", null, null as String?).count)
        assertEquals(1, provider.queryDocument(file, null).count)
        assertEquals(1, provider.querySearchDocuments("cloudreve://my", "plan", null).count)
        provider.openDocument(file, "r", null).close()
        provider.openDocumentThumbnail(file, null, null).close()
    }

    @Test fun unlockedDocumentsAreListed() {
        lockOn()
        app.appLock.entered()
        app.appLock.unlock()
        assertNotNull(provider.queryChildDocuments("cloudreve://my", null, null as String?))
        assertTrue(server.requests.isNotEmpty())
    }

    @Test fun aSignOutEndsTheLock() = runBlocking {
        lockOn()
        app.endSession()
        assertFalse(app.appLock.enabled.value)
        assertFalse(AppLock(app).enabled.value)
    }

    @Test fun anExpiredSignInKeepsTheLock() = runBlocking {
        lockOn()
        app.endSession(expired = true)
        assertTrue(app.appLock.isLocked())
        assertTrue(AppLock(app).enabled.value)
    }
}
