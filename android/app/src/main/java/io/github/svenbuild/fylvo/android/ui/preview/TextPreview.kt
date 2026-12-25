package io.github.svenbuild.fylvo.android.ui.preview

import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.R

import androidx.compose.foundation.horizontalScroll
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.text.selection.SelectionContainer
import androidx.compose.foundation.verticalScroll
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.produceState
import androidx.compose.ui.Modifier
import androidx.compose.ui.text.font.FontFamily
import androidx.compose.ui.unit.dp
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.withContext
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.ui.files.FilesViewModel
import java.io.File

/** Plain text and source files: monospace, selectable, scrolls both ways. */
@Composable
fun TextPreview(file: FileObject, viewModel: FilesViewModel, active: Boolean, load: Boolean, onLoaded: () -> Unit) {
    val (local, progress, error) = rememberLocalCopy(file, viewModel, load, onLoaded)
    if (local == null) {
        if (error != null) FullWidthError(error) else if (active) LoadingOverlay(progress)
        return
    }
    val truncated = stringResource(R.string.text_truncated)
    val text by produceState<Result<String>?>(initialValue = null, local) {
        value = withContext(Dispatchers.IO) { runCatching { readText(local, truncated) } }
    }
    when (val t = text) {
        null -> LoadingOverlay(null)
        else -> t.onFailure { FullWidthError(stringResource(R.string.download_failed)) }.onSuccess { SelectionContainer {
            Text(
                it,
                fontFamily = FontFamily.Monospace,
                style = MaterialTheme.typography.bodyMedium,
                modifier = Modifier
                    .fillMaxSize()
                    .verticalScroll(rememberScrollState())
                    .horizontalScroll(rememberScrollState())
                    .padding(start = 16.dp, end = 16.dp, top = chromeTopPadding(), bottom = 24.dp),
            )
        } }
    }
}

private fun readText(file: File, truncated: String): String = file.readText().let {
    if (it.length > 200_000) it.take(200_000) + "\n\n… " + truncated else it
}
