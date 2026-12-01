package io.github.svenbuild.fylvo.android.data

import android.content.Context
import android.content.pm.PackageManager
import android.os.Build
import android.os.SystemClock
import androidx.biometric.BiometricManager
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_STRONG
import androidx.biometric.BiometricManager.Authenticators.BIOMETRIC_WEAK
import androidx.biometric.BiometricManager.Authenticators.DEVICE_CREDENTIAL
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.first

/**
 * Fylvo: the optional app lock (this phone only, off by default). The app is locked when its process
 * starts and after it was in the background for [delay]; LockActivity asks for the unlock. Only what
 * people see is locked: uploads, offline files and the folder backup run on.
 */
class AppLock(context: Context, private val now: () -> Long = SystemClock::elapsedRealtime) {
    private val prefs = context.getSharedPreferences("app_lock", Context.MODE_PRIVATE)
    private val _enabled = MutableStateFlow(prefs.getBoolean(ON, false))
    private val _delay = MutableStateFlow(prefs.getLong(DELAY, 0L))
    private val _locked = MutableStateFlow(_enabled.value)
    val enabled: StateFlow<Boolean> = _enabled
    val delay: StateFlow<Long> = _delay

    /** [isLocked] as a screen that is visible sees it. */
    val locked: StateFlow<Boolean> = _locked

    private var unlocked = false
    /** How many screens of the app are visible, and since when none is. */
    private var visible = 0
    private var leftAt: Long? = null

    @Synchronized
    fun isLocked(): Boolean = _enabled.value && !(unlocked && leftAt.let { it == null || now() - it < _delay.value })

    /** A screen of the app becomes visible. */
    @Synchronized
    fun entered() {
        if (isLocked()) unlocked = false
        visible++
        leftAt = null
        _locked.value = isLocked()
    }

    /** A screen is not visible any more ([rebuilt]: it comes back at once, e.g. in another language). */
    @Synchronized
    fun left(rebuilt: Boolean) {
        visible--
        if (visible == 0 && !rebuilt) leftAt = now()
    }

    @Synchronized
    fun unlock() {
        unlocked = true
        leftAt = if (visible > 0) null else now()
        _locked.value = isLocked()
    }

    /** Waits for the unlock, if the app is locked. */
    suspend fun awaitUnlock() {
        // In the background [locked] does not know it yet.
        synchronized(this) { _locked.value = isLocked() }
        _locked.first { !it }
    }

    /** Written before it counts. */
    @Synchronized
    fun setEnabled(on: Boolean) {
        if (!prefs.edit().putBoolean(ON, on).commit()) return
        _enabled.value = on
        unlock()
    }

    fun setDelay(ms: Long) {
        prefs.edit().putLong(DELAY, ms).apply()
        _delay.value = ms
    }

    /** Whether to offer the lock once: after an update, never on a new installation. */
    fun offered(context: Context): Boolean {
        if (prefs.getBoolean(OFFER_SEEN, false)) return false
        val app = context.packageManager.getPackageInfo(context.packageName, 0)
        if (app.firstInstallTime == app.lastUpdateTime) offerSeen()
        return app.firstInstallTime != app.lastUpdateTime && !_enabled.value && available(context)
    }

    fun offerSeen() {
        prefs.edit().putBoolean(OFFER_SEEN, true).commit()
    }

    companion object {
        private const val ON = "on"
        private const val DELAY = "delay"
        private const val OFFER_SEEN = "offer_seen"

        /** At once, 1 minute, 5 minutes. */
        val DELAYS = listOf(0L, 60_000L, 300_000L)

        /** Below Android 11 the phone's PIN can only be combined with any fingerprint or face. */
        val AUTHENTICATORS = (if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) BIOMETRIC_STRONG else BIOMETRIC_WEAK) or DEVICE_CREDENTIAL

        /** Android 10 without any such sensor: its prompt refuses the PIN too, the phone's own PIN page does not. */
        fun pinPageNeeded(context: Context): Boolean = Build.VERSION.SDK_INT == Build.VERSION_CODES.Q &&
            listOf(PackageManager.FEATURE_FINGERPRINT, PackageManager.FEATURE_IRIS, PackageManager.FEATURE_FACE)
                .none(context.packageManager::hasSystemFeature)

        /** The phone has a screen lock (PIN, pattern or password). */
        fun available(context: Context): Boolean =
            BiometricManager.from(context).canAuthenticate(AUTHENTICATORS) == BiometricManager.BIOMETRIC_SUCCESS
    }
}
