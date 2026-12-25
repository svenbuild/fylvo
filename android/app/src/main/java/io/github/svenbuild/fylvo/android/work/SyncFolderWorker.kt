package io.github.svenbuild.fylvo.android.work

import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.util.localized

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.database.Cursor
import android.net.Uri
import android.os.Build
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import android.util.Log
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.documentfile.provider.DocumentFile
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.ForegroundInfo
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import androidx.work.workDataOf
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.MainActivity
import io.github.svenbuild.fylvo.android.data.FolderBackup
import io.github.svenbuild.fylvo.android.data.PhoneFile
import io.github.svenbuild.fylvo.android.data.RepoBackupServer
import io.github.svenbuild.fylvo.android.data.SyncFolderSettings
import java.io.File
import java.io.FileOutputStream
import java.util.concurrent.TimeUnit

/**
 * Periodically backs up a user-picked SAF directory tree into a remote
 * Cloudreve folder (upload-only: remote files are never deleted).
 * Fylvo: what is uploaded and how is decided in [FolderBackup].
 */
class SyncFolderWorker(context: Context, params: WorkerParameters) :
    CoroutineWorker(context, params) {

    // Two runs at once would upload the same files.
    override suspend fun doWork(): Result = running.withLock { backUp() }

    private suspend fun backUp(): Result {
        val app = applicationContext as FylvoApp
        val tag = app.sessionManager.sessionTag()
        app.settleKept()
        val settings = app.syncFolderSettings
        val cfg = settings.snapshotNow()
        val treeUri = cfg.treeUri?.let { Uri.parse(it) }
        if (!cfg.enabled || treeUri == null) return Result.success()
        // Signed out: scanning and staging would only fail on 401s.
        if (app.sessionManager.refreshTokenNow().isEmpty()) return Result.success()

        suspend fun stillWanted() = app.sessionManager.isCurrent(tag) && settings.isStill(cfg)

        createChannel()
        val (files, folders) = try {
            walkFolder(applicationContext, treeUri)
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            if (!stillWanted()) return Result.success()
            settings.savePickedUnreadable(cfg)
            if (!cfg.unreadable) notifyProblem(applicationContext.localized().getString(R.string.backup_unreadable))
            return Result.success()
        }
        File(applicationContext.cacheDir, STAGING).deleteRecursively()
        val backup = FolderBackup(
            server = RepoBackupServer(app.fileRepository, tag),
            records = settings.records(cfg.remoteFolder),
            remoteFolder = cfg.remoteFolder,
            uploadedBefore = settings.syncedNow(),
            stage = ::stageToCache,
            stillWanted = { stillWanted() && app.sessionManager.refreshTokenNow().isNotEmpty() },
        )
        // Resolve the pending set first so progress can say "x of y".
        val pending = backup.pending(files, all = inputData.getBoolean(KEY_ALL, false))
        var lastForeground = 0L
        val gotThrough = backup.run(pending, MAX_PER_RUN) { i, file ->
            setProgress(BackgroundSync.progress(BackgroundSync.Kind.FOLDER, file.name, i, pending.size))
            // Notification updates are throttled; setProgress above stays per-file.
            val now = System.currentTimeMillis()
            if (now - lastForeground >= FOREGROUND_INTERVAL_MS) {
                lastForeground = now
                // Not allowed from the background on every phone; the backup goes on without it.
                runCatching { setForeground(progressInfo(file.name, i, pending.size)) }
            }
        }
        if (!stillWanted()) return Result.success()
        val failed = backup.failed(files).map { (file, code) -> SyncFolderSettings.Failed(file.name, code) }
        val waiting = backup.waiting(files)
        settings.saveRun(cfg, gotThrough && folders.isEmpty() && waiting == 0, folders, waiting, failed)
        val texts = applicationContext.localized()
        val problems = listOfNotNull(
            unreadableText(texts, folders).takeIf { folders.take(SyncFolderSettings.MAX_FOLDERS).any { it !in cfg.unreadableFolders } },
            texts.resources.getQuantityString(R.plurals.backup_failed, failed.size, failed.size).takeIf { failed.size > cfg.failed },
        )
        if (problems.isNotEmpty()) notifyProblem(problems.joinToString("\n"))
        else if (cfg.unreadable || (folders.isEmpty() && failed.isEmpty())) NotificationManagerCompat.from(applicationContext).cancel(PROBLEM_ID)
        return Result.success()
    }

    private suspend fun stageToCache(file: PhoneFile): File = withContext(Dispatchers.IO) {
        val dir = File(applicationContext.cacheDir, STAGING).apply { mkdirs() }
        val tmp = File.createTempFile("backup", null, dir)
        try {
            applicationContext.contentResolver.openInputStream(Uri.parse(file.uri))!!.use { input ->
                FileOutputStream(tmp).use { input.copyTo(it) }
            }
            tmp
        } catch (e: Throwable) {
            tmp.delete()
            throw e
        }
    }

    /** Fylvo: something the person should know; a tap opens the app. */
    private fun notifyProblem(text: String) {
        val notifications = NotificationManagerCompat.from(applicationContext)
        if (!notifications.areNotificationsEnabled()) return
        val open = PendingIntent.getActivity(
            applicationContext, PROBLEM_ID, Intent(applicationContext, MainActivity::class.java), PendingIntent.FLAG_IMMUTABLE,
        )
        @Suppress("MissingPermission")
        notifications.notify(
            PROBLEM_ID,
            NotificationCompat.Builder(applicationContext, CHANNEL_ID)
                .setSmallIcon(android.R.drawable.stat_notify_error)
                .setContentTitle(applicationContext.localized().getString(R.string.mirror_local_folder))
                .setContentText(text)
                .setStyle(NotificationCompat.BigTextStyle().bigText(text))
                .setContentIntent(open)
                .setAutoCancel(true)
                .build(),
        )
    }

    private fun progressInfo(text: String, index: Int, total: Int): ForegroundInfo {
        val texts = applicationContext.localized()
        val notification = NotificationCompat.Builder(applicationContext, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_upload)
            .setContentTitle(texts.getString(R.string.syncing_folder))
            .setContentText(texts.getString(R.string.background_progress, text, index + 1, total))
            .setOngoing(true)
            .build()
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
            ForegroundInfo(NOTIF_ID, notification, ServiceInfo.FOREGROUND_SERVICE_TYPE_DATA_SYNC)
        } else {
            ForegroundInfo(NOTIF_ID, notification)
        }
    }

    private fun createChannel() {
        val manager =
            applicationContext.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.createNotificationChannel(
            NotificationChannel(CHANNEL_ID, applicationContext.localized().getString(R.string.folder_sync), NotificationManager.IMPORTANCE_LOW)
        )
    }

    companion object {
        private const val WORK_NAME = "sync_folder_periodic"
        private const val WORK_ONCE = "sync_folder_once"
        private const val CHANNEL_ID = "sync_folder"
        private const val NOTIF_ID = 44
        private const val PROBLEM_ID = 45
        private const val STAGING = "sync_staging"
        /** Fylvo: also the files that failed a short while ago. */
        private const val KEY_ALL = "all"
        private val running = Mutex()
        private const val MAX_PER_RUN = 100
        private const val FOREGROUND_INTERVAL_MS = 500L

        private fun constraints(wifiOnly: Boolean): Constraints =
            Constraints.Builder()
                .setRequiredNetworkType(
                    if (wifiOnly) NetworkType.UNMETERED else NetworkType.CONNECTED
                )
                .setRequiresBatteryNotLow(true)
                .build()

        fun apply(context: Context, wifiOnly: Boolean) {
            val wm = WorkManager.getInstance(context)
            val periodic = PeriodicWorkRequestBuilder<SyncFolderWorker>(15, TimeUnit.MINUTES)
                .addTag(BackgroundSync.TAG)
                .setConstraints(constraints(wifiOnly))
                .build()
            wm.enqueueUniquePeriodicWork(WORK_NAME, ExistingPeriodicWorkPolicy.UPDATE, periodic)
            wm.enqueueUniqueWork(
                WORK_ONCE,
                ExistingWorkPolicy.REPLACE,
                OneTimeWorkRequestBuilder<SyncFolderWorker>()
                .addTag(BackgroundSync.TAG)
                    .setConstraints(constraints(wifiOnly))
                    .build(),
            )
        }

        /** Fylvo: after another target was picked: a run into the old one ends. */
        fun restart(context: Context, wifiOnly: Boolean) {
            cancel(context)
            apply(context, wifiOnly)
        }

        fun cancel(context: Context) {
            val wm = WorkManager.getInstance(context)
            wm.cancelUniqueWork(WORK_NAME)
            wm.cancelUniqueWork(WORK_ONCE)
        }

        fun syncNow(context: Context, wifiOnly: Boolean) {
            WorkManager.getInstance(context).enqueueUniqueWork(
                WORK_ONCE,
                ExistingWorkPolicy.REPLACE,
                OneTimeWorkRequestBuilder<SyncFolderWorker>()
                .addTag(BackgroundSync.TAG)
                    .setInputData(workDataOf(KEY_ALL to true))
                    .setConstraints(constraints(wifiOnly))
                    .build(),
            )
        }
    }
}

