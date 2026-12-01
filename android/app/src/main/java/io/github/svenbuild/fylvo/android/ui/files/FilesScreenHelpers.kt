package io.github.svenbuild.fylvo.android.ui.files

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import androidx.core.content.FileProvider
import java.io.File

/** Fylvo: the phone has a connection (not whether the server answers). */
internal fun online(context: Context): Boolean =
    context.getSystemService(android.net.ConnectivityManager::class.java).activeNetwork != null

/** False when no app on the phone opens this kind of file (the file stays in the cache). */
internal fun openWithSystem(context: Context, local: File): Boolean =
    openWithSystem(context, FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", local))

/** Fylvo: the same for a saved download. */
internal fun openWithSystem(context: Context, uri: android.net.Uri): Boolean {
    val intent = Intent(Intent.ACTION_VIEW).apply {
        setDataAndType(uri, context.contentResolver.getType(uri) ?: "*/*")
        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        if (context !is android.app.Activity) addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
    }
    return try {
        context.startActivity(intent)
        true
    } catch (_: ActivityNotFoundException) {
        false
    }
}

/** Fylvo: from this size on the app asks before it fetches files to send them. */
internal const val SEND_ASK_BYTES = 100L * 1024 * 1024

/** Fylvo: the [files] themselves to an app the person picks; false when there is none. */
internal fun sendToApp(context: Context, files: List<File>): Boolean = runCatching {
    val uris = files.map { FileProvider.getUriForFile(context, "${context.packageName}.fileprovider", it) }
    val types = uris.map { context.contentResolver.getType(it) ?: "*/*" }.distinct()
    val intent = Intent(if (uris.size == 1) Intent.ACTION_SEND else Intent.ACTION_SEND_MULTIPLE).apply {
        type = types.singleOrNull() ?: types.map { it.substringBefore('/') }.distinct().singleOrNull()?.let { "$it/*" } ?: "*/*"
        if (uris.size == 1) putExtra(Intent.EXTRA_STREAM, uris.first()) else putParcelableArrayListExtra(Intent.EXTRA_STREAM, ArrayList(uris))
        clipData = android.content.ClipData.newRawUri(null, uris.first()).apply { uris.drop(1).forEach { addItem(android.content.ClipData.Item(it)) } }
        addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
    }
    context.startActivity(Intent.createChooser(intent, null))
}.isSuccess

/** Fylvo: the pages of places that are not folder listings. */
internal const val PAGE_FAVORITES = "favorites"
internal const val PAGE_TAGS = "tags"
/** Fylvo 1.6: the pages over Account. */
internal const val ACCOUNT_PROFILE = "profile"
internal const val ACCOUNT_SECURITY = "security"
internal const val ACCOUNT_TASKS = "tasks"

/** Fylvo 1.6: a phone folder waiting for its yes: target address, its id (null for the root), account. */
internal data class FolderUploadAsk(
    val scan: io.github.svenbuild.fylvo.android.work.FolderUpload.Scan,
    val target: String,
    val targetId: String?,
    val account: String,
) {
    /** Answered or gone: the pick is ended (or handed to the queuing) exactly once. */
    val ended = java.util.concurrent.atomic.AtomicBoolean(false)
}
internal const val ACCOUNT_CONNECTED = "connected"
/** Fylvo 1.6: "Shared by me", from the Shared tab or from Account. */
internal const val PAGE_SHARES = "shares"
/** Fylvo: [FilesUiState.origin] of a place opened from a page ("page:<page>"). */
internal const val PAGE_ORIGIN = "page:"
