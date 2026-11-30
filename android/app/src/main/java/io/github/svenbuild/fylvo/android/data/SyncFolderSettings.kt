package io.github.svenbuild.fylvo.android.data

import android.content.Context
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
        val lastSyncAt = longPreferencesKey("last_sync_at")
        val unreadable = booleanPreferencesKey("unreadable")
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
            failed = it[Keys.failed] ?: 0,
            failedFiles = it[Keys.failedNames]?.let { text -> runCatching { json.decodeFromString(failedList, text) }.getOrNull() }.orEmpty(),
        )
    }

    suspend fun snapshotNow(): Snapshot = snapshot.first()

    /** Fylvo: the backup is still the one of [cfg] (switched on, the same folders). */
    suspend fun isStill(cfg: Snapshot): Boolean = snapshotNow().let {
        it.enabled && it.treeUri == cfg.treeUri && it.remoteFolder == cfg.remoteFolder
    }

    suspend fun setEnabled(enabled: Boolean) {
        context.syncFolderStore.edit { it[Keys.enabled] = enabled }
    }

    suspend fun setTreeUri(uri: String?) {
        context.syncFolderStore.edit { prefs ->
            if (uri == null) prefs.remove(Keys.treeUri) else prefs[Keys.treeUri] = uri
        }
    }

    suspend fun setRemoteFolder(folder: String) {
        context.syncFolderStore.edit {
            // Fylvo: what an older version uploaded lies in the folder before.
            if ((it[Keys.remoteFolder] ?: DEFAULT_FOLDER) != folder.trim()) it.remove(Keys.synced)
            it[Keys.remoteFolder] = folder.trim()
        }
    }

    suspend fun setWifiOnly(wifiOnly: Boolean) {
        context.syncFolderStore.edit { it[Keys.wifiOnly] = wifiOnly }
    }

    suspend fun syncedNow(): Set<String> =
        context.syncFolderStore.data.first()[Keys.synced] ?: emptySet()

    /** Fylvo: what the run just ended found. [finished]: it got through (not stopped by a missing connection). */
    suspend fun saveRun(finished: Boolean, unreadable: Boolean, failed: List<Failed>) {
        context.syncFolderStore.edit {
            if (finished) it[Keys.lastSyncAt] = System.currentTimeMillis()
            it[Keys.unreadable] = unreadable
            it[Keys.failed] = failed.size
            it[Keys.failedNames] = json.encodeToString(failedList, failed.take(MAX_SHOWN))
        }
    }

    private val json = Json { ignoreUnknownKeys = true }
    private val failedList = ListSerializer(Failed.serializer())

    companion object {
        const val DEFAULT_FOLDER = "${CrUri.MY_PREFIX}/Sync"
        private const val MAX_SHOWN = 30
        private const val RECORDS = "folder_backup"
    }
}