/** Fylvo: which folders below the picked one could not be read (the first of them by name). */
internal fun unreadableText(texts: Context, folders: List<String>): String {
    val names = folders.take(3).joinToString(", ") + if (folders.size > 3) ", …" else ""
    return texts.resources.getQuantityString(R.plurals.backup_folders_unreadable, folders.size, folders.size, names)
}

private const val LOG_TAG = "SyncFolderWorker"

private val ID_ONLY = arrayOf(Document.COLUMN_DOCUMENT_ID)
private val COLUMNS = ID_ONLY + arrayOf(
    Document.COLUMN_DISPLAY_NAME, Document.COLUMN_MIME_TYPE, Document.COLUMN_LAST_MODIFIED, Document.COLUMN_SIZE,
)

/** A folder of the walk; [path] is its place below the picked one, [parent] the folder it was found in. */
private class Folder(val uri: Uri, val path: String, val parent: Folder?) {
    fun below(name: String) = if (path.isEmpty()) name else "$path/$name"
    fun isInside(folder: Uri) = generateSequence(this) { it.parent }.any { it.uri == folder }
}

/** What a walk found; [incomplete]: the folders of which something may be missing. */
internal data class Walk(val files: List<PhoneFile>, val incomplete: List<String>)

/** How the listing of a folder ended: whole, something in it left out, or refused or broken off. */
private enum class Listing { WHOLE, PARTS_MISSING, FAILED }

