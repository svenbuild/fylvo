package io.github.svenbuild.fylvo.android

import android.Manifest
import android.content.ContextWrapper
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.view.View
import android.view.WindowManager
import android.view.inspector.WindowInspector
import kotlinx.coroutines.Dispatchers
import androidx.lifecycle.lifecycleScope
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.compose.runtime.LaunchedEffect
import androidx.core.content.ContextCompat
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.runtime.remember
import androidx.compose.runtime.saveable.rememberSaveable
import androidx.compose.ui.platform.LocalContext
import androidx.lifecycle.ViewModel
import androidx.lifecycle.ViewModelProvider
import androidx.lifecycle.withStarted
import androidx.lifecycle.viewmodel.compose.viewModel
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.flow.first
import io.github.svenbuild.fylvo.android.data.prefs.Incoming
import io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue
import io.github.svenbuild.fylvo.android.ui.files.FilesScreen
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import io.github.svenbuild.fylvo.android.ui.login.LoginScreen
import io.github.svenbuild.fylvo.android.ui.login.LoginViewModel
import io.github.svenbuild.fylvo.android.ui.theme.FylvoTheme
import io.github.svenbuild.fylvo.android.util.AppLanguage
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.work.InboxWorker
import io.github.svenbuild.fylvo.android.work.UploadWorker

// AppCompatActivity for the per-app language (util/AppLanguage.kt); the UI is all Compose.
class MainActivity : AppCompatActivity() {

