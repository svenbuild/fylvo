package io.github.svenbuild.fylvo.android.ui.preview

import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.R

import android.graphics.Bitmap
import android.graphics.pdf.PdfRenderer
import android.os.ParcelFileDescriptor
import androidx.compose.foundation.Image
import androidx.compose.foundation.background
import androidx.compose.foundation.gestures.detectTapGestures
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.PaddingValues
import androidx.compose.foundation.layout.aspectRatio
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.graphics.asImageBitmap
import androidx.compose.ui.input.pointer.pointerInput
import androidx.compose.ui.layout.ContentScale
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalDensity
import androidx.compose.ui.unit.dp
import androidx.core.graphics.createBitmap
import androidx.compose.animation.core.AnimationState
import androidx.compose.animation.core.animateDecay
import androidx.compose.animation.core.exponentialDecay
import androidx.compose.foundation.gestures.awaitEachGesture
import androidx.compose.foundation.gestures.awaitFirstDown
import androidx.compose.foundation.gestures.calculateCentroid
import androidx.compose.foundation.gestures.calculatePan
import androidx.compose.foundation.gestures.calculateZoom
import androidx.compose.foundation.lazy.rememberLazyListState
import androidx.compose.runtime.derivedStateOf
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.draw.clipToBounds
import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import androidx.compose.ui.graphics.TransformOrigin
import androidx.compose.ui.graphics.graphicsLayer
import androidx.compose.ui.input.pointer.PointerEventPass
import androidx.compose.ui.input.pointer.util.VelocityTracker
import androidx.compose.ui.unit.toSize
import kotlinx.coroutines.Job
import kotlinx.coroutines.awaitCancellation
import kotlinx.coroutines.ensureActive
import kotlinx.coroutines.launch
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import java.io.File

/**
 * Renders the PDF with the platform [PdfRenderer] after downloading it to
 * cache: one bitmap per page, rendered lazily at screen width as the user
 * scrolls. Good enough for payslips and tickets; heavy documents still
 * have "Open with another app". Fylvo: pinch or double tap zooms in; the
 * pages on screen are then drawn again sharper.
 */
@Composable
fun PdfPreview(file: FileObject, viewModel: FilesViewModel, active: Boolean, load: Boolean, onLoaded: () -> Unit, onTap: () -> Unit) {
    val (local, progress, error) = rememberLocalCopy(file, viewModel, load, onLoaded)
    if (local == null) {
        if (error != null) FullWidthError(error) else if (active) LoadingOverlay(progress)
        return
    }
    PdfPages(local, onTap)
}

@Composable
private fun PdfPages(local: File, onTap: () -> Unit) {
    val opened by produceState<Result<PdfDocument>?>(initialValue = null, local) {
        // Closed also when the preview goes while it is being opened (its result is dropped then).
        var document: Result<PdfDocument>? = null
        try {
            withContext(Dispatchers.IO) { document = PdfDocument.open(local) }
            value = document
            awaitCancellation()
        } finally {
            document?.getOrNull()?.close()
        }
    }
    val result = opened
    if (result == null) {
        LoadingOverlay(null)
        return
    }
    val document = result.getOrNull()
    if (document == null) {
        FullWidthError(stringResource(R.string.pdf_read_failed))
        return
    }
    val widthPx = with(LocalDensity.current) { (LocalConfiguration.current.screenWidthDp.dp - 24.dp).roundToPx() }
    val list = rememberLazyListState()
    val scope = rememberCoroutineScope()
    var zoom by remember(document) { mutableStateOf(ZoomState()) }
    // Sharper in steps, so a pinch does not draw the pages at every move.
    val sharpness by remember(document) { derivedStateOf { if (zoom.scale < 1.3f) 1 else if (zoom.scale < 2.5f) 2 else 3 } }
    val fling = remember(document) { arrayOfNulls<Job>(1) }

    fun move(pan: Offset, viewport: Size) {
        val (next, rest) = zoom.movedBy(pan, viewport)
        zoom = next
        // What the zoomed picture cannot move any further scrolls the pages.
        if (rest != 0f) list.dispatchRawDelta(-rest / zoom.scale)
    }

    LazyColumn(
        Modifier
            .fillMaxSize()
            .pointerInput(document) {
                detectTapGestures(
                    onTap = { onTap() },
                    onDoubleTap = { at -> zoom = if (zoom.scale > 1f) ZoomState() else zoom.zoomedBy(2.5f, at, size.toSize()) },
                )
            }
            // Before the list and the pager: two fingers zoom, and one finger moves the zoomed page.
            // Unzoomed, one finger scrolls the list and swipes to the next file as before.
            .pointerInput(document) {
                awaitEachGesture {
                    awaitFirstDown(requireUnconsumed = false, pass = PointerEventPass.Initial)
                    fling[0]?.cancel()
                    val velocity = VelocityTracker()
                    val viewport = size.toSize()
                    var moved = Offset.Zero
                    var active = false
                    var pinched = false
                    while (true) {
                        val event = awaitPointerEvent(PointerEventPass.Initial)
                        val fingers = event.changes.count { it.pressed }
                        if (fingers == 0) break
                        moved += event.calculatePan()
                        if (fingers > 1) pinched = true
                        if (pinched || (zoom.scale > 1f && moved.getDistance() > viewConfiguration.touchSlop)) active = true
                        if (!active) continue
                        val centroid = event.calculateCentroid(useCurrent = false)
                        if (fingers > 1 && centroid != Offset.Unspecified) zoom = zoom.zoomedBy(event.calculateZoom(), centroid, viewport)
                        move(event.calculatePan(), viewport)
                        event.changes.firstOrNull { it.pressed }?.let { velocity.addPosition(it.uptimeMillis, it.position) }
                        event.changes.forEach { it.consume() }
                    }
                    if (active && !pinched) {
                        val speed = velocity.calculateVelocity()
                        fling[0] = scope.launch {
                            var last = 0f
                            AnimationState(initialValue = 0f, initialVelocity = speed.y).animateDecay(exponentialDecay()) {
                                move(Offset(0f, value - last), viewport)
                                last = value
                            }
                        }
                    }
                }
            }
            .clipToBounds()
            .graphicsLayer {
                transformOrigin = TransformOrigin(0f, 0f)
                scaleX = zoom.scale
                scaleY = zoom.scale
                translationX = zoom.offset.x
                translationY = zoom.offset.y
            },
        state = list,
        contentPadding = PaddingValues(start = 12.dp, end = 12.dp, top = chromeTopPadding(), bottom = 24.dp),
        verticalArrangement = Arrangement.spacedBy(12.dp),
    ) {
        items(document.pageCount) { index ->
            val ratio = document.aspectRatio(index)
            // The picture so far stays until the sharper one is drawn.
            val bitmap by produceState<Bitmap?>(initialValue = null, index, widthPx, sharpness) {
                document.render(index, sharpWidth(widthPx, ratio, sharpness))?.let { value = it }
            }
            Box(
                Modifier
                    .fillMaxWidth()
                    .aspectRatio(ratio)
                    .clip(RoundedCornerShape(8.dp))
                    .background(Color.White),
            ) {
                bitmap?.let {
                    Image(it.asImageBitmap(), contentDescription = stringResource(R.string.page_n, index + 1), contentScale = ContentScale.FillWidth, modifier = Modifier.fillMaxSize())
                }
            }
        }
    }
}

