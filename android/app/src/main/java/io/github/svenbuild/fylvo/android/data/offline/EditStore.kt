package io.github.svenbuild.fylvo.android.data.offline

import kotlinx.serialization.json.Json
import io.github.svenbuild.fylvo.android.util.toHex
import java.io.File
import java.io.InputStream
import java.security.MessageDigest
import java.util.UUID

/**
 * Fylvo: the working copies of one account on disk, below [base] (the app's filesDir), apart from
 * the synced copies so that nothing of the sync (clean-ups, switching a root off, other accounts,
 * sign-out) ever touches them:
 * - `offline-edit/files/<account>/<id>/<name>`: working copies in use (the only folder other apps
 *   reach, through the FileProvider, which refuses to delete there),
 * - `offline-edit/done/<account>/<id>/<name>`: finished copies, watched for late writes for 7 days (standalone copies: 1 day),
 * - `offline-edit/index/<account>.json`: the edit index, written to a temporary file first,
 * - `offline-edit/tmp/<account>/`: snapshots for uploads and copies being made.
 */
class EditStore(private val base: File, val accountKey: String) {

    private val indexFile = File(base, "$ROOT/index/$accountKey.json")
    private val filesDir = File(base, "$ROOT/files/$accountKey")
    private val doneDir = File(base, "$ROOT/done/$accountKey")
    private val tmpDir = File(base, "$ROOT/tmp/$accountKey")

    /**
     * The edit index; empty only when there is none yet. One that cannot be read throws, so
     * nothing is written over it (and no entry is lost by a guess).
     */
    fun load(): EditIndex {
        if (!indexFile.exists()) return EditIndex()
        return json.decodeFromString(EditIndex.serializer(), indexFile.readText())
    }

    /** True also for an index that cannot be read (it may hold entries). */
    fun hasEntries(): Boolean = indexFile.isFile && runCatching { load().entries.isNotEmpty() }.getOrDefault(true)

    /** Written to a temporary file, synced to disk, then moved over the index in one step; on any failure the old index stays. */
    fun save(index: EditIndex) {
        indexFile.parentFile?.mkdirs()
        val tmp = File(indexFile.path + ".tmp")
        java.io.FileOutputStream(tmp).use { out ->
            out.write(json.encodeToString(EditIndex.serializer(), index).toByteArray(Charsets.UTF_8))
            out.fd.sync()
        }
        java.nio.file.Files.move(
            tmp.toPath(), indexFile.toPath(),
            java.nio.file.StandardCopyOption.ATOMIC_MOVE, java.nio.file.StandardCopyOption.REPLACE_EXISTING,
        )
    }

    fun entry(id: String): EditEntry? = load().entries.firstOrNull { it.id == id }

    /** Writes [entry] (new or changed) into the index at once; returns the index as stored. */
    fun put(entry: EditEntry): EditIndex {
        val entries = load().entries
        val next = if (entries.any { it.id == entry.id }) entries.map { if (it.id == entry.id) entry else it } else entries + entry
        return EditIndex(next).also(::save)
    }

    fun remove(id: String): EditIndex = EditIndex(load().entries.filter { it.id != id }).also(::save)

    /** Where the working copy of [entry] is now: in use, or finished. */
    fun fileOf(entry: EditEntry): File = if (entry.retired) doneFileOf(entry) else activeFileOf(entry)

    fun activeFileOf(entry: EditEntry): File = File(filesDir, "${entry.id}/${entry.name}")

    fun doneFileOf(entry: EditEntry): File = File(doneDir, "${entry.id}/${entry.name}")

    /** The copy of the working copy that an upload sends (never the live file). */
    fun snapshotOf(entry: EditEntry): File = File(tmpDir, "$SNAPSHOT${entry.id}")

    /** Where a new working copy is written before it is renamed into place. */
    fun creatingOf(entry: EditEntry): File = File(tmpDir, CREATING + entry.id)

    /**
     * Finishing: the folder of the working copy moves to done/ in one rename, so an editor that
     * still has the file open keeps writing into it there. True when it is in done/ now.
     */
    fun moveToDone(entry: EditEntry): Boolean {
        val from = File(filesDir, entry.id)
        val to = File(doneDir, entry.id)
        if (!from.exists()) return to.exists()
        doneDir.mkdirs()
        return from.renameTo(to)
    }

    /** True when the copy of [entry] lies in done/ only (a finish stopped before its index write). */
    fun isOnlyInDone(entry: EditEntry): Boolean = !File(filesDir, entry.id).exists() && File(doneDir, entry.id).exists()

    /** Deletes everything of [entry]: its folders in files/ and done/, its snapshot and half-made copy. */
    fun deleteFiles(entry: EditEntry) {
        File(filesDir, entry.id).deleteRecursively()
        File(doneDir, entry.id).deleteRecursively()
        // By its name first: it goes also when the folder cannot be listed, else it would be uploaded later.
        snapshotOf(entry).delete()
        tmpDir.listFiles().orEmpty().filter { ownerOf(it) == entry.id }.forEach { it.delete() }
        creatingOf(entry).delete()
    }

    /** Where a snapshot the server refused is kept (see EditEntry.refusedSnapshots), one file per content. */
    fun refusedOf(entry: EditEntry, marker: EditMarker): File = File(tmpDir, "$REFUSED${entry.id}-${marker.snapshot.sha256.take(16)}")

