package io.github.svenbuild.fylvo.android.ui.files

import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.FakeKeystore
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.ShownScreen
import io.github.svenbuild.fylvo.android.waitUntil
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = FylvoApp::class)
class TasksPageTest {
    private val app get() = RuntimeEnvironment.getApplication() as FylvoApp
    private val server = FakeServer { request, _ ->
        when {
            request.startsWith("GET /api/v4/workflow") ->
                """{"code":0,"data":{"tasks":[{"id":"t1","status":"completed","type":"connected_copy","summary":{"props":{"connected_copy":{"storage":"s1","name":"Drive"}}}}]}}"""
            request.startsWith("GET /api/v4/fylvo/connected") ->
                """{"code":0,"data":{"available":true,"allowed":true,"storages":[{"id":"s1","provider":"drive","name":"Drive","status":"ok","uri":"cloudreve://s1@connected"}]}}"""
            else -> """{"code":50001,"msg":"database"}"""
        }
    }

    @After fun stop() = server.close()

    @Test fun aFailedDisconnectIsReported() {
        FakeKeystore.install()
        runCatching { WorkManager.initialize(app, Configuration.Builder().build()) }
        runBlocking {
            app.sessionManager.saveServerUrl(server.url)
            app.sessionManager.saveSession("access", "refresh", System.currentTimeMillis() + 3_600_000, "a@example.com", "A", "u1")
        }
        val messages = mutableListOf<String>()
        ShownScreen { TasksPage(onBack = {}, bottomBar = {}, onOpenFolder = {}, onMessage = { messages += it }) }.use { screen ->
            screen.press(app.getString(R.string.move_in_disconnect))
            screen.press(app.getString(R.string.disconnect))
            waitUntil("asked the server") { server.requests.any { it.first.startsWith("DELETE") } }
            waitUntil("the message") { messages.isNotEmpty() }
            assertEquals(1, messages.size)
        }
    }
}
