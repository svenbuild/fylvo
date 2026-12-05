package io.github.svenbuild.fylvo.android.data

import io.github.svenbuild.fylvo.android.api.ArchiveEntry
import org.junit.Assert.assertEquals
import org.junit.Assert.assertTrue
import org.junit.Test

/** Fylvo 1.6: archives (design/android-parity-plan.md, 11). */
class ArchiveTest {

    @Test fun browsingAnArchive() {
        val entries = listOf(
            ArchiveEntry("Projekte/plan.txt", 11),
            ArchiveEntry("Projekte/Sub/x.md", 3),
            ArchiveEntry("readme.txt", 5),
            ArchiveEntry("Leer/", 0, isDirectory = true),
        )
        assertEquals(listOf("Leer", "Projekte", "readme.txt"), ArchiveRepository.childrenOf(entries, "").map { it.name })
        assertTrue(ArchiveRepository.childrenOf(entries, "").first { it.name == "Projekte" }.isDirectory)
        assertEquals(listOf("Projekte/Sub", "Projekte/plan.txt"), ArchiveRepository.childrenOf(entries, "Projekte").map { it.name })
        assertEquals(emptyList<String>(), ArchiveRepository.childrenOf(entries, "Leer").map { it.name })
    }
}
