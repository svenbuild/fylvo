package io.github.svenbuild.fylvo.android.util

import kotlinx.serialization.SerializationException
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.data.ApiException
import org.junit.Assert.assertEquals
import org.junit.Test
import java.net.SocketTimeoutException

class ErrorTextTest {
    private fun idOf(text: UiText): Int = (text as UiText.Res).id

    @Test
    fun parserAndPhoneErrorsNeverShowTheirText() {
        assertEquals(R.string.error_generic, idOf(ErrorText.of(SerializationException("Unexpected JSON token at offset 21"))))
        assertEquals(R.string.error_generic, idOf(ErrorText.of(IllegalStateException("boom"))))
        assertEquals(R.string.error_network, idOf(ErrorText.of(SocketTimeoutException("timeout"))))
        assertEquals(R.string.download_failed, idOf(ErrorText.of(ApiException(-1, "Empty download"), fallback = R.string.download_failed)))
        assertEquals(R.string.error_generic, idOf(ErrorText.of(ApiException(0, "API error 0"))))
    }
}
