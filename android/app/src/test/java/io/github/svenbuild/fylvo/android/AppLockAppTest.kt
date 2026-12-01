package io.github.svenbuild.fylvo.android

import android.app.Activity
import android.app.KeyguardManager
import android.content.Intent
import android.content.pm.PackageManager
import android.hardware.biometrics.BiometricManager
import android.os.Looper
import android.view.View
import android.view.ViewGroup
import androidx.compose.ui.platform.ViewRootForTest
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getAllSemanticsNodes
import androidx.compose.ui.semantics.getOrNull
import androidx.lifecycle.ViewModelProvider
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.AppLock
import io.github.svenbuild.fylvo.android.data.prefs.AccountPrefsRepository
import io.github.svenbuild.fylvo.android.data.prefs.Incoming
import io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue
import io.github.svenbuild.fylvo.android.data.prefs.MobilePrefs
import io.github.svenbuild.fylvo.android.data.prefs.ThemeMode
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNotNull
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.android.controller.ActivityController
import org.robolectric.annotation.Config
import org.robolectric.shadow.api.Shadow
import org.robolectric.shadows.ShadowBiometricManager
import java.util.concurrent.CountDownLatch
import java.util.concurrent.TimeUnit

/** The app lock with the real screens: the files, the switch and the lock screen. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [28, 34], application = FylvoApp::class)
class AppLockAppTest {
    private val app get() = RuntimeEnvironment.getApplication() as FylvoApp
    private val keyguard get() = shadowOf(app.getSystemService(KeyguardManager::class.java))

    /** The content of a file arrives when this is open. */
    private val content = CountDownLatch(1)
    /** The network is weak: only the first answer of the account's settings comes. */
    private var weak = false
    private val server: FakeServer = FakeServer { request, _ -> answer(request) }
    private fun answer(request: String): String = when {
        "/content/" in request -> "SECRET".also { content.await(60, TimeUnit.SECONDS) }
        "file/url" in request -> """{"code":0,"data":{"urls":[{"url":"${server.url}/content/a.bin"}]}}"""
        "GET /api/v4/file?" in request -> """{"code":0,"data":{"files":[{"type":0,"id":"f1","name":"a.bin","path":"cloudreve://my/a.bin","size":6}],"pagination":{}}}"""
        "fylvo/favorites" in request && weak -> "no answer"
        "fylvo/favorites" in request -> """{"code":0,"data":{"files":[{"type":0,"id":"f1","name":"a.bin","path":"cloudreve://my/a.bin"}]}}"""
        "fylvo/prefs" in request -> """{"code":0,"data":{"appearance":{"mode":"dark"}}}"""
        else -> """{"code":0,"data":{"files":[],"pagination":{}}}"""
    }

    @Before fun start() {
        FakeKeystore.install()
        // It keeps the folders of the test before.
        (androidx.core.content.FileProvider::class.java.getDeclaredField("sCache").apply { isAccessible = true }.get(null) as MutableMap<*, *>).clear()
        shadowOf(app).grantPermissions("android.permission.POST_NOTIFICATIONS")
        runCatching { WorkManager.initialize(app, Configuration.Builder().build()) }
        IncomingQueue.clear()
        screenLock(true)
        runBlocking {
            app.sessionManager.saveServerUrl(server.url)
            app.sessionManager.saveSession("access", "refresh", System.currentTimeMillis() + 3_600_000, "a@example.com", "A", "u1")
        }
    }

    private val built = ArrayList<ActivityController<*>>()

    @After fun stop() {
        // Nothing of one test may reach the next: windows, and frames Compose waits for.
        built.forEach { if (!it.get().isDestroyed) runCatching { it.destroy() } }
        idle(300)
        content.countDown()
        IncomingQueue.clear()
        server.close()
    }

    /** The phone has a PIN (or none). */
    private fun screenLock(on: Boolean) {
        keyguard.setIsDeviceSecure(on)
        keyguard.setIsKeyguardSecure(on)
        if (android.os.Build.VERSION.SDK_INT >= 30) Shadow.extract<ShadowBiometricManager>(app.getSystemService(BiometricManager::class.java)).run {
            setAuthenticatorType(AppLock.AUTHENTICATORS)
            setCanAuthenticate(on)
        }
    }

    private fun idle(ms: Long = 1_000) {
        repeat((ms / 20).toInt()) {
            shadowOf(Looper.getMainLooper()).idleFor(java.time.Duration.ofMillis(20))
            Thread.sleep(2)
        }
    }

    /** Every activity started by the app until now, the last one last. */
    private fun started(): List<String?> = generateSequence { shadowOf(app).nextStartedActivity }
        .map { it.component?.className ?: it.action }.toList()

    @Suppress("PrivateApi")
    private fun windows(): List<View> {
        val type = Class.forName("android.view.WindowManagerGlobal")
        val views = type.getDeclaredField("mViews").apply { isAccessible = true }.get(type.getMethod("getInstance").invoke(null))
        return (views as List<*>).filterIsInstance<View>()
    }

    private fun roots(view: View): List<ViewRootForTest> =
        listOfNotNull(view as? ViewRootForTest) + (if (view is ViewGroup) (0 until view.childCount).flatMap { roots(view.getChildAt(it)) } else emptyList())

    private fun SemanticsNode.text() = config.getOrNull(SemanticsProperties.Text).orEmpty().joinToString(" ")
    private fun nodes() = windows().flatMap(::roots).flatMap { it.semanticsOwner.getAllSemanticsNodes(mergingEnabled = true) }
    private fun shown(text: String) = nodes().any { text in it.text() }
    private fun tap(text: String) {
        waitUntil("$text: ${nodes().map { it.text() }}") { shown(text) }
        val node = nodes().last { text in it.text() && it.config.getOrNull(SemanticsActions.OnClick) != null }
        node.config[SemanticsActions.OnClick].action!!()
        idle(300)
    }

    private fun open() = Robolectric.buildActivity(MainActivity::class.java, Intent(Intent.ACTION_MAIN)).also { built += it }.setup()
        .also { waitUntil("the files") { shown("a.bin") } }

    private fun ActivityController<MainActivity>.leave() = pause().stop()

    /** Back in the app, which is locked: LockActivity is started, this screen is not stopped yet. */
    private fun ActivityController<MainActivity>.comeBackLocked() {
        restart()
        resume()
        idle()
    }

    /** LockActivity unlocks; this screen was [stopped] before. */
    private fun ActivityController<MainActivity>.unlock(stopped: Boolean) {
        app.appLock.entered()
        pause()
        if (stopped) stop()
        app.appLock.unlock()
        if (stopped) restart()
        resume()
        app.appLock.left(false)
        idle()
    }

    private fun ActivityController<MainActivity>.alpha() = get().findViewById<View>(android.R.id.content).alpha
    private val lockScreen = LockActivity::class.java.name
    private val bin = FileObject(type = 0, name = "a.bin", path = "cloudreve://my/a.bin", size = 6)
    private fun model(activity: MainActivity) = ViewModelProvider(activity)[FilesViewModel::class.java]

    @Test fun filesToSendWaitForTheUnlock() {
        val main = open()
        app.appLock.setEnabled(true)
        model(main.get()).sendFiles(main.get(), listOf(bin))
        main.leave()
        content.countDown()
        waitUntil("ready") { model(main.get()).state.value.toSend != null }
        started()
        main.comeBackLocked()
        assertEquals(listOf(lockScreen), started())
        main.unlock(stopped = true)
        assertEquals(listOf(Intent.ACTION_CHOOSER), started())
    }

    @Test fun aFileOpensAfterTheUnlock() {
        val main = open()
        app.appLock.setEnabled(true)
        idle()
        started()
        tap("a.bin")
        main.leave()
        main.comeBackLocked()
        assertEquals(listOf(lockScreen), started())
        content.countDown()
        waitUntil("downloaded") { model(main.get()).state.value.downloading.isEmpty() }
        idle()
        assertEquals("nothing opens over the lock screen", emptyList<String>(), started())
        main.unlock(stopped = true)
        assertEquals(listOf(Intent.ACTION_VIEW), started())
    }

    @Test fun aFileOfAnEndedSessionDoesNotOpen() {
        val main = open()
        app.appLock.setEnabled(true)
        started()
        tap("a.bin")
        main.leave()
        main.comeBackLocked()
        content.countDown()
        waitUntil("downloaded") { model(main.get()).state.value.downloading.isEmpty() }
        app.sessionManager.endGeneration()
        app.appLock.unlock()
        idle()
        assertFalse(Intent.ACTION_VIEW in started())
    }

    @Test fun withTheLockOffAFileOpensAtOnce() {
        content.countDown()
        val main = open()
        started()
        tap("a.bin")
        waitUntil("downloaded") { model(main.get()).state.value.downloading.isEmpty() && java.io.File(app.cacheDir, "downloads").exists() }
        idle()
        assertEquals(listOf(Intent.ACTION_VIEW), started())
        main.leave()
    }

    @Test fun aRequestWaitsForTheUnlock() {
        val main = open()
        app.appLock.setEnabled(true)
        main.leave()
        main.newIntent(Intent(app, MainActivity::class.java).setAction("io.github.svenbuild.fylvo.android.action.SEARCH"))
        main.comeBackLocked()
        assertEquals(Incoming.Search, IncomingQueue.pending.value)
        main.unlock(stopped = true)
        assertNull(IncomingQueue.pending.value)
    }

    @Test fun aQuickUnlockShowsTheApp() {
        val main = open()
        app.appLock.setEnabled(true)
        main.leave()
        main.comeBackLocked()
        assertEquals(0f, main.alpha())
        main.unlock(stopped = false)
        assertEquals(1f, main.alpha())
    }

    @Test fun aQuickUnlockOfAColdStartBuildsTheApp() {
        app.appLock.setEnabled(true)
        val main = Robolectric.buildActivity(MainActivity::class.java, Intent(Intent.ACTION_MAIN)).also { built += it }.setup()
        idle()
        assertTrue(nodes().isEmpty() || nodes().all { it.text().isEmpty() })
        main.unlock(stopped = false)
        waitUntil("the files") { shown("a.bin") }
    }

    @Config(sdk = [29, 34], application = FylvoApp::class)
    @Test fun dialogsAreHiddenToo() {
        val main = open()
        val dialog = android.app.Dialog(main.get()).apply { show() }
        val off = main.leave()
        assertEquals("lock off", 1f, dialog.window!!.decorView.alpha)
        off.restart().resume()
        app.appLock.setEnabled(true)
        main.leave()
        assertEquals(0f, dialog.window!!.decorView.alpha)
        main.comeBackLocked()
        assertEquals(0f, dialog.window!!.decorView.alpha)
        main.unlock(stopped = true)
        assertEquals(1f, dialog.window!!.decorView.alpha)
    }

    // ---- the switch -----------------------------------------------------------------------------

    private fun account() = open().also {
        tap("Account")
        waitUntil("the switch") { shown("App lock") }
        started()
    }

    private fun ActivityController<MainActivity>.answerLockScreen(result: Int) {
        val asked = shadowOf(get()).nextStartedActivityForResult
        assertEquals(lockScreen, asked.intent.component?.className)
        shadowOf(get()).receiveResult(asked.intent, result, null)
        idle(300)
    }

    @Test fun theSwitchNeedsTheUnlockBothWays() {
        val main = account()
        listOf(true, false).forEach { on ->
            tap("App lock")
            main.answerLockScreen(Activity.RESULT_CANCELED)
            assertEquals(!on, app.appLock.enabled.value)
            tap("App lock")
            main.answerLockScreen(Activity.RESULT_OK)
            assertEquals(on, app.appLock.enabled.value)
        }
    }

    // The framework of the tests always takes the PIN on later versions.
    @Config(sdk = [28], application = FylvoApp::class)
    @Test fun withoutAScreenLockTheSwitchStaysOff() {
        screenLock(false)
        account()
        tap("App lock")
        assertEquals(emptyList<String>(), started())
        assertTrue(shown("Set up screen lock"))
        assertFalse(app.appLock.enabled.value)
    }

    // ---- the lock screen ------------------------------------------------------------------------

    private fun lockActivity(intent: Intent = Intent(app, LockActivity::class.java)) =
        Robolectric.buildActivity(LockActivity::class.java, intent).also { built += it }.create().start().postCreate(null).resume().visible().also { idle(300) }

    private fun LockActivity.callback(): androidx.biometric.BiometricPrompt.AuthenticationCallback {
        @Suppress("UNCHECKED_CAST")
        val type = Class.forName("androidx.biometric.BiometricViewModel") as Class<androidx.lifecycle.ViewModel>
        return type.getDeclaredMethod("getClientCallback").apply { isAccessible = true }
            .invoke(ViewModelProvider(this)[type]) as androidx.biometric.BiometricPrompt.AuthenticationCallback
    }

    private fun LockActivity.succeed() = callback().onAuthenticationSucceeded(
        androidx.biometric.BiometricPrompt.AuthenticationResult::class.java.declaredConstructors.single().apply { isAccessible = true }
            .newInstance(null, 1) as androidx.biometric.BiometricPrompt.AuthenticationResult,
    )

    private fun locked() = app.appLock.run {
        setEnabled(true)
        assertTrue(isLocked())
    }

    @Test fun onlyTheRightFingerUnlocks() {
        locked()
        val activity = lockActivity().get()
        activity.callback().onAuthenticationFailed()
        activity.callback().onAuthenticationError(androidx.biometric.BiometricPrompt.ERROR_USER_CANCELED, "")
        assertTrue(app.appLock.isLocked())
        assertFalse(activity.isFinishing)
        assertEquals(Activity.RESULT_CANCELED, shadowOf(activity).resultCode)
        assertTrue(shown("Fylvo is locked"))
        activity.succeed()
        assertFalse(app.appLock.isLocked())
        assertTrue(activity.isFinishing)
        assertEquals(Activity.RESULT_OK, shadowOf(activity).resultCode)
    }

    @Test fun backLeavesTheApp() {
        locked()
        val activity = lockActivity().get()
        activity.onBackPressedDispatcher.onBackPressed()
        assertFalse(activity.isFinishing)
        assertTrue(app.appLock.isLocked())
    }

    /** Android 10 without a sensor: its biometric prompt ends with an error, also for the PIN. */
    @Config(sdk = [29], application = FylvoApp::class)
    @Test fun android10WithoutASensorAsksForThePin() {
        locked()
        val activity = lockActivity().get()
        val pin = shadowOf(activity).nextStartedActivityForResult
        assertNotNull("the PIN page", pin)
        shadowOf(activity).receiveResult(pin.intent, Activity.RESULT_CANCELED, null)
        idle(300)
        assertTrue(app.appLock.isLocked())
        assertFalse(activity.isFinishing)
        tap("Unlock")
        shadowOf(activity).receiveResult(shadowOf(activity).nextStartedActivityForResult.intent, Activity.RESULT_OK, null)
        assertFalse(app.appLock.isLocked())
        assertTrue(activity.isFinishing)
    }

    @Config(sdk = [29], application = FylvoApp::class)
    @Test fun android10WithASensorUsesThePrompt() {
        shadowOf(app.packageManager).setSystemFeature(PackageManager.FEATURE_FINGERPRINT, true)
        locked()
        assertNull(shadowOf(lockActivity().get()).nextStartedActivityForResult)
    }

    // ---- the account's settings, when the app starts locked ----------------------------------------

    private fun newProcess() = AccountPrefsRepository(app, app.apiClient, app.sessionManager) {}

    @Test fun theLockScreenHasTheAccountsColours() {
        runBlocking { app.accountPrefs.refresh() }
        val fresh = newProcess()
        app.javaClass.getDeclaredField("accountPrefs").apply { isAccessible = true }.set(app, fresh)
        locked()
        lockActivity()
        waitUntil("the stored copy") { fresh.state.value.prefs?.appearance?.mode == "dark" }
        assertTrue(shown("Fylvo is locked"))
    }

    @Test fun anAnswerBeforeTheUnlockKeepsTheStoredCopy() = runBlocking {
        app.accountPrefs.refresh()
        assertEquals(listOf("f1"), app.accountPrefs.state.value.favorites?.files?.map { it.id })
        weak = true
        val fresh = newProcess()
        app.javaClass.getDeclaredField("accountPrefs").apply { isAccessible = true }.set(app, fresh)
        locked()
        Robolectric.buildActivity(MainActivity::class.java, Intent(Intent.ACTION_MAIN)).also { built += it }.setup()
        waitUntil("the answer") { fresh.state.value.supported == true }
        idle(300)
        val later = newProcess().apply { restore() }
        assertEquals(listOf("f1"), later.state.value.favorites?.files?.map { it.id })
    }

    // ---- the offer after the update -----------------------------------------------------------------

    private val ordinary = Intent(Intent.ACTION_MAIN).addCategory(Intent.CATEGORY_LAUNCHER)
    private fun updated(yes: Boolean = true) = shadowOf(app.packageManager).getInternalMutablePackageInfo(app.packageName).run {
        firstInstallTime = 1
        lastUpdateTime = if (yes) 2 else 1
    }
    private fun begin(intent: Intent = ordinary, state: android.os.Bundle? = null): ActivityController<MainActivity> {
        val main = Robolectric.buildActivity(MainActivity::class.java, intent).also { built += it }
        if (state == null) main.setup() else main.setup(state)
        idle(400)
        return main
    }
    private fun offer() = shown("Not now")
    private fun ActivityController<MainActivity>.end() = pause().stop().destroy().also { idle(100) }

    @Test fun afterTheUpdateTheLockIsOfferedOnce() {
        updated()
        begin().apply { waitUntil("offer") { offer() } }.also { tap("Not now") }.end()
        assertFalse(app.appLock.enabled.value)
        assertFalse("a new process", AppLock(app).offered(app))
        begin()
        assertFalse(offer())
    }

    @Test fun theOfferSetsUpTheLockAfterTheUnlock() {
        updated()
        val main = begin()
        waitUntil("offer") { offer() }
        tap("Set up")
        assertFalse(offer())
        assertFalse("not before the unlock", app.appLock.enabled.value)
        main.answerLockScreen(Activity.RESULT_OK)
        assertTrue(app.appLock.enabled.value)
    }

    @Test fun setUpWithoutTheUnlockCountsAsSeen() {
        updated()
        val main = begin()
        waitUntil("offer") { offer() }
        tap("Set up")
        main.answerLockScreen(Activity.RESULT_CANCELED)
        assertFalse(app.appLock.enabled.value)
        assertFalse(AppLock(app).offered(app))
    }

    @Test fun backCountsAsSeen() {
        updated()
        begin()
        waitUntil("offer") { offer() }
        assertTrue(AppLock(app).offered(app))
        val dismiss = windows().last { roots(it).isNotEmpty() && roots(it).any { r -> r.semanticsOwner.getAllSemanticsNodes(true).any { n -> "Not now" in n.text() } } }
        val back = android.view.KeyEvent(android.view.KeyEvent.ACTION_UP, android.view.KeyEvent.KEYCODE_BACK)
        dismiss.dispatchKeyEvent(android.view.KeyEvent(android.view.KeyEvent.ACTION_DOWN, android.view.KeyEvent.KEYCODE_BACK))
        dismiss.dispatchKeyEvent(back)
        idle(300)
        assertFalse(offer())
        assertFalse(AppLock(app).offered(app))
    }

    @Test fun aNewInstallationIsNotOfferedTheLockAlsoAfterAnUpdate() {
        updated(false)
        begin().end()
        assertFalse(offer())
        updated()
        begin()
        assertFalse(offer())
    }

    @Test fun openedWithSomethingToDoTheOfferWaitsForTheNextStart() {
        updated()
        val share = Intent(Intent.ACTION_SEND).putExtra(Intent.EXTRA_TEXT, "text")
        listOf(share, Intent("io.github.svenbuild.fylvo.android.action.SEARCH"), Intent(Intent.ACTION_VIEW, android.net.Uri.parse("fylvo://connected")), Intent(Intent.ACTION_MAIN)).forEach {
            begin(it).end()
            assertFalse("$it", offer())
        }
        val main = begin()
        waitUntil("offer") { offer() }
        main.newIntent(Intent("io.github.svenbuild.fylvo.android.action.SEARCH"))
        idle(300)
        assertFalse("a widget meanwhile", offer())
        main.end()
        begin()
        waitUntil("the next start") { offer() }
    }

    @Test fun theOfferSurvivesARebuiltScreen() {
        updated()
        val state = android.os.Bundle()
        val main = begin()
        waitUntil("offer") { offer() }
        main.pause().saveInstanceState(state).stop().destroy()
        idle(100)
        begin(state = state)
        waitUntil("again") { offer() }
    }

    @Test fun withTheLockOnNothingIsOffered() {
        updated()
        app.appLock.entered()
        app.appLock.setEnabled(true)
        begin()
        waitUntil("the files") { shown("a.bin") }
        assertFalse(offer())
    }

    @Test fun signedOutNothingIsOffered() {
        updated()
        runBlocking { app.sessionManager.clear() }
        begin()
        assertFalse(offer())
        assertTrue("later", AppLock(app).offered(app))
    }

    // The framework of the tests always takes the PIN on later versions.
    @Config(sdk = [28], application = FylvoApp::class)
    @Test fun withoutAScreenLockNothingIsOffered() {
        updated()
        screenLock(false)
        begin()
        waitUntil("the files") { shown("a.bin") }
        assertFalse(offer())
    }
}
