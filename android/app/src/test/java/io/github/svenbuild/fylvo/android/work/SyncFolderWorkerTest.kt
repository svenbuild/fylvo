package io.github.svenbuild.fylvo.android.work

import android.app.NotificationManager
import android.content.ComponentName
import android.content.IntentFilter
import android.content.pm.PackageManager
import android.content.pm.ProviderInfo
import android.net.Uri
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import androidx.work.ListenableWorker
import androidx.work.testing.TestListenableWorkerBuilder
import io.github.svenbuild.fylvo.android.FakeKeystore
import io.github.svenbuild.fylvo.android.FylvoApp
import kotlinx.coroutines.runBlocking
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.Robolectric
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.Shadows.shadowOf
import org.robolectric.annotation.Config
import org.robolectric.annotation.Implementation
import org.robolectric.annotation.Implements
import org.robolectric.shadows.ShadowContentResolver
import org.robolectric.shadows.ShadowContextImpl

/** Robolectric knows no rights on single addresses. */
@Implements(className = "android.app.ContextImpl")
class ReadableUris : ShadowContextImpl() {
    @Implementation
    fun checkCallingOrSelfUriPermission(uri: Uri?, modeFlags: Int): Int =
        if (mayRead) PackageManager.PERMISSION_GRANTED else PackageManager.PERMISSION_DENIED

    companion object { var mayRead = true }
}