    private val lock get() = (application as FylvoApp).appLock
    /** Fylvo: nothing is built before the first unlock; later locks keep the screens (LockActivity lies over them). */
    private var opened by mutableStateOf(false)
    private var hidden = false
    /** Opened from the launcher, with nothing to do: the app lock may be offered. */
    private var ordinary = false
    private var offerLock by mutableStateOf(false)
    /** The request of a shortcut, the widget or a link that came last. */
    private var asked: Intent? = null

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        // Only here the stored choice is known (before Android 13 it needs an activity).
        AppLanguage.replaceRemoved()
        // The activity is recreated on a language change, so the labels follow it.
        CrUri.useLabelsFrom(this)
        enableEdgeToEdge()
        opened = !lock.isLocked()
        // Fylvo: with the app lock no content in the app overview; also when it is switched on or off.
        lifecycleScope.launch {
            lock.enabled.collect { on ->
                if (on) window.addFlags(WindowManager.LayoutParams.FLAG_SECURE) else window.clearFlags(WindowManager.LayoutParams.FLAG_SECURE)
            }
        }
        val fromHistory = intent.flags and Intent.FLAG_ACTIVITY_LAUNCHED_FROM_HISTORY != 0
        if (savedInstanceState == null && !fromHistory) handleShareIntent(intent)
        // Fylvo: rebuilt while a shared file waits for the sign-in.
        else if (savedInstanceState?.getBoolean(SHARE_WAITS) == true && IncomingQueue.waiting == null) handleShareIntent(intent)
        // Fylvo: shared files and requests that waited for the unlock when the system ended the app.
        @Suppress("DEPRECATION")
        val shared = savedInstanceState?.getParcelableArrayList<Uri>(SHARE_LOCKED)
        val nothingWaits = IncomingQueue.pending.value == null
        @Suppress("DEPRECATION")
        if (nothingWaits) savedInstanceState?.getParcelable<Intent>(REQUEST_LOCKED)?.let(::handleShareIntent)
        if (shared != null && nothingWaits) {
            handleShareIntent(Intent(Intent.ACTION_SEND_MULTIPLE).putParcelableArrayListExtra(Intent.EXTRA_STREAM, shared))
        }
        ordinary = savedInstanceState?.getBoolean(ORDINARY) ?: (intent.action == Intent.ACTION_MAIN && intent.hasCategory(Intent.CATEGORY_LAUNCHER))
        lifecycleScope.launch {
            val due = withContext(Dispatchers.IO) { lock.offered(this@MainActivity) }
            offerLock = due && ordinary
        }
        setContent { if (opened) App(offerLock) { ordinary = false; offerLock = false } }
    }

    override fun onStart() {
        super.onStart()
        lock.entered()
        if (lock.isLocked()) {
            startActivity(Intent(this, LockActivity::class.java).addFlags(Intent.FLAG_ACTIVITY_NO_ANIMATION))
        } else {
            reveal()
        }
    }

    private fun reveal() {
        opened = true
        if (hidden) showWindows(true)
    }

    override fun onStop() {
        super.onStop()
        lock.left(isChangingConfigurations)
        // Not even for a moment when the app comes back locked.
        if (lock.enabled.value) showWindows(false)
    }

    /** Fylvo: this screen and its dialogs (Android 9 has no way to them: there only the screen). */
    private fun showWindows(show: Boolean) {
        hidden = !show
        val windows = if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) WindowInspector.getGlobalWindowViews() else emptyList()
        val dialogs = windows.filter { view ->
            generateSequence(view.context) { (it as? ContextWrapper)?.baseContext }.any { it === this }
        }
        (dialogs + findViewById<View>(android.R.id.content)).forEach { it.alpha = if (show) 1f else 0f }
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putBoolean(ORDINARY, ordinary)
        outState.putBoolean(SHARE_WAITS, IncomingQueue.waiting != null)
        // Fylvo: the saved state has room for a limited number only.
        val shared = (IncomingQueue.pending.value as? Incoming.Share)?.uris?.takeIf { lock.isLocked() && it.size <= 500 }
        if (shared != null) outState.putParcelableArrayList(SHARE_LOCKED, ArrayList(shared))
        if (lock.isLocked() && IncomingQueue.request != null) outState.putParcelable(REQUEST_LOCKED, asked)
    }

    /** Fylvo: back in the app: edited files that wait get their check soon. */
    override fun onResume() {
        super.onResume()
        // Fylvo: unlocked before this screen was stopped: there is no new start.
        if (!lock.isLocked()) reveal()
        val app = application as FylvoApp
        lifecycleScope.launch { runCatching { app.offlineEdits.start() } }
        // Fylvo: settings changed on the web show up when coming back after a while.
        lifecycleScope.launch {
            if (app.sessionManager.isLoggedIn.first()) {
                runCatching { app.settleKept(); InboxWorker.check(app, ifOlderThanMs = INBOX_STALE_MS) }
                // Fylvo: behind the lock no screen has read the stored copy yet; the answer adds to it.
                if (lock.enabled.value && !app.accountPrefs.state.value.restored) runCatching { app.accountPrefs.restore() }
                runCatching { app.accountPrefs.refresh(ifOlderThanMs = io.github.svenbuild.fylvo.android.data.prefs.AccountPrefsRepository.STALE_MS) }
            }
        }
    }

    override fun onNewIntent(intent: Intent) {
        super.onNewIntent(intent)
        // Something to do comes first: the offer waits for the next start.
        if (intent.action != Intent.ACTION_MAIN) {
            ordinary = false
            offerLock = false
        }
        handleShareIntent(intent)
    }

    // Share-sheet target: files other apps hand to Fylvo. Fylvo: they wait for the sheet "Save in
    // Fylvo" (a folder is chosen first); shortcuts and the widget ask for search, upload, favourites
    // or a folder. Only while signed in; the screen takes the request once (IncomingQueue).
    private fun handleShareIntent(intent: Intent?) {
        val app = application as FylvoApp
        // Fylvo 1.6: the link back of a storage sign-in (fylvo://connected?...). Only exactly its
        // forms are taken (data/ConnectFlow), and only for the attempt of this account.
        if (intent?.action == Intent.ACTION_VIEW && intent.data?.scheme == "fylvo") {
            val link = intent.dataString?.let(io.github.svenbuild.fylvo.android.data.ConnectFlow::parseReturn)
            setIntent(Intent(this, MainActivity::class.java))
            if (link != null) lifecycleScope.launch {
                if (app.sessionManager.isLoggedIn.first()) runCatching { app.connect.onReturn(link) }
            }
            return
        }
        if (intent?.action?.startsWith("io.github.svenbuild.fylvo.android.action.") == true) {
            lifecycleScope.launch {
                if (!app.sessionManager.isLoggedIn.first()) return@launch
                val tag = app.sessionManager.sessionTag()
                io.github.svenbuild.fylvo.android.data.prefs.FylvoActions.parse(intent, app.accountPrefs.accountHash())
                    ?.let {
                        io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue.session = tag
                        asked = Intent(intent)
                        io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue.ask(it, app.appLock.enabled.value)
                    }
            }
            return
        }
        val uris = when (intent?.action) {
            Intent.ACTION_SEND -> listOfNotNull(
                @Suppress("DEPRECATION")
                intent.getParcelableExtra<Uri>(Intent.EXTRA_STREAM)
            )
            Intent.ACTION_SEND_MULTIPLE ->
                @Suppress("DEPRECATION")
                intent.getParcelableArrayListExtra<Uri>(Intent.EXTRA_STREAM)
            else -> null
        }
        // Fylvo 1.6: a shared text with a link (no file): a share link of the signed-in server opens
        // in the app; any other link only gets a message. The intent is cleared once handled.
        if (intent?.action == Intent.ACTION_SEND && uris.isNullOrEmpty()) {
            val url = intent.getStringExtra(Intent.EXTRA_TEXT)?.let(io.github.svenbuild.fylvo.android.util.ShareLinks::findUrl)
            if (url != null) {
                setIntent(Intent(this, MainActivity::class.java))
                lifecycleScope.launch {
                    if (!app.sessionManager.isLoggedIn.first()) return@launch
                    val ref = io.github.svenbuild.fylvo.android.util.ShareLinks.parse(url, app.sessionManager.serverUrlNow())
                    io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue.session = app.sessionManager.sessionTag()
                    // The password of the link stays in memory: after the end of the process it is asked for.
                    asked = ref?.let { Intent(Intent.ACTION_SEND).putExtra(Intent.EXTRA_TEXT, "${app.sessionManager.serverUrlNow().trimEnd('/')}/s/${it.id}") }
                    io.github.svenbuild.fylvo.android.data.prefs.IncomingQueue.ask(
                        ref?.let { io.github.svenbuild.fylvo.android.data.prefs.Incoming.ShareLink(it.id, it.password) }
                            ?: io.github.svenbuild.fylvo.android.data.prefs.Incoming.ForeignLink,
                        app.appLock.enabled.value,
                    )
                }
                return
            }
        }
        // Fylvo: only content:// documents of other apps, never file:// or our own providers.
        val accepted = uris.orEmpty().filter { UploadWorker.isForeignContentUri(this, it) }
        if (accepted.isNotEmpty()) {
            lifecycleScope.launch {
                if (!app.sessionManager.isLoggedIn.first()) {
                    // Fylvo: kept for the account whose sign-in expired, when it comes back (FylvoApp.settleKept).
                    if (app.sessionManager.ownerNow().isNotEmpty()) IncomingQueue.waiting = accepted
                    return@launch
                }
                IncomingQueue.session = app.sessionManager.sessionTag()
                IncomingQueue.ask(io.github.svenbuild.fylvo.android.data.prefs.Incoming.Share(accepted), app.appLock.enabled.value)
            }
        }
    }
}

