package io.github.svenbuild.fylvo.android.data

import android.content.Context
import androidx.datastore.preferences.core.MutablePreferences
import androidx.datastore.preferences.core.Preferences
import androidx.datastore.preferences.core.booleanPreferencesKey
import androidx.datastore.preferences.core.edit
import androidx.datastore.preferences.core.intPreferencesKey
import androidx.datastore.preferences.core.longPreferencesKey
import androidx.datastore.preferences.core.stringPreferencesKey
import androidx.datastore.preferences.core.stringSetPreferencesKey
import androidx.datastore.preferences.preferencesDataStore
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.Flow
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.flow.map
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.builtins.ListSerializer
import kotlinx.serialization.builtins.serializer
import kotlinx.serialization.json.Json
import io.github.svenbuild.fylvo.android.data.prefs.FylvoActions
import io.github.svenbuild.fylvo.android.util.CrUri
import java.io.File

private val Context.syncFolderStore by preferencesDataStore(name = "sync_folder")

/**
 * Local sync folder preferences: a user-picked SAF tree backed up
 * (upload-only) into a remote Cloudreve folder by SyncFolderWorker.
 * Fylvo: what is known about each file is in [BackupRecords]; `synced` holds the
 * "<document uri>|<lastModified>|<size>" signatures of app versions before 1.8.
 */
class SyncFolderSettings(private val context: Context) {

    /** Fylvo: drops everything; used on sign-out. */
    suspend fun clear() {
        context.syncFolderStore.edit { it.clear() }
        withContext(Dispatchers.IO) {
            context.filesDir.listFiles { f -> f.name.startsWith(RECORDS) }.orEmpty().forEach { it.delete() }
        }
    }

    /**
     * Fylvo: what is known about the backup into [remoteFolder] (another folder starts afresh); read by
     * the one run that is allowed at a time.
     */
    internal fun records(remoteFolder: String) =
        BackupRecords(File(context.filesDir, "$RECORDS-${FylvoActions.accountHash(remoteFolder)}.jsonl"))

    private object Keys {
        val enabled = booleanPreferencesKey("enabled")
        val treeUri = stringPreferencesKey("tree_uri")
        val remoteFolder = stringPreferencesKey("remote_folder")
        val wifiOnly = booleanPreferencesKey("wifi_only")
        val synced = stringSetPreferencesKey("synced")
        /** Not "last_sync_at": up to 1.8.2 that also stood for runs that left something out. */
        val lastSyncAt = longPreferencesKey("last_complete_at")
        val unreadable = booleanPreferencesKey("unreadable")
        val unreadableFolders = stringPreferencesKey("unreadable_folders")
        val waiting = intPreferencesKey("waiting")
        val failed = intPreferencesKey("failed")
        val failedNames = stringPreferencesKey("failed_names")
    }

    /** Fylvo: a file that could not be backed up, with the server's code (0: it could not be read or sent). */
    @Serializable
    data class Failed(val name: String, val code: Int)

    data class Snapshot(
        val enabled: Boolean = false,
        val treeUri: String? = null,
        val remoteFolder: String = DEFAULT_FOLDER,
        val wifiOnly: Boolean = true,
        val lastSyncAt: Long = 0L,
        /** Fylvo: the phone folder could not be read in the last run. */
        val unreadable: Boolean = false,
        /** Fylvo: the folders of which something may be missing. */
        val unreadableFolders: List<String> = emptyList(),
        /** Fylvo: how many files are left for the next runs. */
        val waiting: Int = 0,
        /** Fylvo: how many files could not be backed up, and the first of them. */
        val failed: Int = 0,
        val failedFiles: List<Failed> = emptyList(),
    )

