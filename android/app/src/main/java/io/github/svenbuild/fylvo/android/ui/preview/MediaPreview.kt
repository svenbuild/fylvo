package io.github.svenbuild.fylvo.android.ui.preview

import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.R

import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.runtime.Composable
import androidx.compose.runtime.DisposableEffect
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.produceState
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.viewinterop.AndroidView
import androidx.media3.common.MediaItem
import androidx.media3.common.MediaMetadata
import androidx.media3.common.Player
import androidx.media3.common.util.UnstableApi
import androidx.media3.exoplayer.ExoPlayer
import androidx.media3.ui.PlayerView
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.files.FileKind
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import io.github.svenbuild.fylvo.android.util.asString
import io.github.svenbuild.fylvo.android.util.userError
import kotlinx.coroutines.launch

/**
 * Streams video or audio straight from the signed content URL with
 * ExoPlayer; nothing is downloaded up front. Audio shows the default
 * controls over an artwork-less surface, which is enough for a quick listen.
 * A failed signed URL or an ExoPlayer error used to leave a silent black
 * player — both surface via [FullWidthError] so the user can act on it.
 */
@Composable
fun MediaPreview(
    file: FileObject,
    viewModel: FilesViewModel,
    active: Boolean,
    chromeVisible: Boolean,
    onChromeChange: (Boolean) -> Unit,
) {
    // Only the page on screen owns a player: neighbours stay empty, so two videos never sound at once.
    if (active) ActiveMediaPreview(file, viewModel, chromeVisible, onChromeChange) else Box(Modifier.fillMaxSize())
}

@androidx.annotation.OptIn(UnstableApi::class)
@Composable
private fun ActiveMediaPreview(
    file: FileObject,
    viewModel: FilesViewModel,
    chromeVisible: Boolean,
    onChromeChange: (Boolean) -> Unit,
) {
    val context = LocalContext.current
    val scope = androidx.compose.runtime.rememberCoroutineScope()
    val url by produceState<Result<String>?>(initialValue = null, file.id) {
        value = runCatching { viewModel.previewUrl(file) }
    }
    var playerError by remember(file.id) { mutableStateOf<String?>(null) }
    // Fylvo: what a refused content address means inside a connected storage.
    var contentError by remember(file.id) { mutableStateOf<io.github.svenbuild.fylvo.android.util.UiText?>(null) }
    // Fylvo: a video starts where it was left, and the screen stays on while it plays.
    val video = FileKind.of(file) == FileKind.VIDEO
    val positions = remember { (context.applicationContext as FylvoApp).playback }
    var keepOn by remember(file.id) { mutableStateOf(false) }
    val player = remember(file.id) {
        ExoPlayer.Builder(context).build().also { p ->
            p.addListener(object : Player.Listener {
                override fun onEvents(player: Player, events: Player.Events) {
                    keepOn = video && player.playWhenReady &&
                        (player.playbackState == Player.STATE_READY || player.playbackState == Player.STATE_BUFFERING)
                }

                override fun onPlayerError(error: androidx.media3.common.PlaybackException) {
                    val status = (error.cause as? androidx.media3.datasource.HttpDataSource.InvalidResponseCodeException)?.responseCode
                    if (status != null) scope.launch { contentError = viewModel.contentFailed(file, status) }
                    playerError = error.errorCodeName
                }
            })
        }
    }

    fun rememberPosition() {
        // Nothing to remember before the video is loaded.
        if (video && player.duration > 0) positions.set(file.id, player.currentPosition, player.duration)
    }
    DisposableEffect(player) { onDispose { rememberPosition(); player.stop(); player.release() } }
    // Also on the way: the app may be closed in the background.
    LaunchedEffect(player, keepOn) {
        rememberPosition()
        while (keepOn) {
            kotlinx.coroutines.delay(5_000)
            rememberPosition()
        }
    }

    LaunchedEffect(url) {
        val u = url?.getOrNull() ?: return@LaunchedEffect
        player.setMediaItem(
            MediaItem.Builder()
                .setUri(u)
                .setMediaMetadata(MediaMetadata.Builder().setTitle(file.name).build())
                .build(),
            if (video) positions.get(file.id) else 0L,
        )
        player.prepare()
        player.playWhenReady = true
    }

    Box(Modifier.fillMaxSize()) {
        val loadError = remember(url) { url?.exceptionOrNull()?.let { userError(it) } }
        when {
            playerError != null -> FullWidthError(contentError?.asString() ?: stringResource(R.string.preview_load_failed, playerError.orEmpty()))
            loadError != null -> FullWidthError(loadError.asString())
            url == null -> LoadingOverlay(null)
            else -> AndroidView(
                factory = { ctx ->
                    PlayerView(ctx).apply {
                        this.player = player
                        setShowBuffering(PlayerView.SHOW_BUFFERING_WHEN_PLAYING)
                        setControllerVisibilityListener(
                            PlayerView.ControllerVisibilityListener { visibility -> onChromeChange(visibility == android.view.View.VISIBLE) }
                        )
                        if (chromeVisible) showController() else hideController()
                    }
                },
                update = { it.keepScreenOn = keepOn },
                modifier = Modifier.fillMaxSize(),
            )
        }
    }
}
