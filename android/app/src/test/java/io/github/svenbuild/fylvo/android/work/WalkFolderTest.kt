package io.github.svenbuild.fylvo.android.work

import android.content.ComponentName
import android.content.ContentProvider
import android.content.ContentValues
import android.content.Context
import android.content.ContextWrapper
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.content.pm.ProviderInfo
import android.database.Cursor
import android.database.CursorWrapper
import android.database.MatrixCursor
import android.net.Uri
import android.os.Bundle
import android.os.CancellationSignal
import android.os.ParcelFileDescriptor
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import android.provider.DocumentsProvider
import androidx.documentfile.provider.DocumentFile
import io.github.svenbuild.fylvo.android.data.PhoneFile
import kotlinx.coroutines.CancellationException
import kotlinx.coroutines.Job
import kotlinx.coroutines.coroutineScope
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowContentResolver
import java.io.IOException

private const val AUTHORITY = "test.documents"

/** One document; [children] null: a file. */
internal class Doc(
    val id: String, val name: String?, val type: String?, val modified: Any? = 1_700_000_000_000, val size: Any? = 5L, val children: List<Doc>? = null,
)

/** Holds [root] and counts what it is asked. */
internal class TreeProvider : DocumentsProvider() {
    private val docs = HashMap<String, Doc>()
    var queries = 0
    /** What happens instead of the listing of a folder. */
    val broken = HashMap<String, (Array<out String>?) -> Cursor?>()
    var onList: (String) -> Unit = {}
    /** Columns this provider does not know. */
    var unknown = emptySet<String>()
    /** Columns that only the question for a single document has. */
    var notListed = emptySet<String>()
    /** Columns that are there in a listing, without a value. */
    var emptyListed = emptySet<String>()

    fun hold(root: Doc) {
        fun add(d: Doc) { docs[d.id] = d; d.children?.forEach(::add) }
        add(root)
    }

    fun rows(projection: Array<out String>?, of: List<String>, listing: Boolean = false): MatrixCursor {
        val known = projection!!.filter { it !in unknown && !(listing && it in notListed) }
        // Its own order and one column more than asked for.
        val cursor = MatrixCursor((if (projection.size == 1) known else listOf(Document.COLUMN_FLAGS) + known.reversed()).toTypedArray())
        of.mapNotNull { docs[it] }.forEach { d ->
            val row = cursor.newRow()
            mapOf(
                Document.COLUMN_DOCUMENT_ID to d.id, Document.COLUMN_DISPLAY_NAME to d.name, Document.COLUMN_MIME_TYPE to d.type,
                Document.COLUMN_LAST_MODIFIED to d.modified, Document.COLUMN_SIZE to d.size,
                Document.COLUMN_FLAGS to if (d.type == "virtual/doc") Document.FLAG_VIRTUAL_DOCUMENT else 0,
            ).forEach { (column, value) -> if (cursor.getColumnIndex(column) >= 0) row.add(column, value.takeUnless { listing && column in emptyListed }) }
        }
        return cursor
    }

    fun listed(id: String, projection: Array<out String>?) = rows(projection, docs[id]!!.children!!.map { it.id }, listing = true)

    override fun onCreate() = true
    override fun isChildDocument(parentDocumentId: String, documentId: String) = true
    override fun queryRoots(projection: Array<out String>?): Cursor = MatrixCursor(arrayOf("root_id"))
    override fun openDocument(documentId: String, mode: String, signal: CancellationSignal?): ParcelFileDescriptor = throw UnsupportedOperationException()

    override fun queryDocument(documentId: String, projection: Array<out String>?): Cursor {
        queries++
        return rows(projection, listOf(documentId))
    }

    override fun queryChildDocuments(parentDocumentId: String, projection: Array<out String>?, sortOrder: String?): Cursor? {
        queries++
        onList(parentDocumentId)
        broken[parentDocumentId]?.let { return it(projection) }
        return listed(parentDocumentId, projection)
    }
}