/** Fylvo: coming back to the app asks for news at most this often. */
private const val INBOX_STALE_MS = 60_000L
private const val SHARE_WAITS = "share_waits"
private const val ORDINARY = "ordinary"
private const val SHARE_LOCKED = "share_locked"
private const val REQUEST_LOCKED = "request_locked"

/** Takes along [shared], handed to the app and not chosen a folder for yet, and the right to read it and [others]. */
private fun Intent.carryShared(shared: List<Uri>, others: List<Uri>) {
    if (shared.isNotEmpty()) {
        action = Intent.ACTION_SEND_MULTIPLE
        putParcelableArrayListExtra(Intent.EXTRA_STREAM, ArrayList(shared))
    }
    val uris = (shared + others).distinct().ifEmpty { return }
    clipData = android.content.ClipData.newRawUri(null, uris.first()).apply { uris.drop(1).forEach { addItem(android.content.ClipData.Item(it)) } }
    addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
}

private class AppViewModelFactory(private val app: FylvoApp) : ViewModelProvider.Factory {
    @Suppress("UNCHECKED_CAST")
    override fun <T : ViewModel> create(modelClass: Class<T>): T = when {
        modelClass.isAssignableFrom(LoginViewModel::class.java) ->
            LoginViewModel(app.sessionManager, app.apiClient) as T
        modelClass.isAssignableFrom(FilesViewModel::class.java) ->
            FilesViewModel(
                app.fileRepository,
                app.offlineManager,
                app.offlineEdits,
                app.viewSettings,
                androidx.work.WorkManager.getInstance(app),
                onSessionExpired = { app.endSession(expired = true) },
                followAccountView = {
                    val p = app.accountPrefs.state.value
                    p.usable && !p.disableViewSync && p.prefs?.customized?.contains("view") == true
                },
                writeFolderView = { uri, change -> app.accountPrefs.writeView(uri, change) },
            ) as T
        else -> throw IllegalArgumentException("Unknown ViewModel ${modelClass.name}")
    }
}

/** Fylvo: whether this screen has shown a signed-in account (also when it is rebuilt, like its other view models). */
private class ShownSession : ViewModel() {
    var signedIn by mutableStateOf(false)
}

