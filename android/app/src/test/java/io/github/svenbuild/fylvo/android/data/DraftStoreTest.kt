package io.github.svenbuild.fylvo.android.data

import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Rule
import org.junit.Test
import org.junit.rules.TemporaryFolder

class DraftStoreTest {
    @get:Rule val tmp = TemporaryFolder()
    private val store by lazy { DraftStore(tmp.root.resolve("drafts")) }
    private fun file(id: String, text: String, at: Long = 1) = Draft("a.txt", "cloudreve://my/a.txt", id, "v1", text = text, savedAt = at)

    @Test fun theLastTextOfAFileIsKept() = runBlocking {
        store.put("acc", file("f1", "one"))
        store.put("acc", file("f1", "two"))
        assertEquals("two", store.ofFile("acc", "f1")?.text)
        assertEquals(1, store.list("acc").size)
    }

    @Test fun anotherAccountSeesNothing() = runBlocking {
        store.put("acc", file("f1", "one"))
        assertNull(store.ofFile("other", "f1"))
        assertNull(store.ofFile("", "f1"))
    }

    @Test fun withoutAnAccountNothingIsKept() = runBlocking {
        store.put("", file("f1", "one"))
        assertEquals(emptyList<Draft>(), store.list(""))
    }

    @Test fun newestFirstAndNewFilesByFolderAndName() = runBlocking {
        store.put("acc", file("f1", "one", at = 1))
        store.put("acc", Draft("n.txt", "cloudreve://my", text = "new", savedAt = 2))
        store.put("acc", Draft("n.txt", "cloudreve://my/B", text = "other folder", savedAt = 3))
        assertEquals(listOf("other folder", "new", "one"), store.list("acc").map { it.text })
    }

    @Test fun removedAndCleared() = runBlocking {
        val d = file("f1", "one")
        store.put("acc", d)
        store.remove("acc", d.key)
        assertNull(store.ofFile("acc", "f1"))
        store.put("acc", d)
        store.put("other", d)
        store.clear("acc")
        store.clear("")
        assertEquals(emptyList<Draft>(), store.list("acc"))
        // Another account of this phone keeps its text.
        assertEquals(1, store.list("other").size)
    }
}
