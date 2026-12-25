package io.github.svenbuild.fylvo.android.data

import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.util.CrUri
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder
import java.io.File
import java.io.IOException

/** Fylvo: the folder backup never replaces a file it does not know, and one failure never stops the others. */
class FolderBackupTest {
    @get:Rule val tmp = TemporaryFolder()

    private class Stored(val id: String, var path: String, var entity: String, var bytes: String, var versions: Int = 1, var trashed: Boolean = false)

    private inner class Fake : BackupServer {
        val files = mutableListOf<Stored>()
        var n = 0
        val refuse = HashMap<String, Int>()
        var offline = false
        /** The answer to a finished upload gets lost. */
        var loseAnswer = false
        /** Somebody else changes the file between the lookup and the upload. */
        var raceOn: String? = null
        fun at(path: String) = files.firstOrNull { it.path == path && !it.trashed }
        private fun obj(s: Stored) = FileObject(
            type = 0, id = s.id, name = CrUri.fileName(s.path), path = if (s.trashed) "cloudreve://trash/${s.id}" else s.path,
            size = s.bytes.length.toLong(), owned = true, primaryEntity = s.entity,
        )
        override suspend fun lookup(uri: String): FileObject? { if (offline) throw IOException(); return at(uri)?.let(::obj) }
        override suspend fun lookupById(id: String): FileObject? = files.firstOrNull { it.id == id }?.let(::obj)
        override suspend fun mkdirs(uri: String) { if (offline) throw IOException() }
        override suspend fun namesIn(folder: String) = files.filter { !it.trashed && CrUri.parent(it.path) == folder }.map { CrUri.fileName(it.path) }.toSet()
        override suspend fun sameContent(remote: FileObject, local: File) = at(remote.path)!!.bytes == local.readText()
        override suspend fun cancel(sessionId: String, uri: String): Int? = 0
        override suspend fun upload(file: File, folder: String, name: String, lastModified: Long, previous: String, fileId: String, onSession: (String, String, String) -> Unit) {
            if (offline) throw IOException()
            refuse[name]?.let { throw ApiException(it, "refused") }
            val path = CrUri.join(folder, name)
            if (raceOn == name) at(path)!!.let { it.entity = "other"; it.bytes = "theirs"; it.versions++ }
            val there = at(path)
            if (previous.isEmpty() && there != null) throw ApiException(ApiException.CODE_OBJECT_EXISTS, "exists")
            if (previous.isNotEmpty() && there == null) throw ApiException(40904, "gone")
            if (previous.isNotEmpty() && there!!.entity != previous) throw ApiException(40076, "stale")
            // As the server does: never over another file, also when it has the same version.
            if (previous.isNotEmpty()) assertEquals(there!!.id, fileId) else assertEquals("", fileId)
            val entity = "e${++n}"
            onSession("s$n", path, entity)
            if (there == null) files += Stored("f$n", path, entity, file.readText())
            else { there.entity = entity; there.bytes = file.readText(); there.versions++ }
            if (loseAnswer) throw IOException("lost")
        }
    }

    private val server = Fake()
    private lateinit var recordsFile: File
    private val phone = LinkedHashMap<String, Pair<String, Long>>()
    private var now = 1_000_000_000L
    private var wanted = true
    private var unreadable: String? = null

    @Before fun setUp() { recordsFile = File(tmp.root, "sub/records.jsonl") }

    private fun files() = phone.map { (name, f) ->
        PhoneFile("content://$name", name.substringAfterLast('/'), name.substringBeforeLast('/', ""), f.second, f.first.length.toLong())
    }

    /** A new backup each time, as after a restart of the app. */
    private fun backup() = FolderBackup(
        server, BackupRecords(recordsFile), "cloudreve://my/Sync", emptySet(),
        stage = { f -> if (f.name == unreadable) throw IOException("no"); File.createTempFile("stage", null, tmp.root).apply { writeText(phone.getValue(f.uri.removePrefix("content://")).first) } },
        stillWanted = { wanted }, clock = { now },
    )

    private fun run(max: Int = 100): Boolean = runBlocking { backup().let { it.run(it.pending(files(), false), max) } }
    private fun pending(all: Boolean = false) = backup().pending(files(), all).map { it.name }
    private fun paths() = server.files.filter { !it.trashed }.map { CrUri.canonical(it.path).removePrefix("cloudreve://my/Sync/") + "=" + it.bytes }.sorted()

    @Test fun newFilesGoUpOnceIntoTheirFolders() {
        phone["a.txt"] = "A" to 1L; phone["sub/b.txt"] = "B" to 1L
        assertTrue(run())
        assertEquals(listOf("a.txt=A", "sub/b.txt=B"), paths())
        assertEquals(emptyList<String>(), pending())
    }

    @Test fun anEditBecomesAVersionAlsoAfterARenameOnTheServer() {
        phone["a.txt"] = "A" to 1L
        run()
        server.at("cloudreve://my/Sync/a.txt")!!.path = "cloudreve://my/Docs/renamed.txt"
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals("AA", server.at("cloudreve://my/Docs/renamed.txt")!!.bytes)
        assertEquals(2, server.files.single().versions)
        phone["a.txt"] = "AAA" to 3L
        run()
        assertEquals(3, server.files.single().versions)
    }

