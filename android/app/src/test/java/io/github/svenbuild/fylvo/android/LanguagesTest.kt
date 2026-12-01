package io.github.svenbuild.fylvo.android

import androidx.appcompat.app.AppCompatDelegate
import androidx.core.os.LocaleListCompat
import io.github.svenbuild.fylvo.android.util.AppLanguage
import org.junit.Assert.assertEquals
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.RobolectricTestRunner
import org.robolectric.RuntimeEnvironment
import org.robolectric.annotation.Config

/** Every language of the app is found and has its own texts. */
@RunWith(RobolectricTestRunner::class)
@Config(sdk = [34], application = android.app.Application::class)
class LanguagesTest {
    private fun texts(tag: String): Pair<String, String> {
        RuntimeEnvironment.setQualifiers("+$tag")
        val app = RuntimeEnvironment.getApplication()
        return app.getString(R.string.language_device) to app.getString(R.string.activity_on)
    }

    @Test fun theDeviceOfAHistoryEntryKeepsItsSpaces() {
        val expected = mapOf("en" to " on ", "de" to " auf ", "fr" to " sur ", "es" to " en ", "pt-rBR" to " no ", "it" to " su ", "pl" to " na ")
        assertEquals(expected, expected.keys.associateWith { texts(it).second })
    }

    @Test fun everyLanguageHasItsOwnTexts() {
        val names = listOf("en", "de", "fr", "es", "pt-rBR", "it", "pl").map { texts(it).first }
        assertEquals(names.toSet().size, names.size)
        assertEquals("Device language", texts("ja").first)
    }

    // From Android 13 on the system keeps the choice, which needs a real device.
    @Config(sdk = [28])
    @Test fun theChosenLanguageIsFoundAgain() {
        try {
            AppLanguage.entries.forEach {
                AppCompatDelegate.setApplicationLocales(LocaleListCompat.forLanguageTags(it.tag))
                assertEquals(it, AppLanguage.current())
            }
        } finally {
            AppCompatDelegate.setApplicationLocales(LocaleListCompat.getEmptyLocaleList())
        }
    }
}