/**
 * Flattens the tree into uploadable file entries with relative dirs; fails when the folder cannot be read.
 * One query for each folder: DocumentFile asks the system five more times for every file. It is still asked for what
 * a listing leaves out, as the address, date and size are the file's signature: another one uploads the file again.
 */
internal suspend fun walkFolder(context: Context, treeUri: Uri): Walk {
    val root = DocumentFile.fromTreeUri(context, treeUri)
    if (root == null || !root.isDirectory || !root.canRead()) throw java.io.IOException("folder not readable")
    val out = mutableListOf<PhoneFile>()
    val incomplete = sortedSetOf<String>()
    val stack = ArrayDeque(listOf(Folder(root.uri, "", null)))
    while (stack.isNotEmpty()) {
        val folder = stack.removeLast()
        val files = out.size
        val folders = stack.size
        // Refused or broken off: read once more by the ids alone. What that gives counts, as with DocumentFile.
        var listing = readFolder(context, folder, COLUMNS, out, stack)
        if (listing == Listing.FAILED) {
            out.subList(files, out.size).clear()
            stack.subList(folders, stack.size).clear()
            listing = readFolder(context, folder, ID_ONLY, out, stack)
        }
        when {
            listing == Listing.WHOLE -> {}
            folder.parent != null -> if (listing != Listing.FAILED || !isGone(context, folder)) incomplete += folder.path
            listing == Listing.FAILED && out.isEmpty() && stack.isEmpty() -> throw java.io.IOException("folder not readable")
            else -> incomplete += root.name ?: "/"
        }
    }
    return Walk(out, incomplete.toList())
}

