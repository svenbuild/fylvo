package io.github.svenbuild.fylvo.android.data

import io.github.svenbuild.fylvo.android.data.prefs.FylvoActions
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.io.File

/** Fylvo: text of the editor that is not on the server yet; [fileId] is empty for a new file. */
@Serializable
data class Draft(
    val name: String,
    /** The address of the file, or of the folder a new file goes to. */
    val uri: String,
    val fileId: String = "",
    /** The version the text is based on. */
    val entity: String = "",
    val bom: Boolean = false,
    val text: String,
    val savedAt: Long = System.currentTimeMillis(),
) {
    /** The same file (or the same new file) has the same draft. */
    val key: String get() = FylvoActions.accountHash(if (fileId.isEmpty()) "new $uri/$name" else "file $fileId")
}

/**
 * Fylvo: drafts of the text editor, one file each in [dir]/<account>, so a closed or crashed app
 * loses no text. Bound to the account: they stay after an expired sign-in and go when that account
 * signs out.
 * Every step runs one after the other, in the order it was asked for.
 */
class DraftStore(private val dir: File) {
    @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
    private val turn = Dispatchers.IO.limitedParallelism(1)
    private val scope = CoroutineScope(SupervisorJob() + turn)
    private val json = Json { ignoreUnknownKeys = true }

    /** Set by the open editor: keeps what was typed last (called on the main thread). */
    @Volatile var keepOpen: (() -> Unit)? = null

    /** [account]: AccountPrefsRepository.accountHash(); nothing is kept without one. */
    fun put(account: String, draft: Draft) {
        if (account.isEmpty()) return
        scope.launch {
            runCatching {
                val folder = File(dir, account).apply { mkdirs() }
                val tmp = File(folder, draft.key + ".tmp")
                tmp.writeText(json.encodeToString(Draft.serializer(), draft))
                tmp.renameTo(File(folder, draft.key))
            }
        }
    }

    fun remove(account: String, key: String) {
        if (account.isEmpty()) return
        scope.launch { File(File(dir, account), key).delete() }
    }

    /** The drafts of [account], the newest first. */
    suspend fun list(account: String): List<Draft> = withContext(turn) {
        if (account.isEmpty()) emptyList()
        else File(dir, account).listFiles().orEmpty().filter { !it.name.endsWith(".tmp") }
            .mapNotNull { f -> runCatching { json.decodeFromString(Draft.serializer(), f.readText()) }.getOrNull() }
            .sortedByDescending { it.savedAt }
    }

    suspend fun ofFile(account: String, fileId: String): Draft? =
        if (fileId.isEmpty()) null else list(account).firstOrNull { it.fileId == fileId }

    suspend fun clear(account: String) {
        if (account.isNotEmpty()) withContext(turn) { File(dir, account).deleteRecursively() }
    }
}