/** Fylvo: what a whole run of the folder backup tells the person. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = FylvoApp::class, shadows = [ReadableUris::class])
class SyncFolderWorkerTest {
    private val app get() = RuntimeEnvironment.getApplication() as FylvoApp
    private lateinit var provider: TreeProvider
    private val settings get() = app.syncFolderSettings
    private fun shown() = shadowOf(app.getSystemService(NotificationManager::class.java)).allNotifications.map { shadowOf(it).contentText.toString() }

    private fun dir(id: String, vararg children: Doc) = Doc(id, id.substringAfterLast('/'), Document.MIME_TYPE_DIR, children = children.toList())

    @Before fun setUp() {
        ReadableUris.mayRead = true
        FakeKeystore.install()
        shadowOf(app.getSystemService(android.net.ConnectivityManager::class.java)).setActiveNetworkInfo(null)
        shadowOf(app).grantPermissions(android.Manifest.permission.POST_NOTIFICATIONS)
        val info = ProviderInfo().apply {
            packageName = app.packageName
            name = TreeProvider::class.java.name
            authority = "test.documents"
            exported = true
            grantUriPermissions = true
            readPermission = android.Manifest.permission.MANAGE_DOCUMENTS
            writePermission = android.Manifest.permission.MANAGE_DOCUMENTS
        }
        provider = Robolectric.buildContentProvider(TreeProvider::class.java).create(info).get()
        ShadowContentResolver.registerProviderInternal("test.documents", Front(provider))
        shadowOf(app.packageManager).apply {
            addOrUpdateProvider(info)
            addIntentFilterForProvider(ComponentName(info.packageName, info.name), IntentFilter(DocumentsContract.PROVIDER_INTERFACE))
        }
        provider.hold(dir("p", dir("p/DCIM", dir("p/DCIM/Camera")), dir("p/Docs")))
        runBlocking {
            app.sessionManager.saveServerUrl("https://one.example")
            app.sessionManager.saveSession("access", "refresh", 0, "a@example.com", "A", "u1")
            // What a test before left: of another account it would go in the first run, together with this set-up.
            app.settleKept()
            settings.clear()
            settings.setTreeUri(DocumentsContract.buildTreeDocumentUri("test.documents", "p").toString())
            settings.setEnabled(true)
        }
    }

    private fun run() = runBlocking {
        assertEquals(ListenableWorker.Result.success(), TestListenableWorkerBuilder<SyncFolderWorker>(app).build().doWork())
        settings.snapshotNow()
    }

    @Test fun aRunThatReadEverythingCounts() {
        val after = run()
        assertTrue(after.lastSyncAt > 0)
        assertFalse(after.unreadable)
        assertEquals(emptyList<String>(), after.unreadableFolders)
        assertEquals(emptyList<String>(), shown())
    }

    @Test fun aFolderThatCannotBeReadIsNamedAndTheRunDoesNotCount() {
        provider.broken["p/DCIM/Camera"] = { throw SecurityException("no") }
        val after = run()
        assertEquals(0L, after.lastSyncAt)
        assertEquals(listOf("DCIM/Camera"), after.unreadableFolders)
        assertFalse(after.unreadable)
        assertTrue(shown().single().contains("DCIM/Camera"))
        // Told once, not every 15 minutes.
        app.getSystemService(NotificationManager::class.java).cancelAll()
        run()
        assertEquals(emptyList<String>(), shown())
        // Another one is news.
        provider.broken["p/Docs"] = { null }
        assertEquals(setOf("DCIM/Camera", "Docs"), run().unreadableFolders.toSet())
        assertTrue(shown().single().contains("Docs"))
        // It is tried again by itself, and then the run counts.
        provider.broken.clear()
        run().let {
            assertTrue(it.lastSyncAt > 0)
            assertEquals(emptyList<String>(), it.unreadableFolders)
        }
        assertEquals("the message is out of date", emptyList<String>(), shown())
    }

    /** What was found out about one folder says nothing about another one. */
    @Test fun anotherFolderStartsWithoutALastBackup() = runBlocking {
        assertTrue(run().lastSyncAt > 0)
        settings.setTreeUri(settings.snapshotNow().treeUri)
        assertTrue(settings.snapshotNow().lastSyncAt > 0)
        settings.setRemoteFolder("cloudreve://my/B")
        assertEquals(0L, settings.snapshotNow().lastSyncAt)
        provider.broken["p/Docs"] = { null }
        assertEquals(listOf("Docs"), run().unreadableFolders)
        settings.setTreeUri(DocumentsContract.buildTreeDocumentUri("test.documents", "p/DCIM").toString())
        assertEquals(emptyList<String>(), settings.snapshotNow().unreadableFolders)
    }

    /** The right was taken away, the SD card is out, the folder was deleted, or it only fails to be listed. */
    @Test fun thePickedFolderCannotBeRead() {
        val troubles = listOf<() -> Unit>(
            { ReadableUris.mayRead = false },
            { runBlocking { settings.setTreeUri(DocumentsContract.buildTreeDocumentUri("test.documents", "gone").toString()) } },
            { runBlocking { settings.setTreeUri(DocumentsContract.buildTreeDocumentUri("test.documents", "p").toString()) }; provider.broken["p"] = { null } },
        )
        troubles.forEach { trouble ->
            app.getSystemService(NotificationManager::class.java).cancelAll()
            trouble()
            run().let {
                assertEquals(0L, it.lastSyncAt)
                assertTrue(it.unreadable)
            }
            assertEquals(1, shown().size)
            app.getSystemService(NotificationManager::class.java).cancelAll()
            run()
            assertEquals("told once", emptyList<String>(), shown())
            ReadableUris.mayRead = true
        }
    }

    /** The provider of this test hands out no content. */
    @Test fun aRunThatLeavesAFileDoesNotCountUntilTheFileIsShown() {
        provider.hold(dir("p", Doc("p/a.txt", "a.txt", "text/plain")))
        repeat(2) {
            run().let {
                assertEquals(0L, it.lastSyncAt)
                assertEquals(1, it.waiting)
                assertEquals(0, it.failed)
            }
        }
        run().let {
            assertTrue(it.lastSyncAt > 0)
            assertEquals(0, it.waiting)
            assertEquals(listOf("a.txt"), it.failedFiles.map { f -> f.name })
        }
    }

    @Test fun aRunForAnotherFolderWritesNothing() = runBlocking {
        val before = settings.snapshotNow()
        settings.setRemoteFolder("cloudreve://my/B")
        settings.saveRun(before, finished = true, listOf("x"), 3, emptyList())
        settings.savePickedUnreadable(before)
        assertEquals(settings.snapshotNow().copy(lastSyncAt = 0, unreadable = false, unreadableFolders = emptyList(), waiting = 0), settings.snapshotNow())
    }
}
