package io.github.svenbuild.fylvo.android.ui.login

import android.app.Application
import io.github.svenbuild.fylvo.android.FakeKeystore
import io.github.svenbuild.fylvo.android.FakeServer
import io.github.svenbuild.fylvo.android.api.ApiClient
import io.github.svenbuild.fylvo.android.data.SessionManager
import io.github.svenbuild.fylvo.android.waitUntil
import kotlinx.coroutines.runBlocking
import org.junit.After
import org.junit.Assert.assertEquals
import org.junit.Before
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Fylvo: the sign-in form after an expired sign-in, and the two-step code that sends itself. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = Application::class)
class LoginViewModelTest {
    private val server = FakeServer { request, body ->
        when {
            request.endsWith("/session/token") -> """{"code":203,"data":"session-1"}"""
            request.endsWith("/session/token/2fa") && "123456" in body -> """{"code":0,"data":{"user":{"id":"u1","email":"a@example.com"},"token":{"access_token":"a","refresh_token":"r"}}}"""
            request.endsWith("/session/token/2fa") -> """{"code":40022,"msg":"wrong"}"""
            else -> """{"code":404}"""
        }
    }
    private val session by lazy { SessionManager(RuntimeEnvironment.getApplication()) }
    private fun sentCodes() = server.requests.filter { it.first.endsWith("/2fa") }.size

    @Before fun start() = FakeKeystore.install()
    @After fun stop() = server.close()

    @Test fun afterAnExpiredSignInOnlyThePasswordIsMissing() {
        runBlocking {
            session.saveServerUrl(server.url)
            session.saveSession("a", "r", 0, "a@example.com", "A", "u1")
            session.clearSession()
        }
        val vm = LoginViewModel(session, ApiClient(session))
        waitUntil("prefilled") { vm.state.value.email == "a@example.com" && vm.state.value.serverUrl == server.url }
        assertEquals("", vm.state.value.password)
    }

    @Test fun afterASignOutTheFormIsEmpty() {
        runBlocking {
            session.saveServerUrl(server.url)
            session.saveSession("a", "r", 0, "a@example.com", "A", "u1")
            session.clear()
        }
        val vm = LoginViewModel(session, ApiClient(session))
        waitUntil("settled") { true }
        Thread.sleep(50)
        assertEquals("" to "", vm.state.value.serverUrl to vm.state.value.email)
    }

    @Test fun theCodeSendsItselfOnce() {
        val vm = LoginViewModel(session, ApiClient(session))
        vm.onServerUrlChange(server.url); vm.onEmailChange("a@example.com"); vm.onPasswordChange("secret")
        vm.login()
        waitUntil("asks for the code") { vm.state.value.twoFactorSessionId != null }
        vm.onOtpChange("11111")
        assertEquals(0, sentCodes())
        vm.onOtpChange("111111")
        vm.onOtpChange("111111")
        waitUntil("refused") { !vm.state.value.loading && vm.state.value.error != null }
        assertEquals(1, sentCodes())
        assertEquals("", vm.state.value.otp)
        // The same wrong code is not sent by itself again; a new one is.
        vm.onOtpChange("111111")
        assertEquals(1, sentCodes())
        vm.onOtpChange("12345")
        vm.onOtpChange("123456")
        waitUntil("signed in") { vm.state.value.loggedIn }
        assertEquals(2, sentCodes())
    }
}
