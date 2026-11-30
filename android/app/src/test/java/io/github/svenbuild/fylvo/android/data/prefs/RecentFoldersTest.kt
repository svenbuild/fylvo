package io.github.svenbuild.fylvo.android.data.prefs

import org.junit.Assert.assertEquals
import org.junit.Test

class RecentFoldersTest {
    private fun add(stored: String?, name: String, id: String = name) = withRecent(stored, "cloudreve://my/$name", id)
    private fun names(stored: String?) = decodeRecent(stored).map { it.first.substringAfterLast('/') }

    @Test fun lastOneFirstAndOnlyOnce() {
        val s = listOf("a", "b", "a").fold(null as String?) { s, n -> add(s, n) }
        assertEquals(listOf("a", "b"), names(s))
    }

    @Test fun atMostFive() = assertEquals(listOf("g", "f", "e", "d", "c"), names(('a'..'g').fold(null as String?) { s, n -> add(s, "$n") }))

    @Test fun aMovedOrReplacedFolderIsListedOnce() {
        assertEquals(listOf("new"), names(add(add(null, "old", "1"), "new", "1")))
        assertEquals(listOf("cloudreve://my/a" to "2"), decodeRecent(add(add(null, "a", "1"), "a", "2")))
    }

    @Test fun onlyFoldersBelowMyFilesWithAnId() =
        assertEquals(emptyList<Any>(), decodeRecent("cloudreve://abc@share/x 1\ncloudreve://my 2\ncloudreve://my/a\n\ncloudreve://my/a "))
}
