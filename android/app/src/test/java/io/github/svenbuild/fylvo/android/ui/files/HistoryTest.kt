package io.github.svenbuild.fylvo.android.ui.files

import io.github.svenbuild.fylvo.android.api.EntityDto
import io.github.svenbuild.fylvo.android.api.ExtendedInfo
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.HistoryRepository
import org.junit.Assert.assertEquals
import org.junit.Test

/** Fylvo 1.6: versions and history (design/android-parity-plan.md, 6 and 7). */
class HistoryTest {
    @Test fun onlyStoredVersionsNewestFirst() {
        val f = FileObject(extendedInfo = ExtendedInfo(entities = listOf(
            EntityDto("a", 1, 0, "2026-11-20T10:00:00Z"),
            EntityDto("t", 1, 1, "2026-11-23T10:00:00Z"),
            EntityDto("b", 2, 0, "2026-11-22T10:00:00Z"),
        )))
        assertEquals(listOf("b", "a"), HistoryRepository.versions(f).map { it.id })
    }
}