    @Test fun aFileChangedOnTheServerIsKeptAndTheEditGoesNextToIt() {
        phone["a.txt"] = "A" to 1L
        run()
        server.files.single().let { it.entity = "web"; it.bytes = "theirs" }
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals(listOf("a (1).txt=AA", "a.txt=theirs"), paths())
        // From then on the copy is the file of this phone.
        phone["a.txt"] = "AAA" to 3L
        run()
        assertEquals(listOf("a (1).txt=AAA", "a.txt=theirs"), paths())
    }

    @Test fun aChangeInTheVeryMomentIsNotOverwritten() {
        phone["a.txt"] = "A" to 1L
        run()
        server.raceOn = "a.txt"
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals(listOf("a (1).txt=AA", "a.txt=theirs"), paths())
    }

    @Test fun aForeignFileOfThatNameIsNeverReplaced() {
        server.files += Stored("x", "cloudreve://my/Sync/a.txt", "ex", "Z")
        phone["a.txt"] = "A" to 1L
        run()
        assertEquals(listOf("a (1).txt=A", "a.txt=Z"), paths())
        assertEquals(1, server.files.first().versions)
    }

    @Test fun theSameFileIsNotUploadedAgainButAnEditNeverGoesOverIt() {
        server.files += Stored("x", "cloudreve://my/Sync/a.txt", "ex", "A")
        phone["a.txt"] = "A" to 1L
        run()
        assertEquals(listOf("a.txt=A"), paths())
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals(listOf("a (1).txt=AA", "a.txt=A"), paths())
    }

    @Test fun aTrashedFileGetsANewOne() {
        phone["a.txt"] = "A" to 1L
        run()
        server.files.single().trashed = true
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals(listOf("a.txt=AA"), paths())
        assertEquals("A", server.files.first().bytes)
    }

    @Test fun oneRefusedFileNeverHoldsUpTheOthers() {
        repeat(5) { phone["bad$it"] = "x" to 1L; server.refuse["bad$it"] = 40052 }
        phone["good"] = "G" to 1L
        assertTrue(run(max = 1))
        assertEquals(listOf("good=G"), paths())
        assertEquals(List(5) { "bad$it" to 40052 }, backup().failed(files()).map { it.first.name to it.second })
        // Left alone for some hours, unless it changes or is asked for.
        assertEquals(emptyList<String>(), pending())
        assertEquals(5, pending(all = true).size)
        phone["bad0"] = "xx" to 2L
        assertEquals(listOf("bad0"), pending())
        now += 7L * 3600 * 1000
        server.refuse.clear()
        run()
        assertEquals(6, paths().size)
        assertEquals(0, backup().failed(files()).size)
    }

    @Test fun noRoomForABigFileStillLeavesRoomForSmallOnes() {
        phone["big"] = "xxxxxxxxxx" to 1L; phone["bigger"] = "xxxxxxxxxxx" to 1L; phone["small"] = "x" to 1L
        server.refuse["big"] = 40051
        run()
        assertEquals(listOf("small=x"), paths())
        assertEquals(listOf("big", "bigger"), backup().failed(files()).map { it.first.name })
    }

    /** "Last backup" stands for everything, except files the person is told about. */
    @Test fun aBackupWithFilesLeftIsNotComplete() {
        fun waiting() = backup().waiting(files())
        phone["a.txt"] = "A" to 1L; phone["b.txt"] = "B" to 1L
        assertTrue(run(max = 1))
        assertEquals(1, waiting())
        assertTrue(run())
        assertEquals(0, waiting())
        // Not readable: twice it is only tried again, then it is shown.
        phone["c.txt"] = "C" to 1L
        unreadable = "c.txt"
        repeat(2) {
            assertTrue(run())
            assertEquals(1, waiting())
        }
        run()
        assertEquals(listOf("c.txt"), backup().failed(files()).map { it.first.name })
        assertEquals(0, waiting())
        unreadable = null
        run()
        assertEquals(listOf("a.txt=A", "b.txt=B", "c.txt=C"), paths())
    }

    @Test fun aFileThatGrowsInEveryRunIsShown() {
        phone["log.txt"] = "A" to 1L
        unreadable = "log.txt"
        repeat(3) { n ->
            phone["log.txt"] = "A".repeat(n + 2) to n + 2L
            run()
        }
        assertEquals(listOf("log.txt"), backup().failed(files()).map { it.first.name })
    }

    @Test fun withoutAConnectionItWaits() {
        repeat(5) { phone["f$it"] = "x" to 1L }
        server.offline = true
        assertFalse(run())
        assertEquals(0, backup().failed(files()).size)
        server.offline = false
        assertTrue(run())
        assertEquals(5, paths().size)
    }

    @Test fun aLostAnswerIsClearedUpNotUploadedTwice() {
        phone["a.txt"] = "A" to 1L
        server.loseAnswer = true
        run()
        server.loseAnswer = false
        run()
        assertEquals(listOf("a.txt=A"), paths())
        phone["a.txt"] = "AA" to 2L
        run()
        assertEquals(2, server.files.single().versions)
    }

    @Test fun nothingIsSentAfterTheSessionEnded() {
        phone["a.txt"] = "A" to 1L
        wanted = false
        assertFalse(run())
        assertEquals(emptyList<String>(), paths())
    }

    @Test fun aLineCutOffLosesOnlyItself() {
        phone["a.txt"] = "A" to 1L; phone["b.txt"] = "B" to 1L
        run()
        recordsFile.appendText("{\"doc\":\"content://c")
        assertEquals(emptyList<String>(), pending())
        phone["c.txt"] = "C" to 1L
        run()
        assertEquals(emptyList<String>(), pending())
    }
}
