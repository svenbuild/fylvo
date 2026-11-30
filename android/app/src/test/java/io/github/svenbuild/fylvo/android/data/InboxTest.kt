package io.github.svenbuild.fylvo.android.data

import android.app.Application
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.InboxItem
import io.github.svenbuild.fylvo.android.api.TaskItem
import io.github.svenbuild.fylvo.android.api.TaskSummary
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.JsonObject
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Fylvo: news of others, people to share with, and where a finished archive task leads. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class InboxTest {
    private var answer = """{"code":404}"""
    private val server = FakeServer { _, _ -> answer }
    private val session by lazy { SessionManager(RuntimeEnvironment.getApplication()).also { runBlocking { it.saveServerUrl(server.url) } } }
    private val api by lazy { ApiClient(session) }
    private val inbox by lazy { Inbox(RuntimeEnvironment.getApplication(), api, session) }

    @After fun stop() = server.close()

    private fun says(now: String, vararg items: String) { answer = """{"code":0,"data":{"now":"$now","items":[${items.joinToString(",")}]}}""" }
    private fun share(id: String, at: String) = """{"kind":"share","id":"$id","at":"$at","who":"Anna","name":"Fotos","uri":"cloudreve://$id@share","count":1}"""
    private fun upload(at: String, count: Int, who: String) = """{"kind":"upload","id":"up","at":"$at","who":"$who","name":"Belege","uri":"cloudreve://my/Belege","count":$count}"""

    @Test fun newThingsAreMarkedUntilTheFolderIsOpened() = runBlocking {
        says("T1")
        assertEquals(0, inbox.check().size)
        says("T2", share("s1", "a"))
        assertEquals(listOf("s1"), inbox.check().map { it.id })
        assertTrue(server.requests.last().first.endsWith("since=T1"))
        // The same once more (an answer that got lost): not new again.
        assertEquals(0, inbox.check().size)
        assertEquals(1, inbox.unread.first().size)
        inbox.seen("cloudreve://my/Other")
        assertEquals(1, inbox.unread.first().size)
        inbox.seen("cloudreve://s1@share")
        assertEquals(0, inbox.unread.first().size)
        Unit
    }

    @Test fun uploadsIntoOneFolderAreOneLine() {
        fun item(at: String, n: Int, who: String) = InboxItem(InboxItem.UPLOAD, "up", at, who, "Belege", "cloudreve://my/Belege", n)
        assertEquals(listOf(item("b", 5, "Anna")), Inbox.merged(listOf(item("a", 2, "Anna")), listOf(item("b", 3, "Anna"))))
        assertEquals(listOf(item("b", 5, "")), Inbox.merged(listOf(item("a", 2, "Anna")), listOf(item("b", 3, "Ben"))))
    }

    @Test fun anOlderServerOrAnEndedSessionGivesNothing() = runBlocking {
        assertEquals(0, inbox.check().size)
        says("T2", upload("a", 1, ""))
        session.endGeneration()
        assertEquals(0, inbox.check().size)
        assertEquals(0, inbox.unread.first().size)
    }

    @Test fun contactsOfAnOlderServerAreNone() = runBlocking {
        val shares = ShareRepository(api, session)
        assertEquals(0, shares.contacts().size)
        answer = """{"code":0,"data":[{"id":"u2","nickname":"Ben"}]}"""
        assertEquals(listOf("Ben"), shares.contacts().map { it.nickname })
    }

    @Test fun requestingFilesMakesOneLimitedLinkAndUsesItAgain() = runBlocking {
        var shared = ""
        val requests = mutableListOf<String>()
        FakeServer { request, body ->
            requests += body
            if (request.startsWith("PUT /api/v4/share")) """{"code":0,"data":"https://x/s/new"}"""
            else """{"code":0,"data":{"id":"f","name":"A","path":"cloudreve://my/A","extended_info":{"shares":[$shared]}}}"""
        }.use { own ->
            session.saveServerUrl(own.url)
            val shares = ShareRepository(api, session)
            val folder = FileObject(type = 1, id = "f", name = "A", path = "cloudreve://my/A", owned = true)
            assertEquals("https://x/s/new", shares.requestFiles(folder))
            assertTrue(requests.last(), """"upload_limit":21474836480""" in requests.last() && """"hide_content":true""" in requests.last() && """"allow_upload":true""" in requests.last())
            // A link that shows the folder, or has another limit, is never handed out as one.
            shared = """{"id":"1","url":"https://x/s/open","allow_upload":true,"upload_limit":21474836480},{"id":"2","url":"https://x/s/big","allow_upload":true,"hide_content":true}"""
            assertEquals("https://x/s/new", shares.requestFiles(folder))
            shared = """{"id":"3","url":"https://x/s/before","allow_upload":true,"hide_content":true,"upload_limit":21474836480}"""
            assertEquals("https://x/s/before", shares.requestFiles(folder))
            // Full: nobody could upload with it any more.
            shared = """{"id":"3","url":"https://x/s/before","allow_upload":true,"hide_content":true,"upload_limit":21474836480,"uploaded":21474836480}"""
            assertEquals("https://x/s/new", shares.requestFiles(folder))
        }
    }

    @Test fun whereAFinishedTaskLeads() {
        fun task(type: String, status: String, dst: String) = TaskItem(
            id = "t", type = type, status = status, summary = TaskSummary(props = JsonObject(mapOf("dst" to JsonPrimitive(dst)))),
        )
        assertEquals("cloudreve://my/A", ArchiveRepository.resultFolder(task("extract_archive", "completed", "cloudreve://my/A")))
        assertEquals("cloudreve://my/A", ArchiveRepository.resultFolder(task("create_archive", "completed", "cloudreve://my/A/x.zip")))
        assertEquals(null, ArchiveRepository.resultFolder(task("create_archive", "error", "cloudreve://my/A/x.zip")))
        assertEquals(null, ArchiveRepository.resultFolder(task("relocate", "completed", "cloudreve://my/A")))
    }
}
