package io.github.svenbuild.fylvo.android.work

import android.app.NotificationChannel
import android.app.NotificationManager
import android.content.Context
import androidx.core.app.NotificationCompat
import androidx.core.app.NotificationManagerCompat
import androidx.work.Constraints
import androidx.work.CoroutineWorker
import androidx.work.ExistingPeriodicWorkPolicy
import androidx.work.NetworkType
import androidx.work.PeriodicWorkRequestBuilder
import androidx.work.WorkManager
import androidx.work.WorkerParameters
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.InboxItem
import io.github.svenbuild.fylvo.android.data.prefs.FylvoActions
import io.github.svenbuild.fylvo.android.util.localized
import kotlinx.coroutines.flow.first
import java.util.concurrent.TimeUnit

/** Fylvo: says when somebody shares a folder or uploads through a link; a tap opens the folder. */
class InboxWorker(context: Context, params: WorkerParameters) : CoroutineWorker(context, params) {

    override suspend fun doWork(): Result {
        val app = applicationContext as FylvoApp
        app.settleKept()
        if (!app.inbox.enabled.first() || !NotificationManagerCompat.from(app).areNotificationsEnabled()) return Result.success()
        // Signed out: polling would only collect 401s.
        if (app.sessionManager.refreshTokenNow().isEmpty()) return Result.success()
        check(app)
        return Result.success()
    }

    companion object {
        private const val WORK_NAME = "inbox_periodic"
        private const val CHANNEL_ID = "inbox"

        /** Asks for news and says what is new, also when the app itself asked: what it read is not told again. */
        suspend fun check(app: FylvoApp, ifOlderThanMs: Long = 0) {
            val tag = app.sessionManager.sessionTag()
            val fresh = app.inbox.check(ifOlderThanMs)
            val notifications = NotificationManagerCompat.from(app)
            if (fresh.isEmpty() || !app.inbox.enabled.first() || !notifications.areNotificationsEnabled()) return
            val unread = app.inbox.unread.first()
            val account = app.accountPrefs.accountHash()
            val texts = app.localized()
            notifications.createNotificationChannel(
                NotificationChannel(CHANNEL_ID, texts.getString(R.string.channel_inbox), NotificationManager.IMPORTANCE_DEFAULT),
            )
            fresh.forEach { new ->
                // With what was not looked at before ("5 files", not "2 files").
                val item = unread.firstOrNull { it.kind == new.kind && it.id == new.id } ?: new
                if (!app.sessionManager.isCurrent(tag)) return
                @Suppress("MissingPermission")
                notifications.notify(
                    item.notificationId,
                    NotificationCompat.Builder(app, CHANNEL_ID)
                        .setSmallIcon(android.R.drawable.stat_notify_more)
                        .setContentTitle(item.name)
                        .setContentText(item.text(texts))
                        .setContentIntent(FylvoActions.showIntent(app, item.uri, account, item.notificationId))
                        .setAutoCancel(true)
                        .build(),
                )
            }
        }

        fun apply(context: Context) {
            WorkManager.getInstance(context).enqueueUniquePeriodicWork(
                WORK_NAME,
                ExistingPeriodicWorkPolicy.KEEP,
                PeriodicWorkRequestBuilder<InboxWorker>(15, TimeUnit.MINUTES)
                    .setConstraints(Constraints.Builder().setRequiredNetworkType(NetworkType.CONNECTED).build())
                    .build(),
            )
        }

        fun cancel(context: Context) {
            WorkManager.getInstance(context).cancelUniqueWork(WORK_NAME)
        }
    }
}

/** "Anna shared this folder with you", "3 new files from Anna". */
fun InboxItem.text(context: Context): String = when {
    kind != InboxItem.UPLOAD && who.isEmpty() -> context.getString(R.string.inbox_shared)
    kind != InboxItem.UPLOAD -> context.getString(R.string.inbox_shared_by, who)
    who.isEmpty() -> context.resources.getQuantityString(R.plurals.inbox_uploaded, count, count)
    else -> context.resources.getQuantityString(R.plurals.inbox_uploaded_by, count, count, who)
}
