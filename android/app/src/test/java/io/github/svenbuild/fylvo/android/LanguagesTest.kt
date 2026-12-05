package io.github.svenbuild.fylvo.android

import androidx.appcompat.app.AppCompatDelegate
import androidx.core.os.LocaleListCompat
import io.github.svenbuild.fylvo.android.util.AppLanguage
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.annotation.Config

/** Every language of the app is found and has its own texts. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = android.app.Application::class)
class LanguagesTest {
    // From Android 13 on the system keeps the choice, which needs a real device.
    @Config(sdk = [28])
    @Test fun theChosenLanguageIsFoundAgain() {
        try {
            AppLanguage.entries.forEach {
                choose(it.tag)
                assertEquals(it, AppLanguage.current())
                AppLanguage.replaceRemoved()
                assertEquals(it, AppLanguage.current())
            }
        } finally {
            choose("")
        }
    }

    @Config(sdk = [28])
    @Test fun aRemovedLanguageBecomesEnglish() {
        try {
            listOf("fr", "es", "pt-BR", "it", "pl").forEach {
                choose(it)
                AppLanguage.replaceRemoved()
                assertEquals(AppLanguage.ENGLISH, AppLanguage.current())
            }
        } finally {
            choose("")
        }
    }

    private fun choose(tag: String) = AppCompatDelegate.setApplicationLocales(LocaleListCompat.forLanguageTags(tag))
}