    /** True while this key's edit index exists (for the old key: an account move is not finished). */
    fun hasIndex(): Boolean = indexFile.exists()

    /** Files in files/ or done/ that no entry of [index] points to (an editor wrote after a finish, a lost index). */
    fun orphans(index: EditIndex): List<File> {
        val ids = index.entries.mapTo(HashSet()) { it.id }
        return listOf(filesDir, doneDir).flatMap { dir ->
            dir.listFiles().orEmpty().filter { it.name !in ids }.flatMap { folder ->
                if (folder.isFile) listOf(folder) else folder.walkTopDown().filter { it.isFile }.toList()
            }
        }
    }

    /** Takes [file] (an orphan) into done/ under the new entry [entry]; true when it is there. */
    fun adoptOrphan(file: File, entry: EditEntry): Boolean {
        val dest = doneFileOf(entry)
        dest.parentFile?.mkdirs()
        if (!file.renameTo(dest)) return false
        // The orphan's folder, once empty.
        file.parentFile?.takeIf { it != filesDir && it != doneDir && it != tmpDir && it.list()?.isEmpty() == true }?.delete()
        return true
    }

    /**
     * Tidies tmp/: half-made copies of no entry being made go (their bytes are in the synced copy).
     * Anything else no entry points to (a snapshot whose marker is gone, say after an account move)
     * is never deleted: it is returned, to be uploaded as a conflict copy.
     */
    fun strayTmp(index: EditIndex): List<File> {
        val keep = HashSet<File>()
        index.entries.forEach { entry ->
            if (entry.pending != null) keep += snapshotOf(entry)
            entry.refusedSnapshots.forEach { keep += refusedOf(entry, it) }
            if (entry.state == EditState.Creating) keep += creatingOf(entry)
        }
        val strays = ArrayList<File>()
        tmpDir.listFiles().orEmpty().filter { it !in keep }.forEach { f ->
            when {
                f.name.startsWith(CREATING) -> f.deleteRecursively()
                f.isFile -> strays += f
                f.list()?.isEmpty() == true -> f.delete()
                else -> strays += f.walkTopDown().filter { it.isFile }
            }
        }
        return strays
    }

    fun tmpFolder(): File = tmpDir.also { it.mkdirs() }

    companion object {
        const val ROOT = "offline-edit"
        private const val CREATING = "creating-"
        private const val SNAPSHOT = "snap-"
        const val REFUSED = "refused-"

        /** The entry id (a UUID) a file in tmp/ belongs to ("snap-<id>", "refused-<id>-<hash>"), or null. */
        fun ownerOf(tmpFile: File): String? {
            val rest = listOf(SNAPSHOT, REFUSED).firstOrNull { tmpFile.name.startsWith(it) }?.let { tmpFile.name.removePrefix(it) } ?: return null
            return rest.take(36).takeIf { it.length == 36 }
        }

        private val json = Json { ignoreUnknownKeys = true; encodeDefaults = true }

        fun newId(): String = UUID.randomUUID().toString()

        /** A server name as a local file name (the server never sends "/", but the phone must not trust it). */
        fun safeName(name: String): String {
            val clean = name.replace('/', '_').replace('\u0000', '_')
            return if (clean.isEmpty() || clean == "." || clean == "..") "file" else clean
        }

        fun sha256(file: File): String = file.inputStream().use { copyHashing(it, null) }

        /** Copies [input] into [out] (when given) and returns the SHA-256 of what went through. */
        fun copyHashing(input: InputStream, out: java.io.OutputStream?): String {
            val digest = MessageDigest.getInstance("SHA-256")
            val buffer = ByteArray(256 * 1024)
            while (true) {
                val n = input.read(buffer)
                if (n < 0) break
                digest.update(buffer, 0, n)
                out?.write(buffer, 0, n)
            }
            return digest.digest().toHex()
        }

        /**
         * Sessions from before 1.2 kept their data under a key made from the email; once the user id
         * is known it moves to the id key. First every file (working copies, finished copies,
         * snapshots), item by item and only where the target is free; only when all of them moved
         * the entries go into the target index, and only then the old index goes. A stop or a
         * failure half way leaves the old index in place, and the next call goes on. Nothing is
         * deleted except folders left empty.
         */
        fun adoptAccount(base: File, fromKey: String, toKey: String) {
            if (fromKey == toKey) return
            val from = EditStore(base, fromKey)
            val to = EditStore(base, toKey)
            // An index that cannot be read (either one): everything stays under the old key.
            val moving = runCatching { from.load() }.getOrNull() ?: return
            val target = runCatching { to.load() }.getOrNull() ?: return
            var complete = true
            for ((src, dst) in listOf(from.filesDir to to.filesDir, from.doneDir to to.doneDir, from.tmpDir to to.tmpDir)) {
                src.listFiles().orEmpty().forEach { child ->
                    val dest = File(dst, child.name)
                    dst.mkdirs()
                    if (dest.exists() || !child.renameTo(dest)) complete = false
                }
                if (src.list()?.isEmpty() == true) src.delete()
            }
            if (!complete || !from.indexFile.exists()) return
            val known = target.entries.mapTo(HashSet()) { it.id }
            to.save(EditIndex(target.entries + moving.entries.filter { it.id !in known }))
            from.indexFile.delete()
        }
    }
}
