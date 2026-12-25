package io.github.svenbuild.fylvo.android.data

import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.SessionTag
import io.github.svenbuild.fylvo.android.data.offline.EditServer
import io.github.svenbuild.fylvo.android.data.offline.GONE_CODES
import io.github.svenbuild.fylvo.android.data.offline.NO_ACCESS_CODES
import io.github.svenbuild.fylvo.android.data.offline.RepoEditServer
import io.github.svenbuild.fylvo.android.data.offline.isCurrentVersion
import io.github.svenbuild.fylvo.android.data.offline.isNameTaken
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.work.UploadWorker
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.currentCoroutineContext
import kotlinx.coroutines.ensureActive
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json
import java.io.File
import java.io.IOException
import java.io.InputStream

/** Fylvo: a file of the backed up phone folder as it is now; [dir] is its folder below it ("" = directly in it). */
internal data class PhoneFile(val uri: String, val name: String, val dir: String, val modified: Long, val size: Long) {
    val signature: String get() = "$uri|$modified|$size"
}

/** Fylvo: what is known about one file of the phone folder ([doc] is its address on the phone). */
@Serializable
internal data class BackupRecord(
    val doc: String,
    /** The state of the phone's file that is on the server; empty: none yet. */
    val signature: String = "",
    /** The server's file and the version this phone uploaded; empty: it was not uploaded by this phone. */
    val fileId: String = "",
    val entity: String = "",
    /** An upload whose end is not known yet: it is cleared up before anything else. */
    val session: String = "",
    val sessionUri: String = "",
    val sessionEntity: String = "",
    val sessionSignature: String = "",
    /** The last failure: of which state, when, how often in a row, the server's code (0: no clear answer). */
    val failedSignature: String = "",
    val failedAt: Long = 0,
    val tries: Int = 0,
    val code: Int = 0,
)

/**
 * Fylvo: the [BackupRecord]s in [file], one line for each change (the last one of a file counts),
 * so a folder with thousands of files is not written anew for each of them.
 */
internal class BackupRecords(private val file: File) {
    private val json = Json { ignoreUnknownKeys = true }
    private val map = LinkedHashMap<String, BackupRecord>()

    init {
        val text = if (file.exists()) file.readText() else ""
        val lines = text.lines().filter { it.isNotEmpty() }
        lines.forEach { line ->
            runCatching { json.decodeFromString(BackupRecord.serializer(), line) }.getOrNull()?.let { map[it.doc] = it }
        }
        // A line cut off by a stop of the app, or many outdated ones: written afresh.
        if (lines.size > 2 * map.size + 100 || (text.isNotEmpty() && !text.endsWith('\n'))) {
            val tmp = File(file.path + ".tmp")
            tmp.writeText(map.values.joinToString("") { lineOf(it) })
            tmp.renameTo(file)
        }
    }

    operator fun get(doc: String): BackupRecord = map[doc] ?: BackupRecord(doc)

    fun put(record: BackupRecord) {
        file.parentFile?.mkdirs()
        file.appendText(lineOf(record))
        map[record.doc] = record
    }

    private fun lineOf(record: BackupRecord) = json.encodeToString(BackupRecord.serializer(), record) + "\n"
}

/** Fylvo: what the folder backup needs from the server; a fake in the unit tests. */
internal interface BackupServer : EditServer {
    suspend fun mkdirs(uri: String)
    suspend fun namesIn(folder: String): Set<String>
    /** Whether the server's [remote] holds exactly the bytes of [local]. */
    suspend fun sameContent(remote: FileObject, local: File): Boolean
}

internal class RepoBackupServer(private val repo: FileRepository, tag: SessionTag) : RepoEditServer(repo, tag), BackupServer {
    override suspend fun mkdirs(uri: String) = repo.mkdirs(uri)
    override suspend fun namesIn(folder: String): Set<String> = repo.namesIn(folder)

    override suspend fun sameContent(remote: FileObject, local: File): Boolean = kotlinx.coroutines.withContext(kotlinx.coroutines.Dispatchers.IO) {
        val resp = repo.download(repo.downloadUrl(remote.path, entity = remote.primaryEntity))
        if (!resp.isSuccessful) {
            resp.errorBody()?.close()
            throw ApiException(resp.code(), "HTTP ${resp.code()}")
        }
        val body = resp.body() ?: throw IOException("no answer from the server")
        val job = currentCoroutineContext()
        body.byteStream().use { theirs -> local.inputStream().buffered().use { mine -> sameBytes(theirs.buffered(), mine) { job.ensureActive() } } }
    }
}

