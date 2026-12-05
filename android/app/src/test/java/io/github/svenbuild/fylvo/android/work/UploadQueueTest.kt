package io.github.svenbuild.fylvo.android.work

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class UploadQueueTest {

    @get:Rule
    val tmp = TemporaryFolder()

    /** Addresses like the ones the system picker hands out for photos. */
    private fun pickedUris(n: Int) = (1..n).map { "content://com.android.providers.media.documents/document/image%3A${1000000000 + it}" }
    private fun names(n: Int) = (1..n).map { "IMG_%05d.jpg".format(it) }

    @Test
    fun progressSurvivesAndTheNextFileIsTheFirstPendingOne() {
        val queue = UploadQueue(tmp.root)
        var batch = queue.create(pickedUris(3), names(3), "cloudreve://my", overwrite = true)
        batch = batch.with(0) { it.copy(state = UploadItem.State.Done) }
        batch = batch.with(1) { it.copy(sessionId = "s-1", targetUri = "cloudreve://my/IMG_00002.jpg") }
        queue.save(batch)

        // A new run (after the app was killed) sees what is done and the open session.
        val again = queue.load(batch.id)!!
        assertEquals(1, again.next())
        assertEquals("s-1", again.items[1].sessionId)
        assertEquals("cloudreve://my/IMG_00002.jpg", again.items[1].targetUri)
        assertEquals(1, again.uploaded)
        assertEquals(true, again.overwrite)

        val finished = again.with(1) { it.copy(state = UploadItem.State.Failed, sessionId = null) }
            .with(2) { it.copy(state = UploadItem.State.Done) }
        assertEquals(-1, finished.next())
        assertEquals(1, finished.failed)
        assertEquals(2, finished.uploaded)
    }

    @Test
    fun deleteAndBadIds() {
        val queue = UploadQueue(tmp.root)
        val batch = queue.create(pickedUris(1), names(1), "cloudreve://my", overwrite = false)
        queue.delete(batch.id)
        assertNull(queue.load(batch.id))
        // Ids come from the job input; anything that is not a plain UUID is ignored.
        assertNull(queue.load("../../shared_prefs/session"))
        queue.delete("../x")
    }

    @Test
    fun aBatchRemembersItsAccountAndCanUseAGivenId() {
        val queue = UploadQueue(tmp.root)
        val id = java.util.UUID.randomUUID().toString()
        queue.create(pickedUris(1), names(1), "cloudreve://my", overwrite = false, account = "https://cloud.example a@example.org", id = id)
        val loaded = queue.load(id)!!
        assertEquals("https://cloud.example a@example.org", loaded.account)
        // Lists written before accounts were stored still load.
        tmp.root.resolve("$id.json").writeText(tmp.root.resolve("$id.json").readText().replace(Regex(""",?\s*"account":"[^"]*""""), ""))
        assertNull(queue.load(id)!!.account)
    }

    @Test
    fun sameNamesInOneSelectionNeverTakeANameFromTheFolder() {
        // The folder has x.jpg and x (1).jpg; two picked files are both called x.jpg.
        val names = UploadWorker.uniqueWithinSelection(listOf("x.jpg", "x.jpg", "y.jpg"), setOf("x.jpg", "x (1).jpg"))
        // The first keeps its name (the conflict dialog asks about it), the second gets a free one.
        assertEquals(listOf("x.jpg", "x (2).jpg", "y.jpg"), names)
    }

    @Test
    fun aPerFileOverwriteIsStored() {
        val queue = UploadQueue(tmp.root)
        val batch = queue.create(pickedUris(2), listOf("x.jpg", "x (2).jpg"), "cloudreve://my", overwrite = true)
        val perFile = batch.copy(items = batch.items.map { it.copy(overwrite = it.name in setOf("x.jpg")) })
        queue.save(perFile)
        val loaded = queue.load(batch.id)!!
        assertEquals(listOf(true, false), loaded.items.map { it.overwrite ?: loaded.overwrite })
    }

    @Test
    fun aStoppedUploadCountsAsFinishedOnlyWithTheFullSizeOnTheServer() {
        assertEquals(true, UploadWorker.finishedBeforeStop(replace = false, uploadSize = 2_400_000, serverSize = 2_400_000))
        // The placeholder of an unfinished upload has size 0.
        assertEquals(false, UploadWorker.finishedBeforeStop(replace = false, uploadSize = 2_400_000, serverSize = 0))
        // Gone or unknown.
        assertEquals(false, UploadWorker.finishedBeforeStop(replace = false, uploadSize = 2_400_000, serverSize = null))
        // An empty file can never be told apart from a placeholder.
        assertEquals(false, UploadWorker.finishedBeforeStop(replace = false, uploadSize = 0, serverSize = 0))
        // Replace: the old version has a size of its own.
        assertEquals(false, UploadWorker.finishedBeforeStop(replace = true, uploadSize = 2_400_000, serverSize = 2_400_000))
    }
}
