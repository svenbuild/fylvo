package io.github.svenbuild.fylvo.android.data.prefs

import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.net.Uri
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import io.github.svenbuild.fylvo.android.MainActivity
import io.github.svenbuild.fylvo.android.util.CrUri
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.first
import java.security.MessageDigest

/**
 * Fylvo: what another app, the launcher (shortcuts) or the widget asks the app to show. It waits
 * here until the screen is ready and is taken exactly once (see FilesScreen).
 */
sealed interface Incoming {
    /** Files shared from another app: the sheet "Save in Fylvo" asks for the folder first. */
    data class Share(val uris: List<Uri>) : Incoming
    data object Search : Incoming
    /** Pick files on the phone, then the same sheet as [Share]. */
    data object Upload : Incoming
    data object Favorites : Incoming
    /** Open a folder of My files (or show a file in its folder). */
    data class Open(val uri: String, val folder: Boolean) : Incoming
    /** Fylvo 1.6: a share link of the signed-in server (the password stays in memory). */
    data class ShareLink(val id: String, val password: String) : Incoming
    /** Fylvo 1.6: a shared link that belongs to another server: only a message, no request. */
    data object ForeignLink : Incoming
}

/** Fylvo: the app's own actions for shortcuts and the widget; only navigation, never a change. */
object FylvoActions {
    const val SEARCH = "io.github.svenbuild.fylvo.android.action.SEARCH"
    const val UPLOAD = "io.github.svenbuild.fylvo.android.action.UPLOAD"
    const val FAVORITES = "io.github.svenbuild.fylvo.android.action.FAVORITES"
    const val OPEN = "io.github.svenbuild.fylvo.android.action.OPEN"
    /** A notification: opens the folder it is about. */
    const val SHOW = "io.github.svenbuild.fylvo.android.action.SHOW"
    const val EXTRA_ACCOUNT = "account"
    const val EXTRA_FOLDER = "folder"

    /** Short hash of "server|user id": binds a shortcut or widget entry to the account. */
    fun accountHash(accountKey: String): String {
        if (accountKey.isEmpty()) return ""
        val digest = MessageDigest.getInstance("SHA-256").digest(accountKey.toByteArray())
        return digest.take(8).joinToString("") { "%02x".format(it) }
    }

    /**
     * The request of [intent], or null when it is none of ours or not allowed: OPEN only for an
     * address below My files and only for the signed-in account ([accountHash]).
     */
    fun parse(intent: Intent?, accountHash: String): Incoming? = when (intent?.action) {
        SEARCH -> Incoming.Search
        UPLOAD -> Incoming.Upload
        FAVORITES -> Incoming.Favorites
        OPEN -> {
            val uri = intent.dataString?.takeIf { openAllowed(it) }
            val hash = intent.getStringExtra(EXTRA_ACCOUNT)
            if (uri != null && accountHash.isNotEmpty() && hash == accountHash) {
                Incoming.Open(uri, intent.getBooleanExtra(EXTRA_FOLDER, true))
            } else {
                null
            }
        }
        SHOW -> intent.dataString?.takeIf { showAllowed(it) && accountHash.isNotEmpty() && intent.getStringExtra(EXTRA_ACCOUNT) == accountHash }
            ?.let { Incoming.Open(it, folder = true) }
        else -> null
    }

    /** What a notification about [uri] opens; only for the account it was made for. */
    fun showIntent(context: Context, uri: String, accountHash: String, request: Int): PendingIntent = PendingIntent.getActivity(
        context, request,
        Intent(context, MainActivity::class.java).setAction(SHOW).setData(Uri.parse(uri)).putExtra(EXTRA_ACCOUNT, accountHash)
            .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK),
        PendingIntent.FLAG_IMMUTABLE or PendingIntent.FLAG_UPDATE_CURRENT,
    )

    /** Besides [openAllowed] My files itself and folders shared with the account (no link with a password). */
    fun showAllowed(uri: String): Boolean = openAllowed(uri) || uri == CrUri.MY_PREFIX ||
        (CrUri.isShare(uri) && !CrUri.hasSecret(uri) && !CrUri.isSearch(uri) && !uri.contains("/../") && !uri.endsWith("/.."))

    /** Only a plain address below My files (no search, no other root). */
    fun openAllowed(uri: String): Boolean =
        uri.startsWith(CrUri.MY_PREFIX + "/") && !CrUri.isSearch(uri) && !uri.contains("/../") && !uri.endsWith("/..")
}