    val snapshot: Flow<Snapshot> = context.syncFolderStore.data.map {
        Snapshot(
            enabled = it[Keys.enabled] ?: false,
            treeUri = it[Keys.treeUri],
            remoteFolder = it[Keys.remoteFolder] ?: DEFAULT_FOLDER,
            wifiOnly = it[Keys.wifiOnly] ?: true,
            lastSyncAt = it[Keys.lastSyncAt] ?: 0L,
            unreadable = it[Keys.unreadable] ?: false,
            unreadableFolders = it[Keys.unreadableFolders]?.let { text -> runCatching { json.decodeFromString(folderList, text) }.getOrNull() }.orEmpty(),
            waiting = it[Keys.waiting] ?: 0,
            failed = it[Keys.failed] ?: 0,
            failedFiles = it[Keys.failedNames]?.let { text -> runCatching { json.decodeFromString(failedList, text) }.getOrNull() }.orEmpty(),
        )
    }

    suspend fun snapshotNow(): Snapshot = snapshot.first()

    /** Fylvo: the backup is still the one of [cfg] (switched on, the same folders). */
    suspend fun isStill(cfg: Snapshot): Boolean = context.syncFolderStore.data.first().isOf(cfg)

    private fun Preferences.isOf(cfg: Snapshot) =
        this[Keys.enabled] == true && this[Keys.treeUri] == cfg.treeUri && (this[Keys.remoteFolder] ?: DEFAULT_FOLDER) == cfg.remoteFolder

    suspend fun setEnabled(enabled: Boolean) {
        context.syncFolderStore.edit { it[Keys.enabled] = enabled }
    }

    suspend fun setTreeUri(uri: String?) {
        context.syncFolderStore.edit { prefs ->
            if (prefs[Keys.treeUri] != uri) prefs.forgetRuns()
            if (uri == null) prefs.remove(Keys.treeUri) else prefs[Keys.treeUri] = uri
        }
    }

    suspend fun setRemoteFolder(folder: String) {
        context.syncFolderStore.edit {
            // Fylvo: what an older version uploaded lies in the folder before.
            if ((it[Keys.remoteFolder] ?: DEFAULT_FOLDER) != folder.trim()) {
                it.remove(Keys.synced)
                it.forgetRuns()
            }
            it[Keys.remoteFolder] = folder.trim()
        }
    }

    /** Fylvo: they were about other folders. */
    private fun MutablePreferences.forgetRuns() =
        listOf(Keys.lastSyncAt, Keys.unreadable, Keys.unreadableFolders, Keys.waiting, Keys.failed, Keys.failedNames).forEach { remove(it) }

    suspend fun setWifiOnly(wifiOnly: Boolean) {
        context.syncFolderStore.edit { it[Keys.wifiOnly] = wifiOnly }
    }

    suspend fun syncedNow(): Set<String> =
        context.syncFolderStore.data.first()[Keys.synced] ?: emptySet()

    /** Fylvo: the picked folder could not be read; what is known from the runs before stays. */
    suspend fun savePickedUnreadable(cfg: Snapshot) {
        context.syncFolderStore.edit { if (it.isOf(cfg)) it[Keys.unreadable] = true }
    }

    /** Fylvo: what the run for [cfg] that just ended found. [finished]: everything was read and is on the server, except [failed]. */
    suspend fun saveRun(cfg: Snapshot, finished: Boolean, unreadableFolders: List<String>, waiting: Int, failed: List<Failed>) {
        context.syncFolderStore.edit {
            if (!it.isOf(cfg)) return@edit
            if (finished) it[Keys.lastSyncAt] = System.currentTimeMillis()
            it[Keys.unreadable] = false
            it[Keys.unreadableFolders] = json.encodeToString(folderList, unreadableFolders.take(MAX_FOLDERS))
            it[Keys.waiting] = waiting
            it[Keys.failed] = failed.size
            it[Keys.failedNames] = json.encodeToString(failedList, failed.take(MAX_SHOWN))
        }
    }

    private val json = Json { ignoreUnknownKeys = true }
    private val failedList = ListSerializer(Failed.serializer())
    private val folderList = ListSerializer(String.serializer())

    companion object {
        const val DEFAULT_FOLDER = "${CrUri.MY_PREFIX}/Sync"
        private const val MAX_SHOWN = 30
        internal const val MAX_FOLDERS = 1000
        private const val RECORDS = "folder_backup"
    }
}
