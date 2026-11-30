package io.github.svenbuild.fylvo.android.ui.files

import android.app.Application
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_KEEP_BOTH
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_SKIP
import io.github.svenbuild.fylvo.android.data.FavoritesStore
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.data.ViewSettings
import io.github.svenbuild.fylvo.android.data.offline.OfflineEdits
import io.github.svenbuild.fylvo.android.data.offline.OfflineManager
import io.github.svenbuild.fylvo.android.util.UiText
import io.github.svenbuild.fylvo.android.waitUntil
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Fylvo: moving, copying, deleting and selecting against a server that answers like the real one. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class MoveAndDeleteTest {
    /** The server's files: address to id. */
    private val files = LinkedHashMap<String, String>()
    private val trash = LinkedHashMap<String, Pair<String, String>>()
    /** An older server knows no on_conflict. */
    private var oldServer = false
    private val server = FakeServer { request, body -> synchronized(files) { answer(request, body) } }

    private fun row(path: String, id: String, extra: String = "") =
        """{"type":0,"id":"$id","name":"${path.substringAfterLast('/')}","path":"$path","size":1,"owned":true$extra}"""

    private fun answer(request: String, body: String): String {
        val uris = Regex(""""uris":\[([^]]*)]""").find(body)?.groupValues?.get(1).orEmpty().split(',').map { it.trim('"') }.filter { it.isNotEmpty() }
        return when {
            request.startsWith("GET /api/v4/file?") -> {
                val uri = request.substringAfter("uri=").substringBefore('&')
                if (uri == "cloudreve://trash") {
                    list(trash.map { (path, f) -> row(path, f.first, ""","metadata":{"sys:restore_uri":"${f.second}"}""") }, request)
                } else list(files.filter { it.key.substringBeforeLast('/') == uri.substringBefore('?') || '?' in uri }.map { row(it.key, it.value) }, request)
            }
            request.startsWith("POST /api/v4/file/move") -> {
                val dst = Regex(""""dst":"([^"]*)"""").find(body)!!.groupValues[1]
                val mode = Regex(""""on_conflict":"([^"]*)"""").find(body)?.groupValues?.get(1)?.takeUnless { oldServer }
                val copy = "\"copy\":true" in body
                fun target(uri: String) = dst + "/" + uri.substringAfterLast('/')
                val taken = uris.filter { target(it) in files }
                when {
                    taken.isNotEmpty() && mode == null && "\"report_conflicts\":true" in body && !oldServer ->
                        """{"code":40909,"msg":"taken","data":{"names":[${taken.joinToString(",") { "\"" + it.substringAfterLast('/') + "\"" }}],"total":${taken.size}}}"""
                    taken.isNotEmpty() && mode == null -> """{"code":40004,"msg":"exists"}"""
                    else -> {
                        uris.filter { it !in taken || mode != "skip" }.forEach { uri ->
                            val id = if (copy) "copy-" + files[uri] else files.getValue(uri)
                            if (!copy) files.remove(uri)
                            files[if (uri in taken) target(uri) + " (1)" else target(uri)] = id
                        }
                        """{"code":0}"""
                    }
                }
            }
            request.startsWith("POST /api/v4/file/rename") -> {
                val uri = Regex(""""uri":"([^"]*)"""").find(body)!!.groupValues[1]
                val name = Regex(""""new_name":"([^"]*)"""").find(body)!!.groupValues[1]
                files[uri.substringBeforeLast('/') + "/" + name] = files.remove(java.net.URLDecoder.decode(uri, "UTF-8"))!!
                """{"code":0}"""
            }
            request.startsWith("DELETE /api/v4/file") -> {
                uris.forEach { trash["cloudreve://trash/${files.getValue(it)}"] = files.remove(it)!! to it }
                """{"code":0}"""
            }
            request.startsWith("POST /api/v4/file/restore") -> {
                uris.forEach { val (id, path) = trash.remove(it)!!; files[path] = id }
                """{"code":0}"""
            }
            else -> """{"code":404,"msg":"none"}"""
        }
    }

    private fun list(rows: List<String>, request: String): String {
        val size = request.substringAfter("page_size=").substringBefore('&').toInt()
        val from = request.substringAfter("next_page_token=", "0").substringBefore('&').toInt()
        val next = (from + size).takeIf { it < rows.size }
        return """{"code":0,"data":{"files":[${rows.drop(from).take(size).joinToString(",")}],"pagination":{"page":0,"page_size":$size${next?.let { ""","next_token":"$it"""" }.orEmpty()}}}}"""
    }

    private val vm by lazy {
        val context = RuntimeEnvironment.getApplication()
        runCatching { WorkManager.initialize(context, Configuration.Builder().build()) }
        val session = SessionManager(context)
        runBlocking { session.saveServerUrl(server.url) }
        val repo = FileRepository(ApiClient(session))
        val offline = OfflineManager(context, session, FavoritesStore(context))
        FilesViewModel(repo, offline, OfflineEdits(context, offline, repo), ViewSettings(context), WorkManager.getInstance(context), onSessionExpired = {})
    }

    private fun openFolder(uri: String) {
        vm.openPlace(uri)
        waitUntil("listed $uri") { vm.state.value.let { it.currentUri == uri && !it.loading && !it.revalidating } }
    }

    private fun textId() = (vm.state.value.snackbar?.text as? UiText.Plural)?.id ?: (vm.state.value.snackbar?.text as? UiText.Res)?.id
    private fun waitFor(id: Int) {
        waitUntil("message") { textId() == id }
        waitUntil("listed again") { vm.state.value.let { !it.loading && !it.revalidating } }
    }

    @After fun stop() = server.close()

    @Test fun aTakenNameIsAskedAboutAndKeepBothAnswersForAll() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"; files["cloudreve://my/B/x"] = "3"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"), "cloudreve://my/B", copy = false)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        assertEquals(listOf("x"), vm.state.value.moveConflict!!.clash.names)
        assertEquals("1", files["cloudreve://my/A/x"])
        vm.resolveMoveConflict(ON_CONFLICT_KEEP_BOTH)
        waitFor(R.plurals.moved_items)
        assertEquals(mapOf("cloudreve://my/B/x" to "3", "cloudreve://my/B/x (1)" to "1", "cloudreve://my/B/y" to "2"), files.toMap())
        // Undo puts both back, also under their old names.
        vm.state.value.snackbar!!.action!!()
        waitFor(R.plurals.moved_back_items)
        assertEquals(mapOf("cloudreve://my/B/x" to "3", "cloudreve://my/A/x" to "1", "cloudreve://my/A/y" to "2"), files.toMap())
        assertEquals(setOf("x", "y"), vm.state.value.files.map { it.name }.toSet())
    }

    @Test fun skipCountsAndTakesBackOnlyWhatWasMoved() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"; files["cloudreve://my/B/x"] = "3"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"), "cloudreve://my/B", copy = false)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        vm.resolveMoveConflict(ON_CONFLICT_SKIP)
        waitFor(R.plurals.moved_items)
        assertEquals(1, (vm.state.value.snackbar!!.text as UiText.Plural).count)
        vm.state.value.snackbar!!.action!!()
        waitFor(R.plurals.moved_back_items)
        assertEquals(mapOf("cloudreve://my/A/x" to "1", "cloudreve://my/B/x" to "3", "cloudreve://my/A/y" to "2"), files.toMap())
    }

    @Test fun anOlderServerAnswersWithItsErrorAndMovesNothing() {
        oldServer = true
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/B/x"] = "3"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x"), "cloudreve://my/B", copy = false)
        waitFor(R.string.error_exists)
        assertNull(vm.state.value.moveConflict)
        assertEquals(2, files.size)
    }

    @Test fun aCopyIntoTheSameFolderGetsAFreeName() {
        files["cloudreve://my/A/x"] = "1"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x"), "cloudreve://my/A", copy = true)
        waitFor(R.plurals.copied_items)
        assertEquals(mapOf("cloudreve://my/A/x" to "1", "cloudreve://my/A/x (1)" to "copy-1"), files.toMap())
        // Moving it where it is changes nothing and asks nothing.
        vm.moveTo(listOf("cloudreve://my/A/x"), "cloudreve://my/A", copy = false)
        waitFor(R.string.move_already_here)
        assertEquals(2, files.size)
    }

    @Test fun undoOfADeleteTakesBackThatFileAndNoOlderOneOfItsName() {
        trash["cloudreve://trash/old"] = "0" to "cloudreve://my/A/x"
        files["cloudreve://my/A/x"] = "1"
        openFolder("cloudreve://my/A")
        vm.delete(vm.state.value.files.single())
        waitFor(R.string.moved_to_trash_one)
        assertTrue(vm.state.value.files.isEmpty())
        vm.state.value.snackbar!!.action!!()
        waitFor(R.string.restored)
        assertEquals(mapOf("cloudreve://my/A/x" to "1"), files.toMap())
        assertEquals(setOf("cloudreve://trash/old"), trash.keys)
    }

    @Test fun selectAllTakesThePagesNotLoadedYetAndKeepsThemAfterAReload() {
        repeat(120) { files["cloudreve://my/A/f$it"] = "$it" }
        openFolder("cloudreve://my/A")
        assertEquals(50, vm.state.value.files.size)
        vm.selectAll()
        waitUntil("all") { vm.state.value.selected.size == 120 && !vm.state.value.selectingAll }
        vm.refresh()
        waitUntil("listed again") { vm.state.value.let { !it.loading && !it.revalidating } }
        assertEquals(120, vm.state.value.files.size)
        assertEquals(120, vm.state.value.selected.size)
    }

    @Test fun searchResultsAreSelectedAndDeletedTogether() {
        files["cloudreve://my/A/report1"] = "1"; files["cloudreve://my/B/report2"] = "2"; files["cloudreve://my/C/z"] = "3"
        openFolder("cloudreve://my/C")
        vm.openSearch()
        vm.setSearchScope(null)
        vm.search("report")
        waitUntil("found") { vm.state.value.searchResults.size >= 2 && !vm.state.value.searchLoading }
        val hits = vm.state.value.searchResults.filter { it.name.startsWith("report") }
        assertEquals(hits, displayOrder(vm.state.value).filter { it.name.startsWith("report") })
        vm.setSelected(hits.map { it.path }.toSet())
        // A reload of the folder behind the results does not touch the selection.
        vm.refresh()
        waitUntil("listed again") { vm.state.value.let { !it.loading && !it.revalidating } }
        assertEquals(2, vm.state.value.selected.size)
        vm.deletePaths(hits.map { it.path })
        assertTrue(vm.state.value.selected.isEmpty())
        waitFor(R.string.moved_to_trash_many)
        assertFalse(vm.state.value.searchResults.any { it.name.startsWith("report") })
        assertEquals(setOf("cloudreve://my/C/z"), files.keys)
        vm.clearSearch()
    }

    @Test fun onlyOwnFilesCanBeReplaced() {
        val clash = io.github.svenbuild.fylvo.android.api.NameClash(listOf("x"), 1)
        assertTrue(MoveConflict(emptyList(), "cloudreve://my/A", false, clash, 0).canReplace)
        assertFalse(MoveConflict(emptyList(), "cloudreve://abc@share/A", false, clash, 0).canReplace)
        assertTrue(hasOwnTrash("cloudreve://my/A/x"))
        listOf("cloudreve://abc@share/x", "cloudreve://trash/x", "cloudreve://1@connected/x").forEach { assertFalse(it, hasOwnTrash(it)) }
    }
}