@Composable
fun App(offerLock: Boolean, onLockOfferSeen: () -> Unit) {
    val context = LocalContext.current
    val app = context.applicationContext as FylvoApp
    val factory = remember { AppViewModelFactory(app) }
    val loggedIn by app.sessionManager.isLoggedIn.collectAsState(initial = null)

    // Fylvo: when a session ends (sign-out or expired) start the screen afresh in a new task,
    // so no listing, recent file or thumbnail URL of the old account survives in a view model.
    // The old screen shows no login form: a sign-in there would find the old view models.
    val shown = viewModel { ShownSession() }
    val lifecycle = androidx.lifecycle.compose.LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(loggedIn) {
        if (loggedIn == true) shown.signedIn = true
        if (loggedIn == false && shown.signedIn) {
            fun restart(change: Intent.() -> Unit) = context.startActivity(
                Intent(context, MainActivity::class.java)
                    .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK or Intent.FLAG_ACTIVITY_CLEAR_TASK).apply(change),
            )
            // Fylvo: a shared file that waits for the sign-in goes along, with the right to read it and
            // those of uploads that wait too.
            val borrowed = withContext(Dispatchers.IO) { runCatching { UploadWorker.borrowedUris(context) }.getOrDefault(emptyList()) }
            // Only from the foreground: Android ignores it otherwise.
            lifecycle.withStarted {
                val waiting = IncomingQueue.waiting.orEmpty()
                runCatching { restart { carryShared(waiting, borrowed) } }
                    .recoverCatching { restart { carryShared(waiting, emptyList()) } }
                    .onFailure { restart {} }
            }
        }
    }

    // Fylvo: the account's light/dark choice, accent and density (cached copy first, then the server).
    val prefsState by app.accountPrefs.state.collectAsState()
    var settled by remember(loggedIn) { mutableStateOf(false) }
    LaunchedEffect(loggedIn) {
        // Fylvo: not signed in (also when the stored sign-in cannot be read any more): the widget
        // shows no names of files.
        if (loggedIn == false) runCatching { io.github.svenbuild.fylvo.android.widget.FylvoWidget.clear(context) }
        if (loggedIn == true) {
            // Fylvo: before anything is shown: what an expired sign-in left goes on, or is removed.
            runCatching { app.settleKept() }
            settled = true
            // A storage problem (full, broken file) must not end the app at every start.
            runCatching { app.accountPrefs.restore() }.onFailure { app.accountPrefs.markRestored() }
            // Folders pinned for this account work again after a sign-in.
            runCatching { io.github.svenbuild.fylvo.android.widget.FolderShortcuts.enableFor(context, app.accountPrefs.accountHash()) }
            runCatching { app.accountPrefs.refresh(ifOlderThanMs = io.github.svenbuild.fylvo.android.data.prefs.AccountPrefsRepository.STALE_MS) }
            app.startInbox()
            runCatching { InboxWorker.check(app, ifOlderThanMs = INBOX_STALE_MS) }
            // Fylvo: the group rights decide which actions are offered.
            runCatching { app.account.ensureLoaded() }
        }
    }
    val prefs = prefsState.prefs.takeIf { prefsState.usable }
    val accent = prefs?.appearance?.accent?.let { key -> prefsState.accents.firstOrNull { it.key.equals(key, ignoreCase = true) } }
    FylvoTheme(
        mode = io.github.svenbuild.fylvo.android.data.prefs.MobilePrefs.mode(prefs),
        accent = accent,
    ) {
      androidx.compose.runtime.CompositionLocalProvider(
        io.github.svenbuild.fylvo.android.ui.theme.LocalListDensity provides io.github.svenbuild.fylvo.android.data.prefs.MobilePrefs.density(prefs),
        io.github.svenbuild.fylvo.android.ui.files.LocalFavoriteIds provides (if (prefs != null) prefsState.favoriteIds else emptySet()),
      ) {
        // Android 13+ needs a runtime grant before sync/upload notifications
        // can post; ask once the session is known to be signed in.
        val notifPermission = rememberLauncherForActivityResult(
            ActivityResultContracts.RequestPermission()
        ) { }
        // Ask once per app start, not again when a language change recreates the screen.
        var askedNotifications by rememberSaveable { mutableStateOf(false) }
        // Fylvo: look for an app update once per app start, quietly.
        LaunchedEffect(loggedIn) {
            if (loggedIn == true) app.appUpdater.checkOnStart()
        }
        LaunchedEffect(loggedIn) {
            if (loggedIn == true && !askedNotifications && Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU &&
                ContextCompat.checkSelfPermission(
                    context, Manifest.permission.POST_NOTIFICATIONS
                ) != PackageManager.PERMISSION_GRANTED
            ) {
                askedNotifications = true
                notifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }
        when (loggedIn) {
            null -> Unit // session store still loading; keep frame empty
            // Signing in flips loggedIn, which swaps in the files screen by itself.
            false -> if (!shown.signedIn) LoginScreen(viewModel = viewModel(factory = factory), onLoggedIn = {})
            // Fylvo: the cached customisation is read first, so the screen does not flicker.
            true -> if (prefsState.restored && settled) {
                FilesScreen(viewModel = viewModel(factory = factory))
                io.github.svenbuild.fylvo.android.ui.settings.AppLockOffer(app.appLock, offerLock, onLockOfferSeen)
            }
        }
      }
    }
}
