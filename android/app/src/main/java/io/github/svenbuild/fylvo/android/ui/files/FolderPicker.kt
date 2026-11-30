package io.github.svenbuild.fylvo.android.ui.files

import androidx.annotation.StringRes
import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.R

import androidx.activity.compose.BackHandler
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.automirrored.filled.ArrowBack
import androidx.compose.material.icons.filled.Close
import androidx.compose.material.icons.filled.CreateNewFolder
import androidx.compose.material.icons.filled.Folder
import androidx.compose.material.icons.outlined.FolderOpen
import androidx.compose.material3.Button
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.ExperimentalMaterial3Api
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.material3.TopAppBar
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.util.UiText
import io.github.svenbuild.fylvo.android.util.asString
import io.github.svenbuild.fylvo.android.util.userError
import kotlinx.coroutines.launch

/**
 * Full-screen destination chooser for Move / Copy, drawn over the files
 * screen. Starts in the current folder, browses subfolders only, and
 * confirms with a single button that names the destination. Folders being
 * moved are greyed out so a folder cannot be dropped into itself.
 */
@OptIn(ExperimentalMaterial3Api::class)
@Composable
fun FolderPicker(
    title: String,
    /** Button text with the target folder name as %s, e.g. "Move to %s". */
    @StringRes confirmLabel: Int,
    startUri: String,
    excluded: Set<String>,
    loadFolders: suspend (String) -> List<FileObject>,
    /** Creates the folder (true when it worked); the list is loaded again after it. */
    onCreateFolder: suspend (parent: String, name: String) -> Boolean,
    onPick: (String) -> Unit,
    onDismiss: () -> Unit,
    /** Fylvo: the listed folder may be picked / get a new folder (connected storages: by its bits). */
    canPick: (String) -> Boolean = { true },
    canCreateIn: (String) -> Boolean = { true },
    /** Fylvo: folders one tap away in the first listing: last used and favourites, with their ids. */
    recent: List<ShareTarget> = emptyList(),
    favorites: List<ShareTarget> = emptyList(),
    /** The id of the listed folder; a shortcut whose address holds another folder now is refused. */
    folderId: (String) -> String? = { null },
) {
    var current by remember { mutableStateOf(startUri) }
    var folders by remember { mutableStateOf<List<FileObject>?>(null) }
    var error by remember { mutableStateOf<UiText?>(null) }
    var mkdirOpen by remember { mutableStateOf(false) }
    val scope = androidx.compose.runtime.rememberCoroutineScope()
    var reload by remember { mutableIntStateOf(0) }
    /** Fylvo: the folder a shortcut led to; it can be picked once it was listed and has that id. */
    var shortcut by remember { mutableStateOf<ShareTarget?>(null) }

    LaunchedEffect(current, reload) {
        folders = null
        error = null
        runCatching { loadFolders(current) }
            .onSuccess {
                if (shortcut?.uri == current && folderId(current) != shortcut?.id) error = UiText.Res(R.string.share_folder_changed)
                else folders = it
            }
            .onFailure { error = userError(it) }
    }

    val atRoot = CrUri.isRoot(current)
    /** Fylvo: from the folder of a shortcut back to the shortcuts. */
    fun up() { current = if (shortcut?.uri == current) startUri else CrUri.parent(current) }
    BackHandler { if (atRoot) onDismiss() else up() }

    // Drawn as an overlay inside the files screen rather than a Dialog window:
    // dialog windows sit below the status bar and then overflow the Scaffold.
    Surface(Modifier.fillMaxSize()) {
            Scaffold(
                topBar = {
                    TopAppBar(
                        title = {
                            Column {
                                Text(title, style = MaterialTheme.typography.titleMedium)
                                Text(
                                    CrUri.displayName(current),
                                    style = MaterialTheme.typography.labelMedium,
                                    color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    maxLines = 1,
                                    overflow = TextOverflow.Ellipsis,
                                )
                            }
                        },
                        navigationIcon = {
                            if (atRoot) {
                                IconButton(onClick = onDismiss) { Icon(Icons.Default.Close, contentDescription = stringResource(R.string.cancel)) }
                            } else {
                                IconButton(onClick = ::up) {
                                    Icon(Icons.AutoMirrored.Filled.ArrowBack, contentDescription = stringResource(R.string.up))
                                }
                            }
                        },
                        actions = {
                            if (canCreateIn(current)) IconButton(onClick = { mkdirOpen = true }) {
                                Icon(Icons.Default.CreateNewFolder, contentDescription = stringResource(R.string.new_folder))
                            }
                        },
                    )
                },
                bottomBar = {
                    Row(
                        Modifier
                            .fillMaxWidth()
                            .padding(16.dp),
                        horizontalArrangement = Arrangement.End,
                    ) {
                        Button(onClick = { onPick(current) }, enabled = !isExcluded(current, excluded) && canPick(current) && (shortcut?.uri != current || folders != null)) {
                            Text(stringResource(confirmLabel, CrUri.displayName(current)))
                        }
                    }
                },
            ) { padding ->
                Box(Modifier.fillMaxSize().padding(padding)) {
                    val list = folders
                    val shortcuts = if (current != startUri) emptyList() else listOf(R.string.share_last_used to recent, R.string.favorites to favorites)
                        .map { (label, targets) -> label to targets.filter { it.uri != startUri && !isExcluded(it.uri, excluded) } }
                        .filter { it.second.isNotEmpty() }
                    when {
                        // Fylvo: the shortcuts do not wait for the listing.
                        shortcuts.isNotEmpty() -> LazyColumn {
                            shortcuts.forEach { (label, targets) ->
                                item { Label(stringResource(label)) }
                                items(targets) { target ->
                                    FolderRow(
                                        CrUri.displayName(target.uri), CrUri.displayPath(CrUri.parent(target.uri)),
                                        color = colorOf(target.color),
                                    ) { shortcut = target; folders = null; current = target.uri }
                                }
                            }
                            item { Label(CrUri.displayName(current)) }
                            if (error != null) item { Text(error?.asString().orEmpty(), color = MaterialTheme.colorScheme.error, modifier = Modifier.padding(horizontal = 20.dp, vertical = 12.dp)) }
                            else if (list == null) item { LoadingMoreRow() }
                            items(list.orEmpty(), key = { it.path }) { folder -> SubfolderRow(folder, excluded) { current = folder.path } }
                        }
                        error != null -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                            Text(error?.asString().orEmpty(), color = MaterialTheme.colorScheme.error)
                        }
                        list == null -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                            CircularProgressIndicator()
                        }
                        list.isEmpty() -> Box(Modifier.fillMaxSize(), contentAlignment = Alignment.Center) {
                            Column(horizontalAlignment = Alignment.CenterHorizontally) {
                                Icon(
                                    Icons.Outlined.FolderOpen, contentDescription = null,
                                    tint = MaterialTheme.colorScheme.onSurfaceVariant, modifier = Modifier.size(48.dp),
                                )
                                Text(
                                    stringResource(R.string.no_subfolders), color = MaterialTheme.colorScheme.onSurfaceVariant,
                                    modifier = Modifier.padding(top = 8.dp),
                                )
                            }
                        }
                        else -> LazyColumn {
                            items(list, key = { it.path }) { folder -> SubfolderRow(folder, excluded) { current = folder.path } }
                        }
                    }
                }
            }
    }

    if (mkdirOpen) {
        NameDialog(
            title = stringResource(R.string.new_folder),
            label = stringResource(R.string.folder_name),
            confirm = stringResource(R.string.create),
            onConfirm = { name ->
                mkdirOpen = false
                val parent = current
                // Listed again after any try: a folder may exist although its answer was lost.
                scope.launch {
                    onCreateFolder(parent, name)
                    if (parent == current) reload++
                }
            },
            onDismiss = { mkdirOpen = false },
        )
    }
}

