package io.github.svenbuild.fylvo.android

import android.app.KeyguardManager
import android.app.admin.DevicePolicyManager
import android.content.Context
import android.content.Intent
import android.os.Bundle
import android.view.WindowManager
import androidx.activity.addCallback
import androidx.activity.compose.setContent
import androidx.activity.enableEdgeToEdge
import androidx.activity.result.contract.ActivityResultContracts
import androidx.appcompat.app.AppCompatActivity
import androidx.biometric.BiometricPrompt
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.layout.systemBarsPadding
import androidx.compose.foundation.rememberScrollState
import androidx.compose.foundation.verticalScroll
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.outlined.Lock
import androidx.compose.material3.Button
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.Surface
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.collectAsState
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.style.TextAlign
import androidx.compose.ui.unit.dp
import androidx.core.content.ContextCompat
import androidx.lifecycle.lifecycleScope
import io.github.svenbuild.fylvo.android.data.AppLock
import io.github.svenbuild.fylvo.android.data.prefs.MobilePrefs
import io.github.svenbuild.fylvo.android.ui.theme.FylvoTheme
import kotlinx.coroutines.launch

/**
 * Fylvo: lies over MainActivity while the app is locked ([AppLock]) and asks for fingerprint, face or
 * the phone's PIN. MainActivity below keeps its state. Also asked before the lock is switched on
 * or off, which gets the result.
 */
class LockActivity : AppCompatActivity() {
    private val lock get() = (application as FylvoApp).appLock
    private lateinit var prompt: BiometricPrompt
    private var asking = false
    private val pinPage = registerForActivityResult(ActivityResultContracts.StartActivityForResult()) {
        asking = false
        if (it.resultCode == RESULT_OK) succeeded()
    }
    private var available by mutableStateOf(true)

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        window.addFlags(WindowManager.LayoutParams.FLAG_SECURE)
        enableEdgeToEdge()
        asking = savedInstanceState?.getBoolean(ASKING) == true
        prompt = BiometricPrompt(this, ContextCompat.getMainExecutor(this), object : BiometricPrompt.AuthenticationCallback() {
            override fun onAuthenticationSucceeded(result: BiometricPrompt.AuthenticationResult) = succeeded()

            // Cancelled or too many attempts: the button asks again.
            override fun onAuthenticationError(code: Int, text: CharSequence) {
                asking = false
            }
        })
        onBackPressedDispatcher.addCallback(this) {
            if (callingActivity != null) finish() else moveTaskToBack(true)
        }
        // The account's light/dark choice, also when the app starts locked.
        val accountPrefs = (application as FylvoApp).accountPrefs
        lifecycleScope.launch { runCatching { accountPrefs.restore() }.onFailure { accountPrefs.markRestored() } }
        setContent {
            val prefs by accountPrefs.state.collectAsState()
            if (prefs.restored) FylvoTheme(mode = MobilePrefs.mode(prefs.prefs.takeIf { prefs.usable })) { LockScreen() }
        }
    }

    override fun onStart() {
        super.onStart()
        lock.entered()
        // Unlocked meanwhile: there is nothing to ask.
        if (callingActivity == null && !lock.isLocked()) return finish()
        available = AppLock.available(this)
        if (!asking) ask()
    }

    override fun onStop() {
        super.onStop()
        lock.left(isChangingConfigurations)
    }

    override fun onSaveInstanceState(outState: Bundle) {
        super.onSaveInstanceState(outState)
        outState.putBoolean(ASKING, asking && (isChangingConfigurations || AppLock.pinPageNeeded(this)))
    }

    private fun succeeded() {
        lock.unlock()
        setResult(RESULT_OK)
        finish()
    }

    private fun ask() {
        if (!available) return
        asking = true
        val title = getString(
            if (callingActivity == null) R.string.app_lock_prompt
            else if (lock.enabled.value) R.string.app_lock_prompt_off
            else R.string.app_lock,
        )
        @Suppress("DEPRECATION")
        val pin = if (AppLock.pinPageNeeded(this)) getSystemService(KeyguardManager::class.java).createConfirmDeviceCredentialIntent(title, null) else null
        if (pin != null) pinPage.launch(pin)
        else prompt.authenticate(
            BiometricPrompt.PromptInfo.Builder()
                .setTitle(title)
                .setAllowedAuthenticators(AppLock.AUTHENTICATORS)
                .build(),
        )
    }

    @Composable
    private fun LockScreen() = Surface(Modifier.fillMaxSize()) {
        Column(
            Modifier.fillMaxSize().systemBarsPadding().verticalScroll(rememberScrollState()).padding(24.dp),
            verticalArrangement = Arrangement.spacedBy(16.dp, Alignment.CenterVertically),
            horizontalAlignment = Alignment.CenterHorizontally,
        ) {
            Icon(Icons.Outlined.Lock, contentDescription = null, modifier = Modifier.size(40.dp))
            Text(stringResource(if (lock.enabled.value) R.string.app_lock_locked else R.string.app_lock), style = MaterialTheme.typography.titleLarge)
            if (available) {
                Button(onClick = { ask() }) { Text(stringResource(R.string.app_lock_unlock)) }
            } else {
                Text(stringResource(R.string.app_lock_gone), textAlign = TextAlign.Center)
                Button(onClick = { openScreenLockSettings(this@LockActivity) }) { Text(stringResource(R.string.app_lock_set_up)) }
            }
        }
    }

    companion object {
        private const val ASKING = "asking"

        fun openScreenLockSettings(context: Context) {
            runCatching { context.startActivity(Intent(DevicePolicyManager.ACTION_SET_NEW_PASSWORD)) }
        }
    }
}
