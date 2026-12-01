package io.github.svenbuild.fylvo.android.ui.files

import android.app.Application
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_KEEP_BOTH
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_REPLACE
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
    /** Nothing can be moved into this folder. */
    private var refuses = ""
    private val server = FakeServer { request, body -> synchronized(files) { answer(request, body) } }

    private fun row(path: String, id: String, extra: String = "") =
        """{"type":0,"id":"$id","name":"${path.substringAfterLast('/')}","path":"$path","size":1,"owned":true$extra}"""

    private fun answer(request: String, body: String): String {
        val all = Regex(""""uris":\[([^]]*)]""").find(body)?.groupValues?.get(1).orEmpty().split(',').map { it.trim('"') }.filter { it.isNotEmpty() }
        val ids = Regex(""""ids":\{([^}]*)}""").find(body)?.groupValues?.get(1).orEmpty()
        // A newer server changes only the file a request means.
        val (others, uris) = all.partition { uri ->
            checksIds && Regex(Regex.escape("\"$uri\":") + "\"([^\"]*)\"").find(ids)?.groupValues?.get(1)?.let { it != (files[uri] ?: trash[uri]?.first) } == true
        }
        val answer = answer(request, body, uris)
        if (others.isEmpty()) return answer
        return """{"code":40081,"msg":"x","aggregated_error":{${others.joinToString(",") { "\"$it\":{\"code\":40915,\"msg\":\"x\"}" }}}}"""
    }

    private var checksIds = false

    private fun answer(request: String, body: String, uris: List<String>): String {
        return when {
            request.startsWith("GET /api/v4/file/info?id=") -> {
                val id = request.substringAfter("id=")
                """{"code":0,"data":${row(files.entries.first { it.value == id }.key, id)}}"""
            }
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
                val asked = Regex(""""replace_names":\[([^]]*)]""").find(body)?.groupValues?.get(1)?.split(',')?.map { it.trim('"') }
                fun name(uri: String) = uri.substringAfterLast('/')
                when {
                    dst == refuses -> """{"code":40016,"msg":"gone"}"""
                    mode == "replace" && asked != null && taken.any { name(it) !in asked } ->
                        """{"code":40909,"msg":"taken","data":{"names":[${taken.joinToString(",") { "\"" + name(it) + "\"" }}],"total":${taken.size}}}"""
                    taken.isNotEmpty() && mode == null && "\"report_conflicts\":true" in body && !oldServer ->
                        """{"code":40909,"msg":"taken","data":{"names":[${taken.joinToString(",") { "\"" + it.substringAfterLast('/') + "\"" }}],"total":${taken.size}}}"""
                    taken.isNotEmpty() && mode == null -> """{"code":40004,"msg":"exists"}"""
                    else -> {
                        uris.filter { it !in taken || mode != "skip" }.forEach { uri ->
                            val id = if (copy) "copy-" + files[uri] else files.getValue(uri)
                            if (!copy) files.remove(uri)
                            // A selected file is never replaced.
                            if (mode == "replace" && uri in taken && target(uri) !in uris) trash["cloudreve://trash/${files.getValue(target(uri))}"] = files.remove(target(uri))!! to target(uri)
                            files[generateSequence(1) { it + 1 }.map { target(uri) + " ($it)" }.let { sequenceOf(target(uri)) + it }.first { it !in files }] = id
                        }
                        """{"code":0}"""
                    }
                }
            }
            request.startsWith("POST /api/v4/file/rename") -> {
                val uri = Regex(""""uri":"([^"]*)"""").find(body)!!.groupValues[1]
                val name = Regex(""""new_name":"([^"]*)"""").find(body)!!.groupValues[1]
                if (uri.substringBeforeLast('/') + "/" + name in files) """{"code":40004,"msg":"exists"}"""
                else {
                    files[uri.substringBeforeLast('/') + "/" + name] = files.remove(java.net.URLDecoder.decode(uri, "UTF-8"))!!
                    """{"code":0}"""
                }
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

    @Test fun undoWorksAlsoWhenTheNamesAreTakenThere() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"; files["cloudreve://my/A/x (1)"] = "4"; files["cloudreve://my/B/x"] = "3"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"), "cloudreve://my/B", copy = false)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        vm.resolveMoveConflict(ON_CONFLICT_KEEP_BOTH)
        waitFor(R.plurals.moved_items)
        // Somebody else took a name meanwhile.
        synchronized(files) { files["cloudreve://my/A/y"] = "5" }
        vm.state.value.snackbar!!.action!!()
        waitFor(R.plurals.moved_back_items)
        assertEquals(
            mapOf("cloudreve://my/A/x" to "1", "cloudreve://my/A/x (1)" to "4", "cloudreve://my/A/y" to "5", "cloudreve://my/A/y (1)" to "2", "cloudreve://my/B/x" to "3"),
            files.toMap(),
        )
    }

    @Test fun replaceTakesOnlyTheNamesThatWereAskedAbout() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"; files["cloudreve://my/B/x"] = "3"
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"), "cloudreve://my/B", copy = false)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        synchronized(files) { files["cloudreve://my/B/y"] = "new" }
        vm.resolveMoveConflict(ON_CONFLICT_REPLACE)
        waitUntil("asked again") { vm.state.value.moveConflict?.clash?.total == 2 }
        assertEquals(4, files.size)
        assertTrue(trash.isEmpty())
        vm.resolveMoveConflict(ON_CONFLICT_REPLACE)
        waitFor(R.plurals.moved_items)
        assertEquals(mapOf("cloudreve://my/B/x" to "1", "cloudreve://my/B/y" to "2"), files.toMap())
        assertEquals(setOf("cloudreve://trash/3", "cloudreve://trash/new"), trash.keys)
    }

    @Test fun aCancelledCopyHasCopiedNothing() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/B/x"] = "2"; files["cloudreve://my/B/y"] = "3"
        openFolder("cloudreve://my/B")
        val both = listOf("cloudreve://my/A/x", "cloudreve://my/B/y")
        vm.moveTo(both, "cloudreve://my/B", copy = true)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        vm.resolveMoveConflict(null)
        assertEquals(3, files.size)
        vm.moveTo(both, "cloudreve://my/B", copy = true)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        vm.resolveMoveConflict(ON_CONFLICT_KEEP_BOTH)
        waitUntil("both copied") { (vm.state.value.snackbar?.text as? UiText.Plural)?.count == 2 }
        assertEquals(setOf("cloudreve://my/B/x (1)", "cloudreve://my/B/y (1)"), files.filterValues { it.startsWith("copy-") }.keys)
    }

    @Test fun aCopyWithReplaceNeverReplacesASelectedFile() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/B/x"] = "2"
        openFolder("cloudreve://my/B")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/B/x"), "cloudreve://my/B", copy = true)
        waitUntil("asked") { vm.state.value.moveConflict != null }
        vm.resolveMoveConflict(ON_CONFLICT_REPLACE)
        waitFor(R.plurals.copied_items)
        assertTrue(trash.isEmpty())
        assertEquals("2", files["cloudreve://my/B/x"])
        assertEquals(setOf("copy-1", "copy-2"), files.filterKeys { it.startsWith("cloudreve://my/B/x (") }.values.toSet())
        // Both went in one request, so the server knows all of them.
        assertTrue(server.requests.filter { it.first.startsWith("POST /api/v4/file/move") }.all { "cloudreve://my/A/x" in it.second && "cloudreve://my/B/x" in it.second })
    }

    @Test fun aCopyWhereOnlyOwnNamesAreTakenAsksNothing() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/B/y"] = "2"
        openFolder("cloudreve://my/B")
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/B/y"), "cloudreve://my/B", copy = true)
        waitFor(R.plurals.copied_items)
        assertNull(vm.state.value.moveConflict)
        assertEquals(2, (vm.state.value.snackbar!!.text as UiText.Plural).count)
        assertEquals("copy-1", files["cloudreve://my/B/x"])
        assertEquals("copy-2", files["cloudreve://my/B/y (1)"])
    }

    @Test fun undoBringsBackWhatItCanWhenAFolderRefuses() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/B/y"] = "2"
        openFolder("cloudreve://my/A")
        vm.openSearch()
        vm.setSearchScope(null)
        vm.search("xy")
        waitUntil("found") { vm.state.value.let { it.searchResults.size == 2 && !it.searchLoading } }
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/B/y"), "cloudreve://my/C", copy = false)
        waitFor(R.plurals.moved_items)
        refuses = "cloudreve://my/A"
        vm.state.value.snackbar!!.action!!()
        waitFor(R.string.moved_back_some)
        assertEquals(mapOf("cloudreve://my/C/x" to "1", "cloudreve://my/B/y" to "2"), files.toMap())
        vm.clearSearch()
    }

    @Test fun undoTakesTheRowOnScreenAndNoOlderOneOfRecent() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"
        vm.loadRecent()
        waitUntil("recent") { vm.state.value.recent.size == 2 }
        // On another device: x is renamed and moved, and a new x is uploaded.
        synchronized(files) { files["cloudreve://my/B/old"] = "1"; files["cloudreve://my/A/x"] = "9" }
        openFolder("cloudreve://my/A")
        vm.moveTo(listOf("cloudreve://my/A/x"), "cloudreve://my/B", copy = false)
        waitFor(R.plurals.moved_items)
        vm.state.value.snackbar!!.action!!()
        waitFor(R.plurals.moved_back_items)
        val all = mapOf("cloudreve://my/A/x" to "9", "cloudreve://my/A/y" to "2", "cloudreve://my/B/old" to "1")
        assertEquals(all, files.toMap())
        trash["cloudreve://trash/1"] = "1" to "cloudreve://my/A/x"
        vm.deletePaths(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"))
        waitFor(R.string.moved_to_trash_many)
        vm.state.value.snackbar!!.action!!()
        waitFor(R.string.restored)
        assertEquals(all, files.toMap())
        assertEquals(setOf("cloudreve://trash/1"), trash.keys)
    }

    @Test fun undoOfADeleteFindsManyThousandsAndCountsWhatIsMissing() {
        repeat(2100) { files["cloudreve://my/A/f$it"] = "$it" }
        openFolder("cloudreve://my/A")
        vm.selectAll()
        waitUntil("all") { vm.state.value.selected.size == 2100 && !vm.state.value.selectingAll }
        vm.deletePaths(vm.state.value.selected.toList())
        waitFor(R.string.moved_to_trash_many)
        synchronized(files) { trash.remove("cloudreve://trash/7") }
        vm.state.value.snackbar!!.action!!()
        waitFor(R.string.restored_some)
        assertEquals(listOf(2099, 2100), (vm.state.value.snackbar!!.text as UiText.Res).args.toList())
        assertEquals(2099, files.size)
        assertTrue(trash.isEmpty())
    }

    /** On another device x is renamed and a new x uploaded, while this phone still shows the old one. */
    private fun replaced() {
        checksIds = true
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"
        openFolder("cloudreve://my/A")
        synchronized(files) { files["cloudreve://my/A/old"] = "1"; files["cloudreve://my/A/x"] = "9" }
    }

    @Test fun aReplacedFileIsNotDeletedAndTheListFollows() {
        replaced()
        vm.deletePaths(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"))
        waitFor(R.string.moved_to_trash_some)
        assertEquals(mapOf("cloudreve://my/A/x" to "9", "cloudreve://my/A/old" to "1"), files.toMap())
        waitUntil("the list is as on the server") { vm.state.value.files.associate { it.name to it.id } == mapOf("x" to "9", "old" to "1") }
        // Now it is the file that is shown.
        vm.deletePaths(listOf("cloudreve://my/A/x"))
        waitFor(R.string.moved_to_trash_one)
    }

    @Test fun theRestOfARefusedDeletionCanBeUndone() {
        replaced()
        vm.deletePaths(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"))
        waitFor(R.string.moved_to_trash_some)
        val message = vm.state.value.snackbar!!
        val args = (message.text as UiText.Res).args
        assertEquals(listOf<Any>(1, "x"), args.take(2))
        assertEquals(R.string.error_other_file, (args[2] as UiText.Res).id)
        message.action!!()
        waitFor(R.string.restored)
        assertEquals(mapOf("cloudreve://my/A/x" to "9", "cloudreve://my/A/old" to "1", "cloudreve://my/A/y" to "2"), files.toMap())
        assertEquals(emptyMap<String, Any>(), trash.toMap())
    }

    @Test fun nothingIsToUndoWhenEverythingWasRefused() {
        replaced()
        vm.deletePaths(listOf("cloudreve://my/A/x"))
        waitFor(R.string.error_other_file)
        assertEquals(null, vm.state.value.snackbar!!.action)
    }

    @Test fun aReplacedFileIsNotMoved() {
        replaced()
        // The ids are those of the rows when the action began.
        val ids = mapOf("cloudreve://my/A/x" to "1", "cloudreve://my/A/y" to "2")
        refreshed()
        vm.moveTo(listOf("cloudreve://my/A/x", "cloudreve://my/A/y"), "cloudreve://my/B", copy = false, ids = ids)
        waitFor(R.string.error_other_file)
        assertEquals(mapOf("cloudreve://my/A/x" to "9", "cloudreve://my/A/old" to "1", "cloudreve://my/B/y" to "2"), files.toMap())
    }

    @Test fun aSearchResultThatWasReplacedIsLoadedAgain() {
        checksIds = true
        files["cloudreve://my/A/x"] = "1"
        openFolder("cloudreve://my/A")
        vm.openSearch()
        vm.setSearchScope(null)
        vm.search("x")
        waitUntil("found") { vm.state.value.let { it.searchResults.map { f -> f.id } == listOf("1") && !it.searchLoading } }
        synchronized(files) { files["cloudreve://my/A/x"] = "9" }
        vm.deletePaths(listOf("cloudreve://my/A/x"))
        waitFor(R.string.error_other_file)
        waitUntil("the file that is there") { vm.state.value.searchResults.map { it.id } == listOf("9") }
        vm.deletePaths(listOf("cloudreve://my/A/x"))
        waitFor(R.string.moved_to_trash_one)
        vm.clearSearch()
    }

    @Test fun anOlderServerIgnoresTheIds() {
        replaced()
        checksIds = false
        vm.deletePaths(listOf("cloudreve://my/A/x"))
        waitFor(R.string.moved_to_trash_one)
        assertEquals("9", trash.values.single().first)
    }

    @Test fun trashAndRenameSendTheIdsOfTheirRows() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"
        openFolder("cloudreve://my/A")
        trash["cloudreve://trash/7"] = "7" to "cloudreve://my/A/seven"
        fun sent(request: String, ids: String) =
            waitUntil(ids) { server.requests.any { it.first.startsWith("POST /api/v4/file/$request") && "\"ids\":$ids" in it.second } }
        vm.rename(vm.state.value.files.first { it.name == "y" }, "z")
        sent("rename", """{"cloudreve://my/A/y":"2"}""")
        vm.restore(listOf("cloudreve://trash/7"), mapOf("cloudreve://trash/7" to "7", "cloudreve://trash/8" to "8"))
        sent("restore", """{"cloudreve://trash/7":"7"}""")
    }

    private fun toFront(path: String, id: String) = synchronized(files) {
        val rest = LinkedHashMap(files)
        files.clear()
        files[path] = id
        files += rest
    }

    private fun refreshed() {
        vm.refresh()
        waitUntil("listed again") { vm.state.value.let { !it.loading && !it.revalidating } }
    }

    @Test fun aFileThatTookTheNameOfASelectedOneIsNotSelected() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"
        openFolder("cloudreve://my/A")
        vm.state.value.files.forEach(vm::toggleSelected)
        // On another device: x is renamed, and a new x is uploaded.
        synchronized(files) { files["cloudreve://my/A/z"] = "1"; files["cloudreve://my/A/x"] = "9" }
        refreshed()
        assertEquals(setOf("cloudreve://my/A/z", "cloudreve://my/A/y"), vm.state.value.selected)
        synchronized(files) { files.remove("cloudreve://my/A/z"); files["cloudreve://my/A/y"] = "8" }
        refreshed()
        assertTrue(vm.state.value.selected.isEmpty())
    }

    @Test fun aSearchResultThatTookTheNameOfASelectedOneIsNotSelected() {
        files["cloudreve://my/A/x"] = "1"; files["cloudreve://my/A/y"] = "2"
        openFolder("cloudreve://my/A")
        vm.openSearch()
        vm.search("xy")
        waitUntil("found") { vm.state.value.let { it.searchResults.size == 2 && !it.searchLoading } }
        vm.setSelected(vm.state.value.searchResults.map { it.path }.toSet())
        synchronized(files) { files["cloudreve://my/A/x"] = "9" }
        vm.reload()
        waitUntil("found again") { vm.state.value.let { !it.searchLoading && !it.loading && !it.revalidating } }
        assertEquals(setOf("cloudreve://my/A/y"), vm.state.value.selected)
        vm.clearSearch()
    }

    @Test fun aSelectedFilePushedToTheNextPageStaysSelected() {
        repeat(120) { files["cloudreve://my/A/f$it"] = "$it" }
        openFolder("cloudreve://my/A")
        vm.toggleSelected(vm.state.value.files.single { it.name == "f49" })
        toFront("cloudreve://my/A/new", "new")
        refreshed()
        assertEquals(setOf("cloudreve://my/A/f49"), vm.state.value.selected)
        vm.clearSelection()
        vm.openSearch()
        vm.search("f")
        waitUntil("found") { vm.state.value.let { it.searchResults.size == 50 && !it.searchLoading } }
        vm.toggleSelected(vm.state.value.searchResults.single { it.name == "f48" })
        toFront("cloudreve://my/A/newer", "newer")
        vm.reload()
        waitUntil("found again") { vm.state.value.let { !it.searchLoading && !it.loading && !it.revalidating } }
        assertEquals(setOf("cloudreve://my/A/f48"), vm.state.value.selected)
        vm.clearSearch()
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

    @Test fun aSelectionOfManyThousandsSurvivesAReload() {
        repeat(2100) { files["cloudreve://my/A/f$it"] = "$it" }
        openFolder("cloudreve://my/A")
        vm.selectAll()
        waitUntil("all") { vm.state.value.selected.size == 2100 && !vm.state.value.selectingAll }
        vm.reload()
        waitUntil("listed again") { vm.state.value.let { !it.loading && !it.revalidating } }
        assertEquals(2100, vm.state.value.files.size)
        assertEquals(2100, vm.state.value.selected.size)
    }

    @Test fun selectedSearchResultsSurviveAReload() {
        repeat(120) { files["cloudreve://my/A/f$it"] = "$it" }
        openFolder("cloudreve://my/A")
        vm.openSearch()
        vm.search("f")
        waitUntil("found") { vm.state.value.let { it.searchResults.size == 50 && !it.searchLoading } }
        vm.selectAll()
        waitUntil("all") { vm.state.value.selected.size == 120 && !vm.state.value.selectingAll }
        vm.reload()
        waitUntil("found again") { vm.state.value.let { !it.searchLoading && !it.loading && !it.revalidating } }
        assertEquals(120, vm.state.value.searchResults.size)
        assertEquals(120, vm.state.value.selected.size)
        vm.clearSearch()
    }

    @Test fun selectAllUnderAKindChipTakesThePagesOfTheFolder() {
        repeat(120) { files["cloudreve://my/A/" + if (it % 40 == 39) "p$it.jpg" else "t$it.txt"] = "$it" }
        openFolder("cloudreve://my/A")
        vm.openSearch()
        vm.setSearchType(Category.IMAGES)
        assertTrue(vm.state.value.localSearch)
        assertEquals(1, vm.state.value.searchResults.size)
        vm.selectAll()
        waitUntil("all") { !vm.state.value.selectingAll }
        assertEquals(setOf("p39.jpg", "p79.jpg", "p119.jpg"), vm.state.value.searchResults.map { it.name }.toSet())
        assertEquals(3, vm.state.value.selected.size)
        vm.clearSearch()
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
        assertTrue(MoveConflict(emptyList(), "cloudreve://my/A", false, clash).canReplace)
        assertFalse(MoveConflict(emptyList(), "cloudreve://abc@share/A", false, clash).canReplace)
        // Not all names are known, so they cannot be asked about.
        assertFalse(MoveConflict(emptyList(), "cloudreve://my/A", false, clash.copy(total = 2)).canReplace)
        assertTrue(hasOwnTrash("cloudreve://my/A/x"))
        listOf("cloudreve://abc@share/x", "cloudreve://trash/x", "cloudreve://1@connected/x").forEach { assertFalse(it, hasOwnTrash(it)) }
    }
}
