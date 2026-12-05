package io.github.svenbuild.fylvo.android.ui.login

import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.util.UiText
import org.junit.Assert.assertEquals
import org.junit.Test

class LoginErrorTest {
    @Test
    fun otherCodesNeverShowTheServerText() {
        val text = LoginViewModel.serverError(40099, "Some internal server text")
        assertEquals(R.string.login_failed_code, (text as UiText.Res).id)
    }

    // The real server answers refusals with HTTP 200, a code and no data.
    @Test
    fun successAndTwoFactorStepGoOn() {
        assertEquals(null, LoginViewModel.loginRefusal(true, 200, 0, "", hasData = true))
        assertEquals(null, LoginViewModel.loginRefusal(true, 200, 203, "", hasData = true))
    }
}
