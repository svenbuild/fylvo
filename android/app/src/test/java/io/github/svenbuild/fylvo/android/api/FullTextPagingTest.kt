package io.github.svenbuild.fylvo.android.api

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test

class FullTextPagingTest {
    @Test
    fun `a search engine that tells the next page leads, the hits do not count`() {
        assertEquals("12", FullTextResult(next = 12).nextToken(isMore = false))
        assertNull(FullTextResult(next = 0).nextToken(isMore = true))
    }

    @Test
    fun `without it the number of hits counts`() {
        assertEquals("more", FullTextResult().nextToken(isMore = true))
        assertNull(FullTextResult().nextToken(isMore = false))
    }
}
