package io.github.svenbuild.fylvo.android.ui.preview

import androidx.compose.ui.geometry.Offset
import androidx.compose.ui.geometry.Size
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

class ZoomStateTest {
    private val view = Size(100f, 200f)

    @Test fun thePointUnderTheFingersStays() {
        val z = ZoomState().zoomedBy(2f, Offset(50f, 100f), view)
        assertEquals(ZoomState(2f, Offset(-50f, -100f)), z)
        val again = z.zoomedBy(1.5f, Offset(20f, 40f), view)
        // The content point under (20, 40) is the same before and after.
        assertEquals((20f + 50f) / 2f, (20f - again.offset.x) / again.scale, 0.01f)
    }

    @Test fun neverSmallerThanThePageOrLargerThanTheLimit() {
        val small = ZoomState(1.2f, Offset(-20f, 0f)).zoomedBy(0.1f, Offset(50f, 50f), view)
        assertEquals(1f, small.scale)
        assertEquals(0f, small.offset.getDistance(), 0f)
        assertEquals(ZoomState.MAX, ZoomState().zoomedBy(100f, Offset.Zero, view).scale)
    }

    @Test fun noGapAtTheEdges() {
        val (z, rest) = ZoomState(2f, Offset(-10f, -10f)).movedBy(Offset(50f, 5f), view)
        assertEquals(Offset(0f, -5f), z.offset)
        assertEquals(0f, rest, 0f)
    }

    @Test fun whatIsLeftScrollsThePages() {
        assertEquals(20f, ZoomState(2f, Offset(0f, -10f)).movedBy(Offset(0f, 30f), view).second, 0.01f)
        assertEquals(-30f, ZoomState(2f, Offset(0f, -200f)).movedBy(Offset(0f, -30f), view).second, 0.01f)
        assertEquals(-30f, ZoomState().movedBy(Offset(0f, -30f), view).second, 0.01f)
    }

    @Test fun sharperPagesStayWithinTheMemoryLimit() {
        assertEquals(1000, sharpWidth(1000, 0.7f, 1))
        assertEquals(2000, sharpWidth(1000, 0.7f, 2))
        val w = sharpWidth(1440, 0.7f, 3)
        assertTrue(w in 1440..(1440 * 3) && w * (w / 0.7f) <= 9_100_000f)
        // A page far longer than wide is drawn as before, never smaller.
        assertEquals(1440, sharpWidth(1440, 0.05f, 3))
    }
}
