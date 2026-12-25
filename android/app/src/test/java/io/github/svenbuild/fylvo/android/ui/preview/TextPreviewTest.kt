package io.github.svenbuild.fylvo.android.ui.preview

import android.app.Application
import androidx.work.Configuration
import androidx.work.WorkManager
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.ShownScreen
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.FavoritesStore
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.data.ViewSettings
import io.github.svenbuild.fylvo.android.data.offline.OfflineEdits
import io.github.svenbuild.fylvo.android.data.offline.OfflineManager
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import io.github.svenbuild.fylvo.android.waitUntil
import org.junit.Assert.assertFalse
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class TextPreviewTest {
    private val context = RuntimeEnvironment.getApplication()
    private val file = FileObject(id = "t", name = "notes.txt", path = "cloudreve://my/notes.txt", size = 5, primaryEntity = "v")
    private val copy = context.cacheDir.resolve("downloads/t/v/notes.txt").apply { parentFile!!.mkdirs(); writeText("hello") }

    private fun show(onLoaded: () -> Unit): ShownScreen {
        runCatching { WorkManager.initialize(context, Configuration.Builder().build()) }
        val session = SessionManager(context)
        val repo = FileRepository(ApiClient(session))
        val offline = OfflineManager(context, session, FavoritesStore(context))
        val vm = FilesViewModel(repo, offline, OfflineEdits(context, offline, repo), ViewSettings(context), WorkManager.getInstance(context), onSessionExpired = {})
        return ShownScreen { TextPreview(file, vm, active = true, load = true, onLoaded = onLoaded) }
    }

    @Test fun showsTheText() = show {}.use { screen ->
        waitUntil("the text") { "hello" in screen.texts() }
    }

    /** The system clears the cache between the download and the reading. */
    @Test fun aCopyThatCannotBeReadSaysSo() = show { copy.delete() }.use { screen ->
        waitUntil("the message") { context.getString(R.string.download_failed) in screen.texts() }
        assertFalse(screen.spins())
    }
}
