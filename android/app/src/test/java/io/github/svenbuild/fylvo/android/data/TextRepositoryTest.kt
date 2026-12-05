package io.github.svenbuild.fylvo.android.data

import org.junit.Assert.assertArrayEquals
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

/** Fylvo 1.6: the text editor reads and writes exactly UTF-8 (design/android-parity-plan.md, 4). */
class TextRepositoryTest {
    @Test fun byteOrderMarkIsKeptButNotShown() {
        val withBom = byteArrayOf(0xEF.toByte(), 0xBB.toByte(), 0xBF.toByte()) + "Grüezi".toByteArray()
        val (text, bom) = TextRepository.decode(withBom)
        assertEquals("Grüezi", text)
        assertTrue(bom)
        assertArrayEquals(withBom, TextRepository.encode(text, bom))
        val (plain, noBom) = TextRepository.decode("a\r\nb".toByteArray())
        assertEquals("a\r\nb", plain)
        assertFalse(noBom)
    }

    @Test(expected = TextRepository.NotText::class) fun brokenUtf8IsNoText() {
        TextRepository.decode(byteArrayOf(0x61, 0xC3.toByte(), 0x28))
    }
}
