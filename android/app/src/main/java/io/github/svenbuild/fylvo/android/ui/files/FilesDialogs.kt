package io.github.svenbuild.fylvo.android.ui.files

import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.R

import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.text.KeyboardActions
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.outlined.Delete
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.focus.FocusRequester
import androidx.compose.ui.focus.focusRequester
import androidx.compose.ui.text.TextRange
import androidx.compose.ui.text.input.ImeAction
import androidx.compose.ui.text.input.TextFieldValue
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_KEEP_BOTH
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_REPLACE
import io.github.svenbuild.fylvo.android.api.ON_CONFLICT_SKIP
import io.github.svenbuild.fylvo.android.util.CrUri
import androidx.compose.runtime.getValue
import androidx.compose.runtime.setValue

// ---- dialogs --------------------------------------------------------------

/** Fylvo: deleting [path] can be undone (the own trash), so it is not asked about. */
internal fun hasOwnTrash(path: String): Boolean = CrUri.root(path) == CrUri.MY_PREFIX

/** Fylvo: taken names of a move or copy: one answer for all of them. */
@Composable
internal fun MoveConflictDialog(conflict: MoveConflict, onAnswer: (String?) -> Unit) {
    val (names, total) = conflict.clash
    AlertDialog(
        onDismissRequest = { onAnswer(null) },
        title = {
            Text(
                if (total == 1 && names.isNotEmpty()) stringResource(R.string.already_exists_one, names.first())
                else pluralStringResource(R.plurals.move_conflict_title, total, total),
            )
        },
        text = {
            Column {
                Text(stringResource(if (conflict.canReplace) R.string.move_conflict_note else R.string.move_conflict_note_no_replace, CrUri.displayName(conflict.dst)))
                if (total > 1) {
                    Text(
                        names.take(5).joinToString("\n") + if (total > 5) "\n…" else "",
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant,
                        maxLines = 6,
                        overflow = TextOverflow.Ellipsis,
                        modifier = Modifier.padding(top = 12.dp),
                    )
                }
            }
        },
        // Stacked like the question before an upload.
        confirmButton = {
            Column(horizontalAlignment = Alignment.End) {
                TextButton(onClick = { onAnswer(ON_CONFLICT_KEEP_BOTH) }) { Text(stringResource(R.string.keep_both)) }
                if (conflict.canReplace) TextButton(onClick = { onAnswer(ON_CONFLICT_REPLACE) }) { Text(stringResource(R.string.replace)) }
                TextButton(onClick = { onAnswer(ON_CONFLICT_SKIP) }) { Text(stringResource(R.string.skip)) }
                TextButton(onClick = { onAnswer(null) }) { Text(stringResource(R.string.cancel)) }
            }
        },
    )
}

@Composable
internal fun ConfirmDeleteDialog(
    title: String, onConfirm: () -> Unit, onDismiss: () -> Unit, note: String? = null, confirmLabel: String = stringResource(R.string.delete),
) {
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = { Text(note ?: stringResource(R.string.delete_to_trash_note)) },
        confirmButton = {
            TextButton(onClick = onConfirm) { Text(confirmLabel, color = MaterialTheme.colorScheme.error) }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text(stringResource(R.string.cancel)) } },
    )
}

@Composable
fun NameDialog(
    title: String,
    label: String,
    confirm: String,
    initial: String = "",
    selectEnd: Int = initial.length,
    onConfirm: (String) -> Unit,
    onDismiss: () -> Unit,
) {
    var value by remember {
        mutableStateOf(TextFieldValue(initial, selection = TextRange(0, selectEnd.coerceIn(0, initial.length))))
    }
    val focus = remember { FocusRequester() }
    LaunchedEffect(Unit) { runCatching { focus.requestFocus() } }
    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(title) },
        text = {
            OutlinedTextField(
                value = value,
                onValueChange = { value = it },
                label = { Text(label) },
                singleLine = true,
                keyboardOptions = KeyboardOptions(imeAction = ImeAction.Done),
                keyboardActions = KeyboardActions(onDone = { if (value.text.isNotBlank()) onConfirm(value.text.trim()) }),
                modifier = Modifier.focusRequester(focus),
            )
        },
        confirmButton = {
            TextButton(onClick = { onConfirm(value.text.trim()) }, enabled = value.text.isNotBlank()) { Text(confirm) }
        },
        dismissButton = { TextButton(onClick = onDismiss) { Text(stringResource(R.string.cancel)) } },
    )
}
