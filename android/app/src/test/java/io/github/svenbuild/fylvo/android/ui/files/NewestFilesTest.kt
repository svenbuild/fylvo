package io.github.svenbuild.fylvo.android.ui.files

import io.github.svenbuild.fylvo.android.api.FileObject
import org.junit.Assert.assertEquals
import org.junit.Test

class NewestFilesTest {
    private fun file(name: String, at: String, type: Int = 0) = FileObject(type = type, id = name, name = name, path = "cloudreve://my/$name", updatedAt = at)

    /** The server answers level by level, the newest of each level first. */
    @Test fun newerFilesOfSubfoldersComeFirst() {
        val answer = listOf(
            file("top new", "2026-05-02T10:00:00+02:00"), file("top old", "2026-01-01T10:00:00+01:00"),
            file("deep new", "2026-12-24T10:00:00+01:00"), file("deep same moment", "2026-05-02T08:00:00Z"), file("folder", "2026-12-25T10:00:00Z", type = 1),
            file("no date", ""),
        )
        assertEquals(listOf("deep new", "top new", "deep same moment"), newestOf(answer, 3).map { it.name })
        assertEquals(5, newestOf(answer, 12).size)
    }
}
