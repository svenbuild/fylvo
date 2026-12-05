package io.github.svenbuild.fylvo.android.util

import io.github.svenbuild.fylvo.android.api.ApiResponse
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.ListFileResponse
import io.github.svenbuild.fylvo.android.api.decodeApiResponse
import kotlinx.serialization.json.Json
import kotlinx.serialization.serializer
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test

/** Rows and answers from the example answers of the server (test resources `connected/`). */
class ConnectedTest {
    private val json = Json { ignoreUnknownKeys = true; coerceInputValues = true }

    private inline fun <reified T> example(name: String): ApiResponse<T> {
        val text = javaClass.classLoader!!.getResource("connected/$name.json")!!.readText()
        return decodeApiResponse(json, serializer<T>(), text)
    }

    private val root by lazy { example<ListFileResponse>("list-root").data!! }
    private fun row(name: String) = root.files.single { it.name == name }

    @Test
    fun placeIsTheRootAuthority() {
        assertTrue(Connected.isConnected("cloudreve://abc@connected"))
        assertTrue(Connected.isConnected("cloudreve://abc@connected/Docs/a.pdf"))
        assertFalse(Connected.isConnected("cloudreve://my/connected"))
        assertFalse(Connected.isConnected("cloudreve://abc@share/x"))
        assertEquals("abc", Connected.storageId("cloudreve://abc@connected/Docs"))
        assertNull(Connected.storageId("cloudreve://my/Docs"))
    }

    @Test
    fun capabilityBitsOfTheExamples() {
        val folder = row("Docs") // "AAKI"
        assertTrue(Connected.canEnter(folder))
        assertTrue(Connected.canInfo(folder))
        assertFalse(Connected.canDownload(folder))
        val file = row("notes.txt") // "gAAI"
        assertTrue(Connected.canDownload(file))
        assertTrue(Connected.canInfo(file))
        assertFalse(Connected.canEnter(file))
    }

    @Test
    fun duplicateRowOnlyShowsItsSheet() {
        val twice = row("twice.txt") // "AAAI": info only
        assertTrue(Connected.isUnusable(twice))
        assertFalse(Connected.canDownload(twice))
        assertTrue(Connected.canInfo(twice))
        assertEquals(Connected.Tap.SHEET, Connected.tapAction(twice))
        // Any other value of the mark is unusable too.
        assertTrue(Connected.isUnusable(FileObject(metadata = mapOf(Connected.META_UNSUPPORTED to "something-new"))))
    }

    @Test
    fun externalUrlOnlyHttps() {
        val plain = FileObject(metadata = mapOf(Connected.META_EXTERNAL_URL to "http://drive.example.com/x"))
        val script = FileObject(metadata = mapOf(Connected.META_EXTERNAL_URL to "javascript:alert(1)"))
        assertNull(Connected.externalUrl(plain))
        assertNull(Connected.externalUrl(script))
    }

    @Test
    fun writingFollowsTheBitsAndNeverTheNormalSheet() {
        // Every bit set: the connected rules allow it, the rules of the normal sheet never do.
        val mine = FileObject(path = "cloudreve://abc@connected/a.txt", owned = true, capability = "////////")
        val folder = FileObject(type = 1, path = "cloudreve://abc@connected/Docs", owned = true, capability = "////////")
        assertTrue(Connected.canRename(mine))
        assertTrue(Connected.canDelete(mine))
        assertTrue(Connected.canCreateIn(folder))
        assertTrue(Connected.canUploadTo(folder))
        assertTrue(Permissions.canAddTo(folder))
        assertFalse(Permissions.canModifyFile(mine))
        assertFalse(Permissions.canShareLink(mine))
        // Without bits (a server that does not write there): nothing.
        val readOnly = folder.copy(capability = "AAKI")
        assertFalse(Permissions.canAddTo(readOnly))
        assertFalse(Connected.canRename(row("notes.txt")))
        assertFalse(Connected.canDelete(row("notes.txt")))
        // Bit 6 on a file is no folder to upload into.
        assertFalse(Connected.canUploadTo(mine))
        // A duplicate stays untouchable whatever its bits.
        val twice = mine.copy(metadata = mapOf(Connected.META_UNSUPPORTED to "duplicate"))
        assertFalse(Connected.canRename(twice))
        assertFalse(Connected.canDelete(twice))
        // Own files are not affected.
        assertTrue(Permissions.canModifyFile(FileObject(path = "cloudreve://my/a.txt", owned = true)))
    }

    @Test
    fun readOnlyComesFromTheBitsNotFromTheShortcutMark() {
        // Stage 1: download, list, info and enter only.
        assertTrue(Connected.readOnly(row("notes.txt")))
        assertTrue(Connected.readOnly(row("Link to Docs")))
        // A row with a write bit (rename, bit 1) is not read only, shortcut or not.
        val renamable = FileObject(capability = "AgAI", metadata = mapOf(Connected.META_LINK to "1"))
        assertFalse(Connected.readOnly(renamable))
        // Rows reached through a shortcut are no shortcuts themselves.
        assertFalse(Connected.isLink(FileObject(metadata = mapOf("fylvo:via_link" to "1"))))
    }
}