/** The width a page is drawn at: [sharpness] times [widthPx], but at most [MAX_PAGE_PIXELS] in all. */
internal fun sharpWidth(widthPx: Int, ratio: Float, sharpness: Int): Int =
    if (sharpness == 1) widthPx
    else minOf(widthPx * sharpness, kotlin.math.sqrt(MAX_PAGE_PIXELS * ratio).toInt()).coerceAtLeast(widthPx)

private const val MAX_PAGE_PIXELS = 9_000_000f

/** Serialises access to PdfRenderer, which is not thread-safe and has one page open at a time. */
private class PdfDocument private constructor(
    private val fd: ParcelFileDescriptor,
    private val renderer: PdfRenderer,
    private val ratios: FloatArray,
) {
    private val lock = Mutex()
    private var closed = false
    val pageCount: Int get() = ratios.size

    fun aspectRatio(index: Int): Float = ratios[index]

    /** Null once the document is closed. */
    suspend fun render(index: Int, widthPx: Int): Bitmap? = withContext(Dispatchers.IO) {
        lock.withLock {
            if (closed) return@withLock null
            ensureActive()
            renderer.openPage(index).use { page ->
                val height = (widthPx.toFloat() * page.height / page.width).toInt().coerceAtLeast(1)
                createBitmap(widthPx, height).also {
                    it.eraseColor(android.graphics.Color.WHITE)
                    page.render(it, null, null, PdfRenderer.Page.RENDER_MODE_FOR_DISPLAY)
                }
            }
        }
    }

    /** After a page that is being drawn. */
    @OptIn(kotlinx.coroutines.DelicateCoroutinesApi::class)
    fun close() {
        kotlinx.coroutines.GlobalScope.launch(Dispatchers.IO) {
            lock.withLock {
                closed = true
                renderer.close()
                fd.close()
            }
        }
    }

    companion object {
        /** Reads the size of every page too: later a page may be open for drawing. Off the main thread. */
        fun open(file: File): Result<PdfDocument> = runCatching {
            val fd = ParcelFileDescriptor.open(file, ParcelFileDescriptor.MODE_READ_ONLY)
            var renderer: PdfRenderer? = null
            try {
                val opened = PdfRenderer(fd).also { renderer = it }
                val ratios = FloatArray(opened.pageCount) { i -> opened.openPage(i).use { it.width.toFloat() / it.height } }
                PdfDocument(fd, opened, ratios)
            } catch (e: Throwable) {
                runCatching { renderer?.close() }
                runCatching { fd.close() }
                throw e
            }
        }
    }
}
