package io.github.svenbuild.fylvo.android.work

import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.util.localized

import android.app.NotificationChannel
import android.app.NotificationManager
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.content.pm.ServiceInfo
import android.net.Uri
import android.os.Build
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
        val files = try {
            walk(treeUri)
        } catch (e: CancellationException) {
            throw e
        } catch (_: Exception) {
            if (!stillWanted()) return Result.success()
            settings.saveRun(finished = false, unreadable = true, failed = cfg.failedFiles)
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
        val finished = backup.run(pending, MAX_PER_RUN) { i, file ->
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
        settings.saveRun(finished, unreadable = false, failed = failed)
        if (failed.size > cfg.failed) {
            notifyProblem(applicationContext.localized().resources.getQuantityString(R.plurals.backup_failed, failed.size, failed.size))
        }
        return Result.success()
    }

    /** Flattens the tree into uploadable file entries with relative dirs; fails when the folder cannot be read. */
    private fun walk(treeUri: Uri): List<PhoneFile> {
        val root = DocumentFile.fromTreeUri(applicationContext, treeUri)
        if (root == null || !root.isDirectory || !root.canRead()) throw java.io.IOException("folder not readable")
        val out = mutableListOf<PhoneFile>()
        val stack = ArrayDeque<Pair<DocumentFile, String>>()
        stack.add(root to "")
        while (stack.isNotEmpty()) {
            val (dir, rel) = stack.removeLast()
            dir.listFiles().forEach { child ->
                val name = child.name ?: return@forEach
                when {
                    child.isDirectory -> stack.add(child to if (rel.isEmpty()) name else "$rel/$name")
                    child.isFile -> out.add(PhoneFile(child.uri.toString(), name, rel, child.lastModified(), child.length()))
                }
            }
        }
        return out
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
