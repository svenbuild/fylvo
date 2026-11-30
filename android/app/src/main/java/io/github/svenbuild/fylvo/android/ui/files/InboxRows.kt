package io.github.svenbuild.fylvo.android.ui.files

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Close
import androidx.compose.material.icons.outlined.FolderShared
import androidx.compose.material.icons.outlined.MoveToInbox
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.InboxItem
import io.github.svenbuild.fylvo.android.work.text
import kotlinx.coroutines.launch

/** Fylvo: what others shared or uploaded since the account last looked; a tap opens the folder. */
@Composable
fun InboxRows(onOpen: (String) -> Unit) {
    val context = LocalContext.current
    val inbox = (context.applicationContext as FylvoApp).inbox
    val unread by inbox.unread.collectAsState(emptyList())
    val scope = rememberCoroutineScope()
    if (unread.isEmpty()) return
    Surface(
        shape = RoundedCornerShape(12.dp),
        color = MaterialTheme.colorScheme.surfaceContainerHigh,
        modifier = Modifier.fillMaxWidth().padding(horizontal = 16.dp, vertical = 4.dp),
    ) {
        Column {
            unread.take(SHOWN).forEach { item ->
                ListItem(
                    modifier = Modifier.clickable { onOpen(item.uri) },
                    headlineContent = { Text(item.name, maxLines = 1, overflow = TextOverflow.Ellipsis) },
                    supportingContent = { Text(item.text(context)) },
                    leadingContent = {
                        Icon(
                            if (item.kind == InboxItem.UPLOAD) Icons.Outlined.MoveToInbox else Icons.Outlined.FolderShared,
                            contentDescription = null, tint = MaterialTheme.colorScheme.primary,
                        )
                    },
                    trailingContent = {
                        IconButton(onClick = { scope.launch { inbox.seen(item.uri) } }) {
                            Icon(Icons.Outlined.Close, contentDescription = stringResource(R.string.close))
                        }
                    },
                    colors = ListItemDefaults.colors(containerColor = Color.Transparent),
                )
            }
        }
    }
}

private const val SHOWN = 5
