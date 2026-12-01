package io.github.svenbuild.fylvo.android.data

import kotlinx.coroutines.async
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

@RunWith(RobolectricTestRunner::class)
@Config(sdk = [28, 34], application = android.app.Application::class)
class AppLockTest {
    private var time = 1_000_000L
    private val lock = start()

    /** A new process of the app. */
    private fun start() = AppLock(RuntimeEnvironment.getApplication()) { time }

    /** Switched on in the app, which is in front. */
    private fun on(delay: Long = 0L) = lock.apply {
        entered()
        setDelay(delay)
        setEnabled(true)
    }

    @Test fun offByDefault() {
        assertFalse(lock.isLocked())
        assertFalse(lock.locked.value)
        lock.entered()
        lock.left(false)
        time += 1_000_000
        lock.entered()
        assertFalse(lock.isLocked())
    }

    @Test fun switchedOnItLocksOnlyAfterTheAppWasLeft() {
        on()
        assertFalse(lock.isLocked())
        time += 10_000_000
        assertFalse("in front the whole time", lock.isLocked())
        lock.left(false)
        assertTrue(lock.isLocked())
    }

    @Test fun everyDelayLocksExactlyWhenItIsOver() {
        assertEquals(listOf(0L, 60_000L, 300_000L), AppLock.DELAYS)
        on()
        AppLock.DELAYS.filter { it > 0 }.forEach { delay ->
            lock.setDelay(delay)
            lock.left(false)
            time += delay - 1
            assertFalse(lock.isLocked())
            lock.entered()
            assertFalse(lock.locked.value)
            lock.left(false)
            time += delay
            assertTrue(lock.isLocked())
            lock.entered()
            assertTrue(lock.locked.value)
            lock.unlock()
        }
    }

    @Test fun aNewProcessIsLockedWhateverTheDelay() {
        on(delay = 300_000)
        val restarted = start()
        assertTrue(restarted.isLocked())
        assertTrue(restarted.locked.value)
        assertEquals(300_000L, restarted.delay.value)
    }

    @Test fun switchedOffStaysOff() {
        on()
        lock.setEnabled(false)
        lock.left(false)
        assertFalse(lock.isLocked())
        assertFalse(start().isLocked())
    }

    @Test fun lockedStaysLockedUntilTheUnlock() {
        on(delay = 60_000)
        lock.left(false)
        time += 60_000
        // Looked at and left again several times, never unlocked.
        repeat(3) {
            lock.entered()
            assertTrue(lock.locked.value)
            lock.left(false)
            assertTrue(lock.isLocked())
        }
        lock.entered()
        lock.unlock()
        assertFalse(lock.locked.value)
    }

    /** LockActivity unlocks, MainActivity below becomes visible before LockActivity is gone. */
    @Test fun theUnlockSurvivesTheChangeOfScreens() {
        on()
        lock.left(false)
        lock.entered()
        assertTrue(lock.isLocked())
        lock.entered()
        lock.left(false)
        lock.unlock()
        lock.entered()
        assertFalse(lock.isLocked())
        lock.left(false)
        assertFalse(lock.isLocked())
        lock.left(false)
        assertTrue(lock.isLocked())
    }

    @Test fun unlockedButNoScreenAnyMoreCountsAsLeft() {
        on(delay = 60_000)
        lock.left(false)
        time += 60_000
        lock.entered()
        lock.left(false)
        lock.unlock()
        assertFalse(lock.isLocked())
        time += 60_000
        assertTrue(lock.isLocked())
    }

    @Test fun aRebuiltScreenIsNotLeft() {
        on()
        lock.left(true)
        assertFalse(lock.isLocked())
        lock.entered()
        assertFalse(lock.isLocked())
        lock.left(false)
        assertTrue(lock.isLocked())
    }

    @OptIn(kotlinx.coroutines.ExperimentalCoroutinesApi::class)
    @Test fun whatOpensWaitsForTheUnlock() = kotlinx.coroutines.test.runTest(kotlinx.coroutines.test.UnconfinedTestDispatcher()) {
        fun waits() = async { lock.awaitUnlock() }
        assertTrue("off", waits().isCompleted)
        on()
        assertTrue("in front", waits().isCompleted)
        lock.left(false)
        val background = waits()
        lock.entered()
        val front = waits()
        assertFalse(background.isCompleted || front.isCompleted)
        lock.unlock()
        assertTrue(background.isCompleted && front.isCompleted)
        lock.left(false)
        val off = waits()
        assertFalse(off.isCompleted)
        lock.setEnabled(false)
        assertTrue(off.isCompleted)
    }
}
