package io.github.svenbuild.fylvo.android

import android.app.Activity
import android.os.SystemClock
import android.view.View
import android.view.ViewGroup
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.compose.material3.MaterialTheme
import androidx.compose.runtime.Composable
import androidx.compose.runtime.MonotonicFrameClock
import androidx.compose.runtime.Recomposer
import androidx.compose.runtime.snapshots.Snapshot
import androidx.compose.ui.node.RootForTest
import androidx.compose.ui.semantics.SemanticsActions
import androidx.compose.ui.semantics.SemanticsNode
import androidx.compose.ui.semantics.SemanticsProperties
import androidx.compose.ui.semantics.getOrNull
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.Job
import kotlinx.coroutines.cancel
import kotlinx.coroutines.delay
import kotlinx.coroutines.launch
import org.robolectric.Robolectric
import org.robolectric.shadows.ShadowDialog

/** [content] on a screen of Robolectric, with what it says and its buttons. */
class ShownScreen(content: @Composable () -> Unit) : AutoCloseable {
    // Compose's own frames may hang since the screen of an earlier test, so this one has its own.
    private val frames = object : MonotonicFrameClock {
        override suspend fun <R> withFrameNanos(onFrame: (Long) -> R): R {
            delay(16)
            return onFrame(SystemClock.uptimeMillis() * 1_000_000)
        }
    }
    private val scope = CoroutineScope(Dispatchers.Main + Job() + frames)
    private val recomposer = Recomposer(scope.coroutineContext).also { scope.launch { it.runRecomposeAndApplyChanges() } }
    private val controller = Robolectric.buildActivity(ComponentActivity::class.java).setup()
    private val activity: Activity = controller.get().apply { setContent(recomposer) { MaterialTheme(content = content) } }

    private fun nodes(): List<SemanticsNode> {
        // Compose tells its screens of changes only in the first test of a process.
        Snapshot.sendApplyNotifications()
        return listOfNotNull(activity.window.decorView, ShadowDialog.getLatestDialog()?.takeIf { it.isShowing }?.window?.decorView)
            .flatMap(::roots).flatMap { below(it.semanticsOwner.rootSemanticsNode) }
    }

    private fun roots(view: View): List<RootForTest> =
        listOfNotNull(view as? RootForTest) + ((view as? ViewGroup)?.let { g -> (0 until g.childCount).flatMap { roots(g.getChildAt(it)) } }.orEmpty())

    private fun below(node: SemanticsNode): List<SemanticsNode> = listOf(node) + node.children.flatMap(::below)
    private fun textOf(node: SemanticsNode) = node.config.getOrNull(SemanticsProperties.Text).orEmpty().map { it.text }

    fun texts(): List<String> = nodes().flatMap(::textOf)
    fun spins(): Boolean = nodes().any { it.config.getOrNull(SemanticsProperties.ProgressBarRangeInfo) != null }

    /** Waits for the button [text] and presses it. */
    fun press(text: String) {
        fun action() = nodes().lastOrNull { text in textOf(it) && it.config.getOrNull(SemanticsActions.OnClick) != null }
        waitUntil("button $text") { action() != null }
        action()!!.config[SemanticsActions.OnClick].action!!()
    }

    override fun close() {
        controller.pause().stop().destroy()
        recomposer.cancel()
        scope.cancel()
    }
}
