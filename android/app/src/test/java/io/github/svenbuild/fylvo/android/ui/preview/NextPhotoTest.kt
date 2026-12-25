package io.github.svenbuild.fylvo.android.ui.preview

import android.app.Application
import android.net.ConnectivityManager
import android.net.NetworkInfo
import android.os.Looper
import androidx.work.Configuration
import androidx.work.WorkManager
import coil.Coil
import coil.ImageLoader
import coil.disk.DiskCache
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.FavoritesStore
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.data.ViewSettings
import io.github.svenbuild.fylvo.android.data.offline.OfflineEdits
import io.github.svenbuild.fylvo.android.data.offline.OfflineManager
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import io.github.svenbuild.fylvo.android.waitUntil
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.launch
import kotlinx.coroutines.runBlocking
import okhttp3.OkHttpClient
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.shadows.ShadowNetworkInfo
import java.net.Socket
import java.time.Duration
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.CountDownLatch

/** The photo loaded ahead, opened while it is still on its way. The phone's clock is moved by hand. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class NextPhotoTest {
    private val context = RuntimeEnvironment.getApplication()
    private val file = FileObject(id = "p", name = "photo.jpg", path = "cloudreve://my/photo.jpg", size = SIZE.toLong(), primaryEntity = "v")
    private val scope = CoroutineScope(Dispatchers.Main + Job())
    private val downloads = CopyOnWriteArrayList<Socket>()
    private val ended = CountDownLatch(1)
    /** Sends the start of the photo's answer; the test sends the rest. */
    private val server = FakeServer({ request, phone ->
        ("photo.jpg" in request && request.startsWith("GET")).also {
            if (it) {
                phone.getOutputStream().write("HTTP/1.1 200 OK\r\nContent-Length: $SIZE\r\n\r\n".toByteArray())
                downloads += phone
                ended.await()
            }
        }
    }) { _, _ -> """{"code":0,"data":{"urls":[{"url":"http://127.0.0.1/photo.jpg"}]}}""" }
    private val nextPhoto = NextPhoto(scope)

    @Before fun start() {
        @Suppress("DEPRECATION")
        shadowOf(context.getSystemService(ConnectivityManager::class.java)).apply {
            setActiveNetworkInfo(ShadowNetworkInfo.newInstance(NetworkInfo.DetailedState.CONNECTED, ConnectivityManager.TYPE_WIFI, 0, true, NetworkInfo.State.CONNECTED))
            setRestrictBackgroundStatus(ConnectivityManager.RESTRICT_BACKGROUND_STATUS_DISABLED)
        }
        Coil.setImageLoader(
            ImageLoader.Builder(context)
                .okHttpClient(OkHttpClient.Builder().addInterceptor(StoppableDownload.interceptor).build())
                .diskCache(DiskCache.Builder().directory(context.cacheDir.resolve("photos")).maxSizeBytes(1_000_000).build())
                .build(),
        )
        runCatching { WorkManager.initialize(context, Configuration.Builder().build()) }
        val session = SessionManager(context)
        runBlocking { session.saveServerUrl(server.url) }
        val repo = FileRepository(ApiClient(session))
        val offline = OfflineManager(context, session, FavoritesStore(context))
        nextPhoto.load(context, file, FilesViewModel(repo, offline, OfflineEdits(context, offline, repo), ViewSettings(context), WorkManager.getInstance(context), onSessionExpired = {}))
        waitUntil("the download") { downloads.size == 1 }
    }

    @After fun stop() {
        scope.cancel()
        ended.countDown()
        server.close()
        Coil.reset()
    }

    private fun send(bytes: Int) {
        downloads.single().getOutputStream().write(ByteArray(bytes))
        Thread.sleep(200) // Until the phone has read them.
    }
    private fun pass(seconds: Long) = shadowOf(Looper.getMainLooper()).idleFor(Duration.ofSeconds(seconds))
    private fun stopped(): Boolean = runCatching {
        downloads.single().apply { soTimeout = 200 }.getInputStream().let { while (it.read() >= 0) Unit }
    }.exceptionOrNull() !is java.net.SocketTimeoutException

    @Test fun aSlowDownloadIsNotStartedAgain() {
        val open = scope.launch { nextPhoto.await(file) }
        repeat(5) {
            send(1)
            pass(20)
        }
        assertFalse("given up while bytes arrive", open.isCompleted)
        assertFalse(stopped())
        send(SIZE - 5)
        waitUntil("the whole photo") { open.isCompleted }
        assertEquals(SIZE.toLong(), context.cacheDir.resolve("photos").walk().filter { it.extension == "1" }.sumOf { it.length() })
    }

    @Test fun aStuckDownloadIsGivenUp() {
        val open = scope.launch { nextPhoto.await(file) }
        pass(20)
        send(1)
        pass(25)
        assertFalse(open.isCompleted)
        pass(10)
        assertTrue(open.isCompleted)
        assertTrue(stopped())
    }

    private companion object {
        const val SIZE = 1000
    }
}