/** [goOn] is asked now and then and throws to end it. */
internal fun sameBytes(a: InputStream, b: InputStream, goOn: () -> Unit = {}): Boolean {
    var n = 0
    while (true) {
        if (n++ and 0xFFFF == 0) goOn()
        val x = a.read()
        if (x != b.read()) return false
        if (x < 0) return true
    }
}

/**
 * Fylvo: backs up one phone folder into [remoteFolder]. An edited file becomes a new version, but
 * only of the file this phone uploaded before and only while that still has the version of then;
 * everything else is kept next to what is there. Nothing on the server is ever replaced or deleted.
 * A file that fails never holds up the others.
 */
internal class FolderBackup(
    private val server: BackupServer,
    private val records: BackupRecords,
    private val remoteFolder: String,
    /** States an app version before 1.8 uploaded (it kept nothing else). */
    private val uploadedBefore: Set<String>,
    /** A copy of the phone's file that cannot change while it is sent; fails when it cannot be read. */
    private val stage: suspend (PhoneFile) -> File,
    /** Signed in as before, and the backup is still set up as it was when the run began. */
    private val stillWanted: suspend () -> Boolean,
    private val clock: () -> Long = System::currentTimeMillis,
) {
    private val madeFolders = HashSet<String>()
    /** Every file of at least this size has no room any more in this run. */
    private var tooLarge = Long.MAX_VALUE

    /** What is on the server as it is now needs nothing more. */
    private fun done(f: PhoneFile): Boolean = records[f.uri].let { it.session.isEmpty() && it.signature == f.signature } || f.signature in uploadedBefore

    /**
     * Files to back up now: new ones first, then those that failed, the one tried longest ago first.
     * One the server refused is tried again after some hours, or at once with [all] ("Back up now").
     */
    fun pending(files: List<PhoneFile>, all: Boolean): List<PhoneFile> = files.filter { f ->
        val r = records[f.uri]
        !done(f) && (all || r.failedSignature != f.signature || r.code == 0 || clock() - r.failedAt >= RETRY_MS)
    }.sortedBy { f -> records[f.uri].let { if (it.failedSignature == f.signature) it.failedAt else 0L } }

    /** Files that could not be backed up, with the server's code: refused, or failed again and again. */
    fun failed(files: List<PhoneFile>): List<Pair<PhoneFile, Int>> = files.mapNotNull { f ->
        val r = records[f.uri]
        if (!done(f) && r.failedSignature == f.signature && (r.code != 0 || r.tries >= SHOWN_TRIES)) f to r.code else null
    }

    /** How many of [files] are not on the server yet, without those that [failed] names. */
    fun waiting(files: List<PhoneFile>): Int = pending(files, all = true).size - failed(files).size

    /** Backs up [pending], at most [max] of them; false when it stopped because the server cannot be reached. */
    suspend fun run(pending: List<PhoneFile>, max: Int, onFile: suspend (index: Int, file: PhoneFile) -> Unit = { _, _ -> }): Boolean {
        var troubles = 0
        var uploaded = 0
        pending.forEachIndexed { i, file ->
            if (uploaded >= max) return true
            if (!stillWanted()) return false
            onFile(i, file)
            try {
                if (file.size >= tooLarge) throw ApiException(ApiException.CODE_QUOTA, "no room")
                backUp(file)
                uploaded++
                troubles = 0
            } catch (e: CancellationException) {
                throw e
            } catch (e: Exception) {
                val code = (e as? ApiException)?.takeIf { !it.isTransient && it.code != ApiException.CODE_LOCK_CONFLICT }?.code ?: 0
                if ((e as? ApiException)?.code == ApiException.CODE_LOGIN_REQUIRED) return false
                if (code == ApiException.CODE_QUOTA) tooLarge = minOf(tooLarge, file.size)
                val r = records[file.uri]
                // A file that grows all the time is another one in each run, but has the same trouble.
                val again = r.failedSignature == file.signature || (e is LocalFailure && r.failedSignature.isNotEmpty() && r.code == 0)
                records.put(r.copy(failedSignature = file.signature, failedAt = clock(), code = code, tries = if (again) r.tries + 1 else 1))
                // No clear answer several times in a row: the server or the network is away.
                if (code != 0 || e is LocalFailure) troubles = 0 else if (++troubles >= MAX_TROUBLES) return false
            }
        }
        return true
    }

    private suspend fun backUp(file: PhoneFile) {
        clearUp(file)
        if (done(file)) return
        val tmp = try {
            stage(file)
        } catch (e: CancellationException) {
            throw e
        } catch (e: Exception) {
            throw LocalFailure()
        }
        try {
            // Written to while it was copied: the next run takes it.
            if (file.size > 0 && tmp.length() != file.size) throw LocalFailure()
            if (!sendVersion(file, tmp)) sendNew(file, tmp)
        } finally {
            tmp.delete()
        }
    }

    /** The end of an upload that was cut off: it arrived, or its session is cancelled. */
    private suspend fun clearUp(file: PhoneFile) {
        val r = records[file.uri]
        if (r.session.isEmpty()) return
        val code = server.cancel(r.session, r.sessionUri) ?: throw IOException("no answer")
        if (code == ApiException.CODE_LOCK_CONFLICT || code in 500..599 || code >= 50000 || code == ApiException.CODE_LOGIN_REQUIRED || code == 429) {
            throw IOException("no clear answer")
        }
        confirm(r)
    }

    /** Whether the upload noted in [r] is the server's current version decides what it counts as. */
    private suspend fun confirm(r: BackupRecord) {
        val found = lookup(r.sessionUri)
        val arrived = found != null && isCurrentVersion(found, r.sessionEntity)
        val cleared = r.copy(session = "", sessionUri = "", sessionEntity = "", sessionSignature = "")
        records.put(
            if (arrived) cleared.copy(signature = r.sessionSignature, fileId = found!!.id, entity = r.sessionEntity, failedSignature = "", tries = 0, code = 0)
            else cleared,
        )
    }

    private suspend fun lookup(uri: String): FileObject? = try {
        server.lookup(uri)
    } catch (e: ApiException) {
        if (e.code in GONE_CODES) null else throw e
    }

    /** As a new version of the file this phone uploaded, wherever it is now; false when that one changed or is gone. */
    private suspend fun sendVersion(file: PhoneFile, tmp: File): Boolean {
        val r = records[file.uri]
        if (r.fileId.isEmpty() || r.entity.isEmpty()) return false
        val found = try {
            server.lookupById(r.fileId)
        } catch (e: ApiException) {
            if (e.code in NO_ACCESS_CODES) null else throw e
        } ?: return false
        val mine = !found.isFolder && found.owned == true && !found.isUploading && found.path.startsWith(CrUri.MY_PREFIX + "/")
        if (!mine || found.primaryEntity != r.entity) return false
        return try {
            send(file, tmp, CrUri.parent(found.path), CrUri.fileName(found.path), previous = r.entity, fileId = r.fileId)
            true
        } catch (e: ApiException) {
            // Changed or gone in this very moment.
            if (e.code in STALE_CODES || e.code in GONE_CODES) false else throw e
        }
    }

    private suspend fun sendNew(file: PhoneFile, tmp: File) {
        val folder = if (file.dir.isEmpty()) remoteFolder else CrUri.join(remoteFolder, file.dir)
        if (folder !in madeFolders) {
            server.mkdirs(folder)
            madeFolders += folder
        }
        val there = lookup(CrUri.join(folder, file.name))
        if (there == null) {
            try {
                return send(file, tmp, folder, file.name, previous = "")
            } catch (e: ApiException) {
                if (!isNameTaken(e.code)) throw e
            }
        } else if (!there.isFolder && !there.isUploading && there.size == tmp.length() && server.sameContent(there, tmp)) {
            // The same file is there already. Not uploaded by this phone as far as known: an edit is kept next to it.
            records.put(records[file.uri].copy(signature = file.signature, fileId = "", entity = "", failedSignature = "", tries = 0, code = 0))
            return
        }
        send(file, tmp, folder, UploadWorker.uniqueName(file.name, server.namesIn(folder) + file.name), previous = "")
    }

    private suspend fun send(file: PhoneFile, tmp: File, folder: String, name: String, previous: String, fileId: String = "") {
        if (!stillWanted()) throw IOException("Session ended or another backup")
        server.upload(tmp, folder, name, file.modified, previous, fileId) { session, uri, entity ->
            records.put(records[file.uri].copy(session = session, sessionUri = uri, sessionEntity = entity, sessionSignature = file.signature))
        }
        val sent = records[file.uri]
        if (sent.session.isNotEmpty()) confirm(sent)
        // Not the current version right after it was sent (someone was faster, or an older server): on the server all the same.
        if (!done(file)) records.put(records[file.uri].copy(signature = file.signature, fileId = "", entity = "", failedSignature = "", tries = 0, code = 0))
    }

    /** Trouble with the phone's own file, not with the server. */
    private class LocalFailure : IOException("cannot be read")

    companion object {
        private const val RETRY_MS = 6L * 60 * 60 * 1000
        private const val MAX_TROUBLES = 3
        private const val SHOWN_TRIES = 3
        /** The version changed (40076) or the file is gone (40904). */
        private val STALE_CODES = setOf(40076, 40904)
    }
}
