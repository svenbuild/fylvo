package io.github.svenbuild.fylvo.android

import android.os.Looper
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.launch
import org.junit.Assert.assertTrue
import org.robolectric.Shadows.shadowOf
import org.robolectric.android.controller.ActivityController
import java.net.ServerSocket
import java.net.Socket
import java.util.concurrent.CopyOnWriteArrayList
import kotlin.concurrent.thread

/**
 * A server on this machine: answers each request with what [answer] says for "METHOD path" and its body,
 * unless [take] answers it on the connection itself and returns true.
 */
class FakeServer(private val take: (request: String, connection: Socket) -> Boolean = { _, _ -> false }, private val answer: (request: String, body: String) -> String) : AutoCloseable {
    private val socket = ServerSocket(0, 50, java.net.InetAddress.getByName("127.0.0.1"))
    val url = "http://127.0.0.1:${socket.localPort}"
    /** Every request as "METHOD path" and its body. */
    val requests = CopyOnWriteArrayList<Pair<String, String>>()

    init {
        thread(isDaemon = true) { runCatching { while (true) socket.accept().let { s -> thread(isDaemon = true) { s.use(::serve) } } } }
    }

    private fun serve(s: Socket) {
        val input = s.getInputStream()
        val head = StringBuilder()
        while (!head.endsWith("\r\n\r\n")) head.append(input.read().also { if (it < 0) return }.toChar())
        val length = Regex("(?i)content-length: (\\d+)").find(head)?.groupValues?.get(1)?.toInt() ?: 0
        val body = ByteArray(length).also { java.io.DataInputStream(input).readFully(it) }.decodeToString()
        val request = java.net.URLDecoder.decode(head.lineSequence().first().substringBeforeLast(' '), "UTF-8")
        if (take(request, s)) return
        val text = answer(request, body).toByteArray()
        requests += request to body
        s.getOutputStream().apply {
            write("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: ${text.size}\r\nConnection: close\r\n\r\n".toByteArray())
            write(text)
            flush()
        }
    }

    override fun close() = socket.close()
}

/** Runs the main thread until [condition] holds (Robolectric). */
fun waitUntil(what: String, condition: () -> Boolean) {
    val end = System.currentTimeMillis() + 10_000
    while (!condition() && System.currentTimeMillis() < end) {
        shadowOf(Looper.getMainLooper()).idleFor(java.time.Duration.ofMillis(20))
        Thread.sleep(5)
    }
    assertTrue(what, condition())
}

/**
 * Ends [screens] and waits for what they still save. Cut off half-way, it would hold the stored session, and every
 * later test would wait for it for ever.
 */
fun endScreens(app: FylvoApp, screens: List<ActivityController<*>>) {
    screens.forEach { if (!it.get().isDestroyed) runCatching { it.destroy() } }
    // Its turn comes after what a screen has begun.
    val saved = CoroutineScope(Dispatchers.IO).launch { app.settleKept() }
    waitUntil("the screens have saved") { saved.isCompleted }
}
