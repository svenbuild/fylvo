package io.github.svenbuild.fylvo.android.data

import org.junit.Assert.assertEquals
import org.junit.Test

class PlaybackPositionsTest {
    private val minute = 60_000L

    @Test fun goesOnInTheMiddleOfALongVideo() =
        assertEquals(7 * minute, PlaybackPositions.resumePosition(7 * minute, 10 * minute))

    @Test fun startsAgainInTheLastFivePercent() {
        assertEquals(0L, PlaybackPositions.resumePosition(96 * minute, 100 * minute))
        assertEquals(94 * minute, PlaybackPositions.resumePosition(94 * minute, 100 * minute))
    }

    @Test fun shortVideosAndTheVeryStartAreNotRemembered() {
        assertEquals(0L, PlaybackPositions.resumePosition(minute, 2 * minute - 1))
        assertEquals(0L, PlaybackPositions.resumePosition(2_000, 10 * minute))
    }
}