@Composable
private fun SubfolderRow(folder: FileObject, excluded: Set<String>, onClick: () -> Unit) {
    val disabled = isExcluded(folder.path, excluded)
    FolderRow(folder.name, if (disabled) stringResource(R.string.being_moved) else null, disabled = disabled, onClick = onClick)
}

@Composable
private fun FolderRow(name: String, detail: String?, color: Color? = null, disabled: Boolean = false, onClick: () -> Unit) {
    ListItem(
        modifier = Modifier.clickable(enabled = !disabled, onClick = onClick),
        headlineContent = {
            Text(
                name, maxLines = 1, overflow = TextOverflow.Ellipsis,
                color = if (disabled) MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = 0.5f)
                else MaterialTheme.colorScheme.onSurface,
            )
        },
        supportingContent = if (detail != null) ({ Text(detail, maxLines = 1, overflow = TextOverflow.Ellipsis) }) else null,
        leadingContent = {
            Icon(
                Icons.Default.Folder, contentDescription = null,
                tint = color ?: MaterialTheme.colorScheme.onSurfaceVariant.copy(alpha = if (disabled) 0.4f else 1f),
            )
        },
    )
}

/**
 * A moved folder's whole subtree is off-limits as a destination, not just the
 * folder itself — dropping "a" into "a/b" would create a cycle.
 */
private fun isExcluded(path: String, excluded: Set<String>): Boolean =
    excluded.any { path == it || path.startsWith("$it/") }

