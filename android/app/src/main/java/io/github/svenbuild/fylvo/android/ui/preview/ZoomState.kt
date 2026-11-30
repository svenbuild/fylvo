package io.github.svenbuild.fylvo.android.ui.preview

import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size

/**
 * Fylvo: how far a page list is zoomed in ([scale], 1 to [MAX]) and where its top left corner lies
 * in the viewport ([offset], never leaving a gap at the edges). Drawn with the origin top left.
 */
data class ZoomState(val scale: Float = 1f, val offset: Offset = Offset.Zero) {
    /** Zoomed by [factor] around [centroid], which stays under the fingers. */
    fun zoomedBy(factor: Float, centroid: Offset, viewport: Size): ZoomState {
        val next = (scale * factor).coerceIn(1f, MAX)
        return ZoomState(next, clamp(centroid - (centroid - offset) * (next / scale), next, viewport))
    }

    /** Moved by [pan]; second: how much of the vertical move is left for the list to scroll. */
    fun movedBy(pan: Offset, viewport: Size): Pair<ZoomState, Float> {
        val wanted = offset + pan
        val next = clamp(wanted, scale, viewport)
        return copy(offset = next) to (wanted.y - next.y)
    }

    private fun clamp(o: Offset, scale: Float, viewport: Size) = Offset(
        o.x.coerceIn(-viewport.width * (scale - 1f), 0f),
        o.y.coerceIn(-viewport.height * (scale - 1f), 0f),
    )

    companion object {
        const val MAX = 5f
    }
}