private val Context.shareTargetStore by preferencesDataStore(name = "share_target")

/** Fylvo: the folder chosen last when sharing into Fylvo (this device only; gone at sign-out, kept for the same account after an expired sign-in). */
class ShareTargetStore(private val context: Context) {
    private val uriKey = stringPreferencesKey("uri")
    private val idKey = stringPreferencesKey("id")
    private val recentKey = stringPreferencesKey("recent")

    /** The folder and its id (null for My files itself, which cannot be replaced). */
    suspend fun get(): Pair<String, String?>? {
        val p = context.shareTargetStore.data.first()
        val uri = p[uriKey] ?: return null
        val id = p[idKey]?.ifEmpty { null }
        if (uri != CrUri.MY_PREFIX && (id == null || !FylvoActions.openAllowed(uri))) return null
        return uri to id
    }

    suspend fun set(uri: String, id: String) {
        context.shareTargetStore.edit {
            it[uriKey] = uri
            it[idKey] = id
        }
    }

    /** Fylvo: the folders below My files files were moved or copied to, the last one first (address and id). */
    suspend fun recent(): List<Pair<String, String>> = decodeRecent(context.shareTargetStore.data.first()[recentKey])

    suspend fun addRecent(uri: String, id: String) {
        if (!FylvoActions.openAllowed(uri)) return
        context.shareTargetStore.edit { it[recentKey] = withRecent(it[recentKey], uri, id) }
    }

    suspend fun clear() {
        context.shareTargetStore.edit { it.clear() }
    }
}

private const val MAX_RECENT = 5

/** Fylvo: [ShareTargetStore.recent] as it is stored: one "address id" per line (neither holds a blank). */
internal fun decodeRecent(stored: String?): List<Pair<String, String>> = stored.orEmpty().lines().mapNotNull { line ->
    val uri = line.substringBefore(' ')
    val id = line.substringAfter(' ', "")
    if (id.isNotEmpty() && FylvoActions.openAllowed(uri)) uri to id else null
}

/** [stored] with the folder [uri] in front; a folder that moved or was replaced is listed once. */
internal fun withRecent(stored: String?, uri: String, id: String): String =
    (listOf(uri to id) + decodeRecent(stored).filter { it.first != uri && it.second != id })
        .take(MAX_RECENT).joinToString("\n") { "${it.first} ${it.second}" }

/** Fylvo: requests that wait for the screen (process lifetime, survives a rebuilt activity). */
object IncomingQueue {
    val pending = MutableStateFlow<Incoming?>(null)
    /** With the app lock: what to open after the shared files that wait for the unlock. */
    private var next: Incoming? = null

    /** What waits besides shared files. */
    val request: Incoming? get() = pending.value.takeIf { it !is Incoming.Share } ?: next

    /** [lock]: the app lock is on, so requests may have to wait: none of them replaces shared files. */
    fun ask(request: Incoming, lock: Boolean) {
        val before = pending.value
        if (!lock || before == null || (before is Incoming.Share) == (request is Incoming.Share)) pending.value = request
        else if (request is Incoming.Share) {
            next = before
            pending.value = request
        } else next = request
    }

    /** [pending] was taken: what waits behind it. */
    fun taken() {
        pending.value = next
        next = null
    }

    fun clear() {
        next = null
        pending.value = null
    }

    /** The session the waiting request (and the share sheet) belongs to; another one drops them. */
    @Volatile var session: io.github.svenbuild.fylvo.android.api.SessionTag? = null
    /** Files waiting in the sheet "Save in Fylvo" (kept while the screen is rebuilt). */
    val share = MutableStateFlow<List<Uri>?>(null)
    /** Files shared while signed out: for the account whose sign-in expired, no other (see FylvoApp.settleKept). */
    @Volatile var waiting: List<Uri>? = null
    /** The folder chosen in that sheet (address and id; the id is null only for My files). */
    val shareTarget = MutableStateFlow<Pair<String, String?>?>(null)
}
