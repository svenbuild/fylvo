package io.github.svenbuild.fylvo.android.ui.preview

import okhttp3.OkHttpClient
import okhttp3.Request
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertThrows
import org.junit.Test
import java.io.IOException
import java.net.InetAddress
import java.net.ServerSocket
import kotlin.concurrent.thread

class StoppableDownloadTest {
    private val client = OkHttpClient.Builder().addInterceptor(StoppableDownload.interceptor).build()

    /** Sends the start of a picture and then nothing more. */
    private fun withServer(test: (Request.Builder) -> Unit) = ServerSocket(0, 1, InetAddress.getByName("127.0.0.1")).use { server ->
        thread(isDaemon = true) {
            runCatching {
                val phone = server.accept()
                phone.getOutputStream().write("HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\nstart".toByteArray())
                phone.getInputStream().readBytes()
            }
        }
        test(Request.Builder().url("http://127.0.0.1:${server.localPort}/photo.jpg"))
    }

    @Test(timeout = 5_000) fun endsAnAnswerThatHasBegun() = withServer { request ->
        val download = StoppableDownload(1000)
        client.newCall(request.tag(StoppableDownload::class.java, download).build()).execute().use { response ->
            val body = response.body!!.source()
            assertEquals("start", body.readUtf8(5))
            thread { Thread.sleep(100); download.stop() }
            assertThrows(IOException::class.java) { body.readByte() }
        }
    }

    /** As an error: Coil never hears of the end of a cancelled call. */
    @Test(timeout = 5_000) fun refusesAnAnswerLargerThanAllowed() = withServer { request ->
        val call = client.newCall(request.tag(StoppableDownload::class.java, StoppableDownload(999)).build())
        assertThrows(IOException::class.java) { call.execute() }
        assertFalse(call.isCanceled())
    }

    @Test(timeout = 5_000) fun neverBeginsOnceStopped() = withServer { request ->
        val download = StoppableDownload(1000).apply { stop() }
        assertThrows(IOException::class.java) {
            client.newCall(request.tag(StoppableDownload::class.java, download).build()).execute()
        }
    }
}