/** Robolectric asks a provider the way of old Android versions, which a DocumentsProvider refuses: handed on the new way. */
internal class Front(private val documents: DocumentsProvider) : ContentProvider() {
    override fun onCreate() = true
    override fun query(uri: Uri, projection: Array<String>?, selection: String?, args: Array<String>?, order: String?): Cursor? =
        documents.query(uri, projection, null as Bundle?, null)
    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = null
    override fun delete(uri: Uri, selection: String?, args: Array<String>?) = 0
    override fun update(uri: Uri, values: ContentValues?, selection: String?, args: Array<String>?) = 0
}

/** Fylvo: the scan of the folder backup finds exactly what it found with DocumentFile, with one query for each folder. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [35], application = android.app.Application::class) // Robolectric 4.14 tops out below targetSdk 36
class WalkFolderTest {
    private val readable = HashSet<Uri>()
    /** Robolectric knows no rights on single addresses. */
    private val context: Context = object : ContextWrapper(RuntimeEnvironment.getApplication()) {
        override fun checkCallingOrSelfUriPermission(uri: Uri, modeFlags: Int) =
            if (uri in readable) PackageManager.PERMISSION_GRANTED else PackageManager.PERMISSION_DENIED
    }
    private lateinit var provider: TreeProvider
    /** The folders the last scan could not read completely. */
    private var unreadable = emptySet<String>()

    @Before fun setUp() {
        val info = ProviderInfo().apply {
            packageName = context.packageName
            name = TreeProvider::class.java.name
            authority = AUTHORITY
            exported = true
            grantUriPermissions = true
            readPermission = android.Manifest.permission.MANAGE_DOCUMENTS
            writePermission = android.Manifest.permission.MANAGE_DOCUMENTS
        }
        provider = Robolectric.buildContentProvider(TreeProvider::class.java).create(info).get()
        ShadowContentResolver.registerProviderInternal(AUTHORITY, Front(provider))
        // Known to the system as a provider of documents.
        shadowOf(context.packageManager).apply {
            addOrUpdateProvider(info)
            addIntentFilterForProvider(ComponentName(info.packageName, info.name), IntentFilter(DocumentsContract.PROVIDER_INTERFACE))
        }
    }

    private fun dir(id: String, name: String?, vararg children: Doc) = Doc(id, name, Document.MIME_TYPE_DIR, children = children.toList())
    private fun file(id: String, name: String?, type: String? = "text/plain", modified: Any? = 1_700_000_000_000, size: Any? = 5L) = Doc(id, name, type, modified, size)

    /** The scan as it was up to 1.8.1: the addresses and signatures of every file already backed up come from it. */
    private fun before(tree: Uri): List<PhoneFile> {
        val root = DocumentFile.fromTreeUri(context, tree)
        if (root == null || !root.isDirectory || !root.canRead()) throw IOException("folder not readable")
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

    private fun picked(root: Doc, tree: Uri = DocumentsContract.buildTreeDocumentUri(AUTHORITY, root.id)): Uri {
        provider.hold(root)
        readable += DocumentFile.fromTreeUri(context, tree)!!.uri
        return tree
    }

    /** Both scans of [tree]; the same files in the same order. Returns what they found. */
    private fun same(tree: Uri): List<PhoneFile> {
        val old = before(tree)
        val walk = runBlocking { walkFolder(context, tree) }
        val new = walk.files
        unreadable = walk.incomplete.toSet()
        assertEquals(old, new)
        assertEquals(old.map { it.signature }, new.map { it.signature })
        return new
    }

    /** Names and ids that an address has to escape, on an SD card. */
    private fun mixed(card: String = "1A2B-3C4D:"): Doc {
        val odd = listOf("with space.txt", "Übergröße äöü.txt", "100%.txt", "50%25 off.txt", "a#b.txt", "10:30.txt", "a+b&c=d?.txt", "日本 😀.txt")
        return dir(
            "${card}Base", "Base",
            file("${card}Base/first.txt", "first.txt"),
            dir("${card}Base/Größe 100% #1", "Größe 100% #1", *odd.map { file("${card}Base/Größe 100% #1/$it", it) }.toTypedArray(), dir("${card}deep", "deep", file("${card}deep/x", "x"))),
            dir("${card}Base/empty", "empty"),
            file("id/with/slashes%2F:#", "name/with/slash.txt"),
            dir("${card}slash", "dir/with/slash", file("${card}slash/1", "")),
            *odd.map { file("${card}Base/$it", it) }.toTypedArray(),
            file("${card}nodate", "nodate", modified = null),
            file("${card}nosize", "nosize", size = null),
            file("${card}zero", "zero", modified = 0L, size = 0L),
            file("${card}noname", null),
            dir("${card}nonamedir", null, file("${card}hidden", "hidden")),
            file("${card}notype", "notype", type = null),
            file("${card}emptytype", "emptytype", type = ""),
            file("${card}virtual", "virtual", type = "virtual/doc", size = null),
        )
    }

    @Test fun findsTheSameFilesWithTheSameAddresses() {
        val found = same(picked(mixed()))
        assertEquals(24, found.size)
        // Things without a name or a kind are left out.
        assertEquals(setOf("Base"), unreadable)
        val names = found.map { it.name }
        assertTrue(names.containsAll(listOf("100%.txt", "name/with/slash.txt", "virtual", "x")))
        assertTrue(names.none { it in listOf("noname", "hidden", "notype", "emptytype") })
        assertEquals(0L, found.first { it.name == "nodate" }.modified)
        assertEquals(0L, found.first { it.name == "nosize" }.size)
        // As stored by the versions before.
        assertEquals("content://test.documents/tree/1A2B-3C4D%3ABase/document/1A2B-3C4D%3ABase%2Ffirst.txt|1700000000000|5", found.first { it.name == "first.txt" }.signature)
        assertEquals("content://test.documents/tree/1A2B-3C4D%3ABase/document/1A2B-3C4D%3ABase%2F50%2525%20off.txt", found.first { it.name == "50%25 off.txt" && it.dir == "" }.uri)
    }

    @Test fun aFolderBelowThePickedTreeKeepsItsAddresses() {
        val root = mixed()
        val found = same(picked(root, DocumentsContract.buildDocumentUriUsingTree(DocumentsContract.buildTreeDocumentUri(AUTHORITY, "1A2B-3C4D:"), root.id)))
        assertEquals("content://test.documents/tree/1A2B-3C4D%3A/document/1A2B-3C4D%3ABase%2Ffirst.txt", found.first { it.name == "first.txt" }.uri)
    }

    @Test fun asksOnceForEachFolder() {
        val tree = picked(dir("p:", "p", *(1..20).map { d -> dir("p:$d", "$d", *(1..50).map { file("p:$d/$it", "$it") }.toTypedArray()) }.toTypedArray()))
        before(tree)
        // 21 folders listed, 5 for each file, 2 for each folder below, 2 for the picked one.
        assertEquals(21 + 5 * 1000 + 2 * 20 + 2, provider.queries)
        provider.queries = 0
        assertEquals(1000, runBlocking { walkFolder(context, tree) }.files.size)
        assertEquals(21 + 2, provider.queries)
    }

    @Test fun aFolderThatCannotBeReadIsLeftOutAndTheOthersGoOn() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:bad", "bad", file("p:bad/x", "x"), file("p:bad/y", "y")), dir("p:good", "good", file("p:good/b", "b"))))
        listOf<(Array<out String>?) -> Cursor?>(
            { null },
            { throw SecurityException("no") },
            { throw IllegalArgumentException("no") },
            { throw IllegalStateException("gone") },
        ).forEach { trouble ->
            provider.broken["p:bad"] = trouble
            assertEquals(listOf("a", "b"), same(tree).map { it.name })
            assertEquals(setOf("bad"), unreadable)
        }
        // The picked folder itself cannot be listed: that is no empty folder.
        provider.broken["p:"] = { null }
        assertThrows(IOException::class.java) { runBlocking { walkFolder(context, tree) } }
    }

    @Test fun whatWasReadBeforeAFolderBrokeOffCounts() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:d", "d", file("p:d/x", "x")), file("p:b", "b"), file("p:c", "c")))
        provider.broken["p:"] = {
            object : CursorWrapper(provider.listed("p:", it)) {
                override fun moveToNext(): Boolean = if (position == 2) throw IllegalStateException("gone") else super.moveToNext()
            }
        }
        assertEquals(listOf("a", "b", "x"), same(tree).map { it.name })
        assertEquals("not the message that it cannot be read at all", setOf("p"), unreadable)
    }

    @Test fun aListingThatEndsTooEarlyIsNotComplete() {
        val tree = picked(dir("p:", "p", dir("p:d", "d", file("p:d/x", "x"), file("p:d/y", "y"))))
        provider.broken["p:d"] = {
            object : CursorWrapper(provider.listed("p:d", it)) {
                override fun moveToNext() = position < 0 && super.moveToNext()
            }
        }
        assertEquals(listOf("x"), same(tree).map { it.name })
        assertEquals(setOf("d"), unreadable)
    }

    @Test fun twoFoldersOfTheSameNameAreEachCounted() {
        val tree = picked(dir("p:", "p", dir("p:1", "d", file("p:1/x", "x")), dir("p:2", "d", file("p:2/y", "y"))))
        provider.broken["p:2"] = { throw SecurityException("no") }
        // Read well, but only the second time.
        provider.broken["p:1"] = { if (it!!.size > 1) throw IllegalArgumentException("no such column") else provider.listed("p:1", it) }
        assertEquals(listOf("x"), same(tree).map { it.name })
        assertEquals(setOf("d"), unreadable)
    }

    @Test fun aListingWithAnErrorIsNotComplete() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:d", "d", file("p:d/x", "x"))))
        fun saying(more: Bundle) { provider.broken["p:d"] = { provider.listed("p:d", it).apply { extras = more } } }
        saying(Bundle().apply { putString(DocumentsContract.EXTRA_ERROR, "no") })
        assertEquals(listOf("a", "x"), same(tree).map { it.name })
        assertEquals(setOf("d"), unreadable)
        // Said at every question by some storages.
        saying(Bundle().apply { putBoolean(DocumentsContract.EXTRA_LOADING, true) })
        same(tree)
        assertEquals(emptySet<String>(), unreadable)
        // With nothing in it, nothing is known yet.
        provider.broken["p:d"] = { provider.rows(it, emptyList()).apply { extras = Bundle().apply { putBoolean(DocumentsContract.EXTRA_LOADING, true) } } }
        assertEquals(listOf("a"), same(tree).map { it.name })
        assertEquals(setOf("d"), unreadable)
    }

    /** The folder above gives no whole answer either: that does not prove that the folder was deleted. */
    @Test fun aFolderIsOnlyTakenForDeletedWhenTheOneAboveSaysSo() {
        val tree = picked(dir("p:", "p", dir("p:d", "d", file("p:d/x", "x"))))
        listOf<(Array<out String>?) -> Cursor?>(
            { provider.rows(it, emptyList()).apply { extras = Bundle().apply { putString(DocumentsContract.EXTRA_ERROR, "no") } } },
            { provider.rows(it, emptyList()).apply { extras = Bundle().apply { putBoolean(DocumentsContract.EXTRA_LOADING, true) } } },
            { object : CursorWrapper(provider.listed("p:", it)) { override fun moveToNext() = false } },
            { null },
        ).forEach { above ->
            provider.broken.clear()
            provider.broken["p:d"] = {
                provider.broken["p:"] = above
                null
            }
            assertEquals(listOf("d"), runBlocking { walkFolder(context, tree) }.incomplete)
        }
    }

    @Test fun aFolderDeletedDuringTheWalkIsNotMissed() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:tmp", "tmp", file("p:tmp/x", "x"))))
        provider.broken["p:tmp"] = {
            provider.broken["p:"] = { columns -> provider.rows(columns, listOf("p:a")) }
            null
        }
        val walk = runBlocking { walkFolder(context, tree) }
        assertEquals(listOf("a"), walk.files.map { it.name })
        assertEquals(emptyList<String>(), walk.incomplete)
    }

    @Test fun aFolderDeletedWithTheOneAboveIsNotMissed() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:tmp", "tmp", dir("p:tmp/x", "x"))))
        provider.broken["p:tmp/x"] = {
            provider.broken["p:"] = { columns -> provider.rows(columns, listOf("p:a")) }
            provider.broken["p:tmp"] = { null }
            null
        }
        assertEquals(emptyList<String>(), runBlocking { walkFolder(context, tree) }.incomplete)
    }

    @Test fun whatAListingLeavesOutIsAskedForTheFile() {
        val tree = picked(mixed())
        val complete = same(tree)
        val dateAndSize = setOf(Document.COLUMN_LAST_MODIFIED, Document.COLUMN_SIZE)
        listOf(dateAndSize, setOf(Document.COLUMN_DISPLAY_NAME), setOf(Document.COLUMN_MIME_TYPE)).forEach { columns ->
            provider.emptyListed = columns
            assertEquals(complete, same(tree))
            provider.emptyListed = emptySet()
            provider.notListed = columns
            assertEquals(complete, same(tree))
            provider.notListed = emptySet()
        }
    }

    @Test fun onlyTheMissingValuesAreAskedFor() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), file("p:b", "b", size = null), dir("p:d", "d", file("p:d/x", "x", modified = null))))
        same(tree)
        provider.queries = 0
        runBlocking { walkFolder(context, tree) }
        // 2 for the picked folder, 2 folders listed, 1 size, 1 date.
        assertEquals(6, provider.queries)
    }

    @Test fun aProviderThatRefusesTheColumnsIsReadTheOldWay() {
        val tree = picked(mixed())
        val complete = same(tree)
        listOf<() -> Cursor?>({ throw IllegalArgumentException("no such column") }, { null }).forEach { refuse ->
            listOf("1A2B-3C4D:Base", "1A2B-3C4D:slash").forEach { id ->
                provider.broken[id] = { if (it!!.size > 1) refuse() else provider.listed(id, it) }
            }
            assertEquals(complete, same(tree))
        }
    }

    /** Android 11 and later hide a provider from the package manager: isDocumentUri is false for all its addresses. */
    @Test fun aHiddenProviderThatRefusesASubfolder() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:d", "d", file("p:d/x", "x"), dir("p:d/e", "e", file("p:d/e/y", "y")))))
        shadowOf(context.packageManager).clearIntentFilterForProvider(ComponentName(context.packageName, TreeProvider::class.java.name))
        assertFalse(DocumentsContract.isDocumentUri(context, DocumentsContract.buildDocumentUriUsingTree(tree, "p:d")))
        provider.broken["p:d"] = { if (it!!.size > 1) throw IllegalArgumentException("no such column") else provider.listed("p:d", it) }
        var listings = 0
        provider.onList = { if (++listings > 50) throw AssertionError("lists without end") }
        assertEquals(listOf("" to "a", "d" to "x", "d/e" to "y"), same(tree).map { it.dir to it.name })
    }

    @Test fun aListingThatBreaksOffIsReadAgainByIds() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:d", "d", file("p:d/x", "x")), file("p:b", "b"), file("p:c", "c")))
        provider.broken["p:"] = {
            if (it!!.size == 1) provider.listed("p:", it) else object : CursorWrapper(provider.listed("p:", it)) {
                override fun moveToNext(): Boolean = if (position == 2) throw IllegalStateException("gone") else super.moveToNext()
            }
        }
        // Every file once, and the folder below as well.
        assertEquals(listOf("a", "b", "c", "x"), same(tree).map { it.name })
        assertEquals(emptySet<String>(), unreadable)
    }

    @Test fun aRowWithoutItsIdIsReadAgainByIds() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), dir("p:d", "d", file("p:d/x", "x")), file("p:b", "b")))
        listOf<() -> String?>({ null }, { throw IllegalStateException("broken") }).forEach { id ->
            provider.broken["p:"] = {
                if (it!!.size == 1) provider.listed("p:", it) else object : CursorWrapper(provider.listed("p:", it)) {
                    override fun getString(column: Int): String? =
                        if (position == 1 && column == getColumnIndex(Document.COLUMN_DOCUMENT_ID)) id() else super.getString(column)
                }
            }
            assertEquals(listOf("a", "b", "x"), same(tree).map { it.name })
        }
    }

    @Test fun aCancellationWhileAValueIsReadEndsTheScan() {
        val tree = picked(dir("p:", "p", file("p:a", "a")))
        provider.broken["p:"] = {
            object : CursorWrapper(provider.listed("p:", it)) {
                override fun getLong(column: Int): Long = throw CancellationException("stopped")
            }
        }
        assertThrows(CancellationException::class.java) { runBlocking { walkFolder(context, tree) } }
    }

    @Test fun aFolderInsideItselfIsNotListedAgain() {
        val tree = picked(dir("p:", "p", dir("p:d", "d"), file("p:x", "x")))
        provider.broken["p:d"] = { provider.rows(it, listOf("p:", "p:d", "p:x")) }
        var listings = 0
        provider.onList = { if (++listings > 50) throw AssertionError("lists without end") }
        assertEquals(listOf("" to "x", "d" to "x"), runBlocking { walkFolder(context, tree) }.files.map { it.dir to it.name })
        assertEquals(2, listings)
    }

    @Test fun aFolderInTwoFoldersIsFoundInBoth() {
        val tree = picked(dir("p:", "p", dir("p:d", "d", file("p:d/x", "x")), dir("p:e", "e")))
        provider.broken["p:e"] = { provider.rows(it, listOf("p:d")) }
        assertEquals(listOf("e/d", "d"), same(tree).map { it.dir })
    }

    @Test fun aValueThatCannotBeReadDoesNotEndTheFolder() {
        val tree = picked(dir("p:", "p", file("p:a", "a"), file("p:b", "b", modified = "yesterday", size = "big"), file("p:c", "c")))
        assertEquals(listOf(5L, 0L, 5L), same(tree).map { it.size })
        // Only the listing cannot give it.
        val whole = picked(dir("q:", "q", file("q:a", "a"), file("q:b", "b"), file("q:c", "c")))
        provider.broken["q:"] = {
            object : CursorWrapper(provider.listed("q:", it)) {
                override fun getLong(column: Int): Long = if (position == 1) throw IllegalStateException("broken") else super.getLong(column)
            }
        }
        assertEquals(listOf(5L, 5L, 5L), same(whole).map { it.size })
    }

    @Test fun aProviderWithoutDatesOrSizes() {
        val tree = picked(mixed())
        provider.unknown = setOf(Document.COLUMN_LAST_MODIFIED, Document.COLUMN_SIZE)
        assertTrue(same(tree).all { it.modified == 0L && it.size == 0L })
    }

    @Test fun anUnreadablePickedFolderFails() {
        fun fails(tree: Uri) {
            assertThrows(IOException::class.java) { before(tree) }
            assertThrows(IOException::class.java) { runBlocking { walkFolder(context, tree) } }
        }
        provider.hold(dir("p:", "p", file("p:a", "a")))
        // No right to read, not there any more, a file.
        fails(DocumentsContract.buildTreeDocumentUri(AUTHORITY, "p:"))
        fails(picked(dir("q:", "q"), DocumentsContract.buildTreeDocumentUri(AUTHORITY, "gone:")))
        fails(picked(file("f:", "f")))
    }

    /** Runs the scan of [tree]; [start] gets what stops it. */
    private fun stopped(tree: Uri, start: (stop: () -> Unit) -> Unit) {
        assertThrows(CancellationException::class.java) {
            runBlocking {
                coroutineScope {
                    val job = coroutineContext[Job]!!
                    start { job.cancel() }
                    walkFolder(context, tree)
                }
            }
        }
    }

    @Test fun aStoppedRunEndsBeforeTheNextFolder() {
        val tree = picked(dir("p:", "p", dir("p:1", "1"), dir("p:2", "2")))
        val listed = mutableListOf<String>()
        stopped(tree) { stop -> provider.onList = { listed += it; stop() } }
        assertEquals(listOf("p:"), listed)
    }

    @Test fun aStoppedRunEndsWithinALargeFolder() {
        val tree = picked(dir("p:", "p", *(1..1000).map { file("p:$it", "$it") }.toTypedArray()))
        var rows = 0
        fun stopAt(row: Int, refuse: Boolean) = stopped(tree) { stop ->
            rows = 0
            provider.queries = 0
            provider.broken["p:"] = {
                if (refuse && it!!.size > 1) throw IllegalArgumentException("no such column")
                object : CursorWrapper(provider.listed("p:", it)) {
                    override fun moveToNext() = super.moveToNext().also { if (++rows == row) stop() }
                }
            }
        }
        stopAt(250, refuse = false)
        assertEquals(250, rows)
        // Read by ids, every file is asked for: not one more after the stop.
        stopAt(250, refuse = true)
        assertEquals(250, rows)
        assertEquals(2 + 2 + 5 * 249, provider.queries)
    }
}
