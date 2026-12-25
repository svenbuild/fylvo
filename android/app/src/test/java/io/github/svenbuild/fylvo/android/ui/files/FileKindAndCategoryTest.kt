package io.github.svenbuild.fylvo.android.ui.files

import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.preview.PreviewKind
import io.github.svenbuild.fylvo.android.ui.preview.previewKindOf
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

class FileKindAndCategoryTest {

    private fun file(name: String, type: Int = 0, size: Long = 1, metadata: Map<String, String>? = null) =
        FileObject(type = type, name = name, path = "cloudreve://my/$name", size = size, metadata = metadata)

    @Test
    fun `thumbnails are requested until the server marks them disabled`() {
        assertTrue(file("a.jpg").mayHaveThumbnail)
        assertFalse(file("a.jpg", metadata = mapOf(FileObject.METADATA_THUMB_DISABLED to "")).mayHaveThumbnail)
        assertFalse(file("dir", type = 1).mayHaveThumbnail)
    }

    @Test
    fun `preview kinds`() {
        assertEquals(PreviewKind.IMAGE, previewKindOf(file("a.webp")))
        assertNull(previewKindOf(file("raw.cr2")))               // image kind but not a raster the viewer decodes
        assertEquals(PreviewKind.VIDEO, previewKindOf(file("clip.mkv")))
        assertEquals(PreviewKind.PDF, previewKindOf(file("doc.pdf")))
        assertEquals(PreviewKind.TEXT, previewKindOf(file("notes.md")))
        assertEquals(PreviewKind.TEXT, previewKindOf(file("server.log")))
        assertNull(previewKindOf(file("notes.md", size = 3L * 1024 * 1024)))  // too big for inline text
        assertNull(previewKindOf(file("slides.pptx")))
    }
}
