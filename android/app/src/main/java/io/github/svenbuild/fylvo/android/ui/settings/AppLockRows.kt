package io.github.svenbuild.fylvo.android.ui.settings

import android.app.Activity
import android.content.Intent
import androidx.activity.compose.rememberLauncherForActivityResult
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Column
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.ListItem
import androidx.compose.material3.ListItemDefaults
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import io.github.svenbuild.fylvo.android.LockActivity
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.data.AppLock

/** Fylvo: Account: the app lock and when it locks. Switching it on or off needs the unlock (on: so nobody is locked out). */
@Composable
fun AppLockRows(lock: AppLock) {
    val context = LocalContext.current
    val enabled by lock.enabled.collectAsState()
    val delay by lock.delay.collectAsState()
    var noScreenLock by remember { mutableStateOf(false) }
    var chooseDelay by remember { mutableStateOf(false) }
    val switch = rememberLauncherForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        if (it.resultCode == Activity.RESULT_OK) lock.setEnabled(!lock.enabled.value)
    }

    SwitchRow(
        title = stringResource(R.string.app_lock),
        subtitle = stringResource(R.string.app_lock_hint),
        checked = enabled,
        onCheckedChange = { want ->
            when {
                want && !AppLock.available(context) -> noScreenLock = true
                else -> switch.launch(Intent(context, LockActivity::class.java))
            }
        },
    )
    if (enabled) ListItem(
        modifier = Modifier.clickable { chooseDelay = true },
        headlineContent = { Text(stringResource(R.string.app_lock_delay)) },
        supportingContent = { Text(delayText(delay)) },
    )

    if (noScreenLock) AlertDialog(
        onDismissRequest = { noScreenLock = false },
        title = { Text(stringResource(R.string.app_lock)) },
        text = { Text(stringResource(R.string.app_lock_no_screen_lock)) },
        confirmButton = {
            TextButton(onClick = {
                noScreenLock = false
                LockActivity.openScreenLockSettings(context)
            }) { Text(stringResource(R.string.app_lock_set_up)) }
        },
        dismissButton = { TextButton(onClick = { noScreenLock = false }) { Text(stringResource(R.string.cancel)) } },
    )

    if (chooseDelay) AlertDialog(
        onDismissRequest = { chooseDelay = false },
        title = { Text(stringResource(R.string.app_lock_delay)) },
        text = {
            Column {
                AppLock.DELAYS.forEach { ms ->
                    ListItem(
                        modifier = Modifier.clickable {
                            lock.setDelay(ms)
                            chooseDelay = false
                        },
                        headlineContent = { Text(delayText(ms)) },
                        leadingContent = { RadioButton(selected = ms == delay, onClick = null) },
                        colors = ListItemDefaults.colors(containerColor = Color.Transparent),
                    )
                }
            }
        },
        confirmButton = {},
        dismissButton = { TextButton(onClick = { chooseDelay = false }) { Text(stringResource(R.string.cancel)) } },
    )
}

@Composable
private fun delayText(ms: Long): String =
    if (ms == 0L) stringResource(R.string.app_lock_at_once)
    else (ms / 60_000).toInt().let { pluralStringResource(R.plurals.app_lock_minutes, it, it) }