/**
 * Whether a listing says of itself that nothing is missing. One that is still loading counts when it has something:
 * some storages in the cloud say that at every question.
 */
private fun Cursor.tellsAll(): Boolean =
    extras?.getString(DocumentsContract.EXTRA_ERROR) == null && !(count == 0 && extras?.getBoolean(DocumentsContract.EXTRA_LOADING) == true)

/** Whether [folder] was deleted since the walk found it: a folder above it can be read and no longer has the one below. */
private fun isGone(context: Context, folder: Folder): Boolean {
    val parent = folder.parent ?: return false
    val ids = idsIn(context, parent.uri) ?: return isGone(context, parent)
    return DocumentsContract.getDocumentId(folder.uri) !in ids
}

/** The ids of everything in a folder; null when that is not certain. */
private fun idsIn(context: Context, folder: Uri): List<String>? = try {
    val children = DocumentsContract.buildChildDocumentsUriUsingTree(folder, DocumentsContract.getDocumentId(folder))
    context.contentResolver.query(children, ID_ONLY, null, null, null)?.use { c ->
        val id = c.getColumnIndexOrThrow(Document.COLUMN_DOCUMENT_ID)
        generateSequence { if (c.moveToNext()) c.getString(id)!! else null }.toList().takeIf { it.size == c.count && c.tellsAll() }
    }
} catch (_: Exception) {
    null
}

/** Adds what is in [folder] to [files] and [folders]. */
private suspend fun readFolder(
    context: Context, folder: Folder, columns: Array<String>, files: MutableList<PhoneFile>, folders: MutableList<Folder>,
): Listing {
    val job = currentCoroutineContext()
    job.ensureActive()
    try {
        val children = DocumentsContract.buildChildDocumentsUriUsingTree(folder.uri, DocumentsContract.getDocumentId(folder.uri))
        context.contentResolver.query(children, columns, null, null, null)?.use { c ->
            val (id, name, type, modified, size) = COLUMNS.map { c.getColumnIndex(it) }
            if (id < 0) return Listing.FAILED
            var whole = c.tellsAll()
            var rows = 0
            while (c.moveToNext()) {
                job.ensureActive()
                rows++
                // Without its id a row could be a whole folder: only the reading by ids may leave it out.
                val childId = c.value(id) { getString(it) } ?: if (columns === ID_ONLY) { whole = false; continue } else return Listing.FAILED
                val uri = DocumentsContract.buildDocumentUriUsingTree(folder.uri, childId)
                val single by lazy { DocumentFile.fromSingleUri(context, uri)!! }
                val childName = c.value(name) { getString(it) } ?: single.name
                if (childName == null) { whole = false; continue }
                val childType = c.value(type) { getString(it) }
                if (childType?.equals(Document.MIME_TYPE_DIR) ?: single.isDirectory) {
                    // A provider with a folder inside itself would never end.
                    if (!folder.isInside(uri)) folders.add(Folder(uri, folder.below(childName), folder))
                } else if (childType?.isNotEmpty() ?: single.isFile) {
                    files.add(
                        PhoneFile(
                            uri.toString(), childName, folder.path,
                            c.value(modified) { getLong(it) } ?: single.lastModified(),
                            c.value(size) { getLong(it) } ?: single.length(),
                        ),
                    )
                } else whole = false
            }
            return if (rows < c.count) Listing.FAILED else if (whole) Listing.WHOLE else Listing.PARTS_MISSING
        }
    } catch (e: CancellationException) {
        throw e
    } catch (e: Exception) {
        Log.w(LOG_TAG, "Cannot read a folder with ${columns.size} columns: ${e.javaClass.simpleName}")
    }
    return Listing.FAILED
}

/** One value of the row; null when it is missing or cannot be read. */
private fun <T> Cursor.value(column: Int, read: Cursor.(Int) -> T): T? = try {
    if (column < 0 || isNull(column)) null else read(column)
} catch (e: CancellationException) {
    throw e
} catch (_: Exception) {
    null
}
