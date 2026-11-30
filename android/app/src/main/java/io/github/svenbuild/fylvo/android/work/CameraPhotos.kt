package io.github.svenbuild.fylvo.android.work

import android.content.Context
import android.net.Uri
import android.os.Build
import android.os.Environment
import android.os.Handler
import android.os.Looper
import android.util.Log
import android.widget.Toast
import androidx.core.content.FileProvider
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.util.localized
import io.github.svenbuild.fylvo.android.util.saveToDownloads
import java.io.File
import java.util.UUID
import java.util.concurrent.TimeUnit

/**
 * Fylvo: photos taken from "+" (by the phone's camera app). They lie in the app until they are
 * uploaded and then go; one that does not arrive is kept in the phone's Download/Fylvo.
 */
object CameraPhotos {
    private const val DIR = "camera"

    private fun dir(context: Context) = File(context.filesDir, DIR)
    private fun authority(context: Context) = "${context.packageName}.fileprovider"

    /** A place for a new photo, as the camera app and the upload address it. */
    fun create(context: Context): Uri {
        val file = File(dir(context).apply { mkdirs() }, "${UUID.randomUUID()}.jpg")
        return FileProvider.getUriForFile(context, authority(context), file)
    }

    /** The photo behind [uri]; null when it is none of ours. */
    fun fileOf(context: Context, uri: Uri): File? {
        if (uri.scheme != "content" || uri.authority != authority(context)) return null
        val (path, name) = uri.pathSegments.takeIf { it.size == 2 } ?: return null
        val plain = runCatching { UUID.fromString(name.removeSuffix(".jpg")).toString() + ".jpg" }.getOrNull()
        return if (path == DIR && name == plain) File(dir(context), name) else null
    }

    /** The upload of the photo [uri] is over: it goes, when it did not arrive to the phone's downloads. */
    fun release(context: Context, uri: Uri, name: String, uploaded: Boolean) {
        val file = fileOf(context, uri) ?: return
        if (!uploaded && file.length() > 0) {
            try {
                if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                    saveToDownloads(context, name, "image/jpeg") { out -> file.inputStream().use { it.copyTo(out) } }
                } else {
                    val target = File(context.getExternalFilesDir(Environment.DIRECTORY_DOWNLOADS) ?: return, name)
                    file.copyTo(if (target.exists()) File(target.parentFile, file.name) else target)
                }
            } catch (e: Exception) {
                // Kept here and tried again at the next start.
                Log.w("FylvoCamera", "Could not keep a photo: ${e.javaClass.simpleName}")
                return
            }
            Handler(Looper.getMainLooper()).post {
                Toast.makeText(context, context.localized().getString(R.string.photo_kept), Toast.LENGTH_LONG).show()
            }
        }
        file.delete()
    }

    /** Photos no upload needs (the app was stopped while the camera was open); a day old, so none being taken. */
    fun cleanUp(context: Context, queue: UploadQueue) {
        val needed = queue.ids().flatMap { id -> queue.load(id)?.items?.map { it.uri }.orEmpty() }
            .mapNotNull { fileOf(context, Uri.parse(it))?.name }.toSet()
        dir(context).listFiles().orEmpty()
            .filter { it.name !in needed && System.currentTimeMillis() - it.lastModified() > TimeUnit.DAYS.toMillis(1) }
            .forEach { release(context, FileProvider.getUriForFile(context, authority(context), it), it.name, uploaded = false) }
    }

    fun clear(context: Context) {
        dir(context).deleteRecursively()
    }
}
