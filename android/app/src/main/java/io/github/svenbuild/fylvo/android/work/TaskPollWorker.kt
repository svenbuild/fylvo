package io.github.svenbuild.fylvo.android.work

import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.ui.files.taskTypeLabel
import io.github.svenbuild.fylvo.android.util.localized

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.ExistingWorkPolicy
import androidx.work.NetworkType
import androidx.work.OneTimeWorkRequestBuilder
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.api.TaskItem
import io.github.svenbuild.fylvo.android.data.ArchiveRepository
import io.github.svenbuild.fylvo.android.data.prefs.FylvoActions
import io.github.svenbuild.fylvo.android.util.CrUri
import java.util.concurrent.TimeUnit

/**
 * Periodically polls /workflow for the user's tasks and posts a
 * notification when a task reaches a terminal state (completed, error,
 * canceled). The first run after enabling only seeds the seen-map so
 * history doesn't flood the shade.
 */
class TaskPollWorker(context: Context, params: WorkerParameters) :
    CoroutineWorker(context, params) {

    override suspend fun doWork(): Result {
        val app = applicationContext as FylvoApp
        app.settleKept()
        val settings = app.taskNotifySettings
        if (!settings.enabledNow()) return Result.success()
        // Signed out: polling would only collect 401s.
        if (app.sessionManager.refreshTokenNow().isEmpty()) return Result.success()

        createChannel()

        val tag = app.sessionManager.sessionTag()
        val account = app.accountPrefs.accountHash()
        val seen = settings.seenNow()
        val tasks = runCatching {
            app.apiClient.service().listTasks(pageSize = 20, category = "general")
                .body()?.data?.tasks.orEmpty() +
                app.apiClient.service().listTasks(pageSize = 20, category = "downloaded")
                    .body()?.data?.tasks.orEmpty()
        }.getOrDefault(emptyList())

        val fresh = seen.isNotEmpty()
        tasks.forEach { t ->
            val previous = seen[t.id]
            if (previous == t.status) return@forEach
            settings.markSeen(t.id, t.status)
            if (fresh && t.status in TERMINAL) {
                if (!app.sessionManager.isCurrent(tag)) return Result.success()
                notify(t, account)
            }
        }
        return Result.success()
    }

    private fun notify(task: TaskItem, account: String) {
        if (!NotificationManagerCompat.from(applicationContext).areNotificationsEnabled()) return
        val texts = applicationContext.localized()
        val label = texts.getString(taskTypeLabel(task.type))
        val text = when (task.status) {
            "completed" -> texts.getString(R.string.task_completed, label)
            "canceled" -> texts.getString(R.string.task_canceled, label)
            else -> task.error?.let { texts.getString(R.string.task_failed_reason, label, it) }
                ?: texts.getString(R.string.task_failed, label)
        }
        val notification = NotificationCompat.Builder(applicationContext, CHANNEL_ID)
            .setSmallIcon(android.R.drawable.stat_sys_download_done)
            .setContentTitle(texts.getString(R.string.task_other))
            .setContentText(text)
            // Fylvo: a tap opens the folder the result is in (nothing to open: the app).
            .setContentIntent(FylvoActions.showIntent(applicationContext, ArchiveRepository.resultFolder(task) ?: CrUri.MY_PREFIX, account, task.id.hashCode()))
            .setAutoCancel(true)
            .build()
        NotificationManagerCompat.from(applicationContext)
            .notify(task.id.hashCode(), notification)
    }

    private fun createChannel() {
        val manager =
            applicationContext.getSystemService(Context.NOTIFICATION_SERVICE) as NotificationManager
        manager.createNotificationChannel(
            NotificationChannel(
                CHANNEL_ID,
                applicationContext.localized().getString(R.string.channel_task_updates),
                NotificationManager.IMPORTANCE_DEFAULT,
            )
        )
    }

    companion object {
        private const val WORK_NAME = "task_poll_periodic"
        private const val CHANNEL_ID = "task_updates"
        private val TERMINAL = setOf("completed", "error", "canceled")

        private val constraints = Constraints.Builder()
            .setRequiredNetworkType(NetworkType.CONNECTED)
            .build()

        fun apply(context: Context) {
            val wm = WorkManager.getInstance(context)
            val periodic = PeriodicWorkRequestBuilder<TaskPollWorker>(15, TimeUnit.MINUTES)
                .setConstraints(constraints)
                .build()
            wm.enqueueUniquePeriodicWork(WORK_NAME, ExistingPeriodicWorkPolicy.UPDATE, periodic)
            // Prime the seen-map immediately so enabling doesn't notify on history.
            wm.enqueueUniqueWork(
                "$WORK_NAME.once",
                ExistingWorkPolicy.REPLACE,
                OneTimeWorkRequestBuilder<TaskPollWorker>().setConstraints(constraints).build(),
            )
        }

        fun cancel(context: Context) {
            val wm = WorkManager.getInstance(context)
            wm.cancelUniqueWork(WORK_NAME)
            wm.cancelUniqueWork("$WORK_NAME.once")
        }
    }
}
