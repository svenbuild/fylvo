package io.github.svenbuild.fylvo.android.api

import io.github.svenbuild.fylvo.android.data.ApiException
import io.github.svenbuild.fylvo.android.data.OverviewResult
import io.github.svenbuild.fylvo.android.data.overviewOf
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction
import io.github.svenbuild.fylvo.android.ui.files.SelectionContext
import io.github.svenbuild.fylvo.android.ui.files.selectionActions
import kotlinx.serialization.json.Json
import kotlinx.serialization.serializer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import retrofit2.Response

/** Fylvo: the example answers of connected storages through the app's real decoder. */
class ConnectedAnswersTest {
    private val json = Json { ignoreUnknownKeys = true; coerceInputValues = true }

    private fun text(name: String) = javaClass.classLoader!!.getResource("connected/$name.json")!!.readText()
    private inline fun <reified T> example(name: String): ApiResponse<T> = decodeApiResponse(json, serializer<T>(), text(name))

    @Test
    fun overviewWithStoragesAndStates() {
        val o = example<ConnectedOverview>("storages").data!!
        assertTrue(o.available && o.allowed)
        assertEquals(2, o.providers.size)
        assertTrue(o.storages[0].ok)
        assertTrue(o.storages[1].needsReconnect)
        assertEquals("cloudreve://${o.storages[0].id}@connected", o.storages[0].uri)
        val empty = example<ConnectedOverview>("storages-not-set-up").data!!
        assertTrue(empty.storages.isEmpty())
        assertFalse(empty.providers.any { it.configured })
    }

    @Test
    fun listingPagesWithACursor() {
        val root = example<ListFileResponse>("list-root").data!!
        assertTrue(root.pagination.isCursor)
        assertNull(root.pagination.nextToken)
        assertEquals(1, root.connected?.omitted)
        assertTrue(root.connected!!.readOnly)
        assertFalse(root.connected!!.thumbnails)

        val first = example<ListFileResponse>("list-page-1").data!!
        assertTrue(first.pagination.nextToken!!.isNotEmpty())
        assertEquals(0, first.connected?.omitted)
        val second = example<ListFileResponse>("list-page-2").data!!
        assertEquals(listOf("c.pdf", "d.pdf"), second.files.map { it.name })
        assertTrue(second.pagination.nextToken!!.isNotEmpty())
        assertTrue(second.pagination.nextToken != first.pagination.nextToken)
        // Every row of a connected storage has thumbnails off: the app never asks for one.
        assertTrue((root.files + first.files + second.files).filter { !it.isFolder }.none { it.mayHaveThumbnail })
    }

    @Test
    fun errorsKeepTheirReason() {
        val ambiguous = example<FileObject>("error-item-ambiguous")
        assertEquals(40925, ambiguous.code)
        assertEquals("ambiguous", ambiguous.reason)
        val reconnect = example<ListFileResponse>("error-reconnect")
        assertEquals(40921, reconnect.code)
        assertNull(reconnect.reason)
        assertEquals(40926, example<ListFileResponse>("error-listing-gone").code)
        // POST /file/url answers one failure as a batch; the reason of the entry is kept.
        val batch = example<FileUrlResponse>("error-url-batch")
        assertEquals(40081, batch.code)
        assertEquals(listOf(40925), batch.innerCodes)
        assertEquals("ambiguous", batch.reason)
    }

    private fun envelope(status: Int, body: String): Response<ApiResponse<ConnectedOverview>> {
        val media = "application/json".toMediaType()
        return if (status in 200..299) Response.success(status, decodeApiResponse(json, serializer<ConnectedOverview>(), body))
        else Response.error(status, body.toResponseBody(media))
    }

    @Test
    fun serverWithoutTheFeatureShowsNothing() {
        assertEquals(OverviewResult.Missing, overviewOf(envelope(404, "404 page not found")))
        assertEquals(OverviewResult.Missing, overviewOf(envelope(200, """{"code":404,"msg":"Not found"}""")))
        assertEquals(OverviewResult.Failed, overviewOf(envelope(502, "Bad gateway")))
        assertEquals(OverviewResult.Failed, overviewOf(envelope(200, """{"code":50001,"msg":"x"}""")))
        val found = overviewOf(envelope(200, text("storages")))
        assertTrue(found is OverviewResult.Found && found.overview.storages.size == 2)
        try {
            overviewOf(envelope(200, """{"code":401,"msg":"Login required"}"""))
            fail("expected login required")
        } catch (e: ApiException) {
            assertEquals(ApiException.CODE_LOGIN_REQUIRED, e.code)
        }
    }

    @Test
    fun selectionOffersDownloadAndDetailsOnly() {
        val root = example<ListFileResponse>("list-root").data!!
        val ctx = SelectionContext(connected = true)
        val notes = root.files.single { it.name == "notes.txt" }
        val one = selectionActions(listOf(notes), ctx)
        // Read only (no write bits): download, send and details.
        assertEquals(listOf(SelectionAction.DOWNLOAD), one.quick)
        assertEquals(listOf(SelectionAction.SELECT_ALL, SelectionAction.DETAILS, SelectionAction.SEND), one.menu)
        // A folder or a duplicate in the selection: nothing to download.
        val mixed = selectionActions(root.files, ctx)
        assertTrue(mixed.quick.isEmpty())
        assertEquals(listOf(SelectionAction.SELECT_ALL), mixed.menu)
    }
}
