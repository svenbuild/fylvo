package io.github.svenbuild.fylvo.android.ui.preview

import android.content.Context
import android.graphics.drawable.ColorDrawable
import android.net.ConnectivityManager
import coil.decode.DecodeResult
import coil.decode.Decoder
import coil.imageLoader
import coil.request.CachePolicy
import coil.request.ImageRequest
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import io.github.svenbuild.fylvo.android.ui.files.fileKey
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.launch
import kotlinx.coroutines.withContext
import kotlinx.coroutines.withTimeoutOrNull
import okhttp3.Call
import okhttp3.Interceptor
import okhttp3.ResponseBody.Companion.asResponseBody
import okio.Buffer
import okio.ForwardingSource
import okio.buffer
import java.io.IOException
import java.util.concurrent.atomic.AtomicLong

/** Fylvo: the one photo of the viewer that is loaded before it is shown. Ends with [scope]. */
internal class NextPhoto(private val scope: CoroutineScope) {
    private var key = ""
    private var job: Job? = null
    private val received = AtomicLong()

    /** Stops the download unless it is for one of [files]. */
    fun keepOnly(vararg files: FileObject?) {
        if (files.none { it != null && fileKey(it) == key }) job?.cancel()
    }

    fun load(context: Context, file: FileObject, viewModel: FilesViewModel) {
        if (key == fileKey(file) && job?.isActive == true) return
        job?.cancel()
        key = fileKey(file)
        job = scope.launch { loadNextPhoto(context, file, viewModel, received) }
    }

    /** Returns once [file] is no longer being loaded ahead (at once when it never was), or when nothing of it arrived for 30 seconds. */
    suspend fun await(file: FileObject) {
        if (key != fileKey(file)) return
        val loading = job ?: return
        var before = received.get()
        var quiet = 0
        while (quiet < 30) {
            if (withTimeoutOrNull(1_000) { loading.join() } != null) return
            val now = received.get()
            quiet = if (now == before) quiet + 1 else 0
            before = now
        }
        loading.cancel()
    }
}

/**
 * Loads the full picture of [file] into the disk cache (decoded only once it is shown), while the
 * network has no data limit and data saver is off. Counts its bytes in [received]. Cancelling stops the download.
 */
private suspend fun loadNextPhoto(context: Context, file: FileObject, viewModel: FilesViewModel, received: AtomicLong) {
    val network = context.getSystemService(ConnectivityManager::class.java)
    if (!network.isFree()) return
    // One photo never pushes out more than a tenth of the cached pictures.
    val limit = withContext(Dispatchers.IO) { context.imageLoader.diskCache?.maxSize ?: 0 } / 10
    if (file.size !in 1..limit) return
    val url = viewModel.nextPhotoUrl(file) ?: return
    if (!network.isFree()) return
    val download = StoppableDownload(limit, received)
    // Kept under its address, which the server hands out again when the photo is shown.
    val load = context.imageLoader.enqueue(
        ImageRequest.Builder(context).data(url)
            .memoryCachePolicy(CachePolicy.DISABLED)
            .decoderFactory { _, _, _ -> Decoder { DecodeResult(ColorDrawable(), isSampled = false) } }
            .tag(StoppableDownload::class.java, download)
            .build(),
    )
    try {
        while (withTimeoutOrNull(250) { load.job.await() } == null && network.isFree()) Unit
    } finally {
        load.dispose()
        download.stop()
    }
}

/** No data limit on the network in use, and no data saver. */
internal fun ConnectivityManager.isFree(): Boolean =
    !isActiveNetworkMetered && restrictBackgroundStatus == ConnectivityManager.RESTRICT_BACKGROUND_STATUS_DISABLED

/**
 * Fylvo: Coil reads an answer that has begun to its end, also when its request is cancelled; this
 * ends it, and an answer of more than [limit] bytes, or of unknown size, too. The bytes that arrive are added to [received].
 */
internal class StoppableDownload(private val limit: Long, private val received: AtomicLong = AtomicLong()) {
    private var call: Call? = null
    private var stopped = false

    @Synchronized fun stop() {
        stopped = true
        call?.cancel()
    }

    @Synchronized private fun begin(call: Call) {
        this.call = call
        if (stopped) call.cancel()
    }

    companion object {
        /** Connects the requests tagged with a [StoppableDownload] to it. */
        val interceptor = Interceptor { chain ->
            val download = chain.request().tag(StoppableDownload::class.java)
            download?.begin(chain.call())
            val response = chain.proceed(chain.request())
            val body = response.body
            if (download == null || body == null) return@Interceptor response
            // An error, not stop(): Coil waits for ever for the answer of a cancelled call.
            if (body.contentLength() !in 0..download.limit) response.use { throw IOException("Too large to load ahead") }
            val counted = object : ForwardingSource(body.source()) {
                override fun read(sink: Buffer, byteCount: Long) = super.read(sink, byteCount).also { if (it > 0) download.received.addAndGet(it) }
            }
            response.newBuilder().body(counted.buffer().asResponseBody(body.contentType(), body.contentLength())).build()
        }
    }
}
