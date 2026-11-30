package io.github.svenbuild.fylvo.android.data

import android.content.Context
import androidx.core.app.NotificationManagerCompat
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.InboxItem
import io.github.svenbuild.fylvo.android.util.CrUri
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.json.Json

private val Context.inboxStore by preferencesDataStore(name = "inbox")

/**
 * Fylvo: folders others shared with the account and files that came in through its upload links
 * (`fylvo/inbox`). Kept for the account until it looked at them; gone at sign-out.
 */
class Inbox(private val context: Context, private val api: ApiClient, private val session: SessionManager) {
    private val enabledKey = booleanPreferencesKey("enabled")
    private val sinceKey = stringPreferencesKey("since")
    private val itemsKey = stringPreferencesKey("items")
    private val json = Json { ignoreUnknownKeys = true }
    private val list = ListSerializer(InboxItem.serializer())
    private val lock = Mutex()
    @Volatile private var checkedAt = 0L

    /** Notifications; what is new is marked in the app in any case. */
    val enabled: Flow<Boolean> = context.inboxStore.data.map { it[enabledKey] ?: true }
    suspend fun setEnabled(on: Boolean) {
        context.inboxStore.edit { it[enabledKey] = on }
    }

    /** What was not looked at yet, the newest first. */
    val unread: Flow<List<InboxItem>> = context.inboxStore.data.map { decode(it[itemsKey]) }

    private fun decode(text: String?): List<InboxItem> =
        text?.let { runCatching { json.decodeFromString(list, it) }.getOrNull() }.orEmpty()

    /** Asks the server, unless that was done less than [ifOlderThanMs] ago; what is new since the last time. */
    suspend fun check(ifOlderThanMs: Long = 0): List<InboxItem> = lock.withLock {
        if (System.currentTimeMillis() - checkedAt < ifOlderThanMs) return emptyList()
        val tag = session.sessionTag()
        val since = context.inboxStore.data.first()[sinceKey]
        // An older server does not have it, and no connection: nothing new.
        val answer = runCatching { api.service().inbox(since, tag).unwrap() }.getOrNull() ?: return emptyList()
        var fresh = emptyList<InboxItem>()
        context.inboxStore.edit {
            // Signed out meanwhile: nothing of it lands.
            if (!session.isCurrent(tag) || answer.now.isEmpty()) return@edit
            val known = decode(it[itemsKey])
            fresh = answer.items.filter { new -> known.none { old -> old.kind == new.kind && old.id == new.id && old.at == new.at } }
            it[sinceKey] = answer.now
            it[itemsKey] = json.encodeToString(list, merged(known, fresh))
        }
        checkedAt = System.currentTimeMillis()
        fresh
    }

    /** The folder [uri] was opened, or its line put away. */
    suspend fun seen(uri: String) {
        val place = CrUri.canonical(uri)
        fun here(item: InboxItem) = CrUri.canonical(item.uri) == place
        val gone = unread.first().filter(::here)
        if (gone.isEmpty()) return
        context.inboxStore.edit { it[itemsKey] = json.encodeToString(list, decode(it[itemsKey]).filterNot(::here)) }
        gone.forEach { NotificationManagerCompat.from(context).cancel(it.notificationId) }
    }

    suspend fun clear() {
        context.inboxStore.edit { it.clear() }
        checkedAt = 0
    }

    companion object {
        private const val MAX_ITEMS = 50

        /** One line for each folder: the newer uploads into it are added to those not looked at yet. */
        internal fun merged(known: List<InboxItem>, fresh: List<InboxItem>): List<InboxItem> {
            val added = fresh.map { new ->
                val old = known.firstOrNull { it.kind == new.kind && it.id == new.id }
                if (old == null || new.kind != InboxItem.UPLOAD) new
                else new.copy(count = old.count + new.count, who = new.who.takeIf { it == old.who }.orEmpty())
            }
            return (added + known.filter { old -> fresh.none { it.kind == old.kind && it.id == old.id } }).take(MAX_ITEMS)
        }
    }
}
