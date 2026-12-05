package io.github.svenbuild.fylvo.android.ui.files

import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.DELETE
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.DETAILS
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.DOWNLOAD
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.RENAME
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.SELECT_ALL
import io.github.svenbuild.fylvo.android.ui.files.SelectionAction.SHOW_IN_FOLDER
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test

class SelectionActionsTest {
    private fun own(name: String) = FileObject(type = 0, id = name, name = name, path = "cloudreve://my/$name", owned = true)
    private fun upload(name: String) = own(name).copy(metadata = mapOf(FileObject.METADATA_UPLOAD_SESSION_ID to "s"))
    /** A file in someone else's share; capability "" = no right to change it. */
    private fun readOnlyShare(name: String) = FileObject(type = 0, id = name, name = name, path = "cloudreve://abc@share/$name", capability = "")

    @Test
    fun oneReadOnlyShareFileHasNoShareDeleteOrMove() {
        val a = selectionActions(listOf(readOnlyShare("a")), SelectionContext())
        assertEquals(listOf(DOWNLOAD), a.quick)
        assertEquals(listOf(SELECT_ALL, DETAILS), a.menu)
    }

    @Test
    fun severalWithOneReadOnlyOnlyDownload() {
        val a = selectionActions(listOf(own("a"), readOnlyShare("b")), SelectionContext())
        assertEquals(listOf(DOWNLOAD), a.quick)
        assertEquals(listOf(SELECT_ALL), a.menu)
    }

    @Test
    fun offlineModeHasNoServerActions() {
        val one = selectionActions(listOf(own("a")), SelectionContext(offlineMode = true))
        assertEquals(emptyList<SelectionAction>(), one.quick)
        assertEquals(listOf(SELECT_ALL, DETAILS), one.menu)
        val two = selectionActions(listOf(own("a"), own("b")), SelectionContext(offlineMode = true))
        assertEquals(listOf(SELECT_ALL), two.menu)
    }

    @Test
    fun anUnfinishedUploadAllowsOnlyLocalActions() {
        val one = selectionActions(listOf(upload("a")), SelectionContext(virtual = true))
        assertEquals(emptyList<SelectionAction>(), one.quick)
        assertEquals(listOf(SELECT_ALL, DETAILS, SHOW_IN_FOLDER), one.menu)
        val mixed = selectionActions(listOf(own("a"), upload("b")), SelectionContext())
        assertEquals(emptyList<SelectionAction>(), mixed.quick)
        assertEquals(listOf(SELECT_ALL), mixed.menu)
    }

    @Test
    fun serverActionsWaitForTheListing() {
        assertFalse(selectionActionEnabled(DELETE, 1, busy = true, batchSaving = false))
        assertFalse(selectionActionEnabled(RENAME, 1, busy = true, batchSaving = false))
        assertTrue(selectionActionEnabled(SELECT_ALL, 1, busy = true, batchSaving = false))
        assertTrue(selectionActionEnabled(DETAILS, 1, busy = true, batchSaving = false))
        assertTrue(selectionActionEnabled(DELETE, 1, busy = false, batchSaving = false))
    }

    // ---- drag range ----------------------------------------------------------

    private fun p(vararg names: String) = names.map { "cloudreve://my/$it" }.toSet()

    @Test
    fun listedAnewDuringADragOnlyTheSameFilesCount() {
        fun file(id: String, name: String) = FileObject(id = id, name = name, path = "cloudreve://my/$name")
        val before = listOf(file("1", "a"), file("2", "b"), file("", "c"))
        // b was renamed and another file took its name.
        val now = listOf(file("1", "a"), file("2", "old b"), file("3", "b"), file("", "c"))
        assertEquals(setOf("cloudreve://my/a", "cloudreve://my/old b"), pathsNow(p("a", "b", "c"), before, now))
    }

    // ---- info bar ------------------------------------------------------------

    // ---- Fylvo: editing offline files ----------------------------------------
}
