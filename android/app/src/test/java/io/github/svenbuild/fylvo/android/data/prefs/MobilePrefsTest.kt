package io.github.svenbuild.fylvo.android.data.prefs

import io.github.svenbuild.fylvo.android.api.ApiResponse
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.api.FylvoPrefs
import io.github.svenbuild.fylvo.android.api.decodeApiResponse
import io.github.svenbuild.fylvo.android.data.ApiException
import io.github.svenbuild.fylvo.android.ui.theme.DarkColors
import io.github.svenbuild.fylvo.android.ui.theme.fylvoColorScheme
import kotlinx.serialization.json.Json
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.serializer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Assert.fail
import org.junit.Test
import retrofit2.Response

/** Fylvo: the rules of the customisation (MobilePrefs, Accents, answers of the server). */
class MobilePrefsTest {
    private val json = Json { ignoreUnknownKeys = true; coerceInputValues = true }
    private fun text(name: String) = javaClass.classLoader!!.getResource("prefs/$name.json")!!.readText()
    private fun mobile(text: String): JsonObject = json.parseToJsonElement(text) as JsonObject

    // ---- the server's answers ----------------------------------------------

    @Test
    fun prefsOfTheServerAreRead() {
        val prefs = decodeApiResponse(json, serializer<FylvoPrefs>(), text("prefs")).data!!
        assertEquals("compact", prefs.view.density)
        assertEquals("#7484F4", prefs.appearance.accent)
        assertTrue(prefs.customized.isEmpty())
        assertEquals(listOf("RaC9"), prefs.favorites)
        assertTrue(prefs.sidebar.items.first { it.type == "home" }.hidden)
        assertEquals(5, prefs.home.widgets.size)
        // Without customisation: like the device, compact, today's tabs, no swipes.
        assertEquals(ThemeMode.SYSTEM, MobilePrefs.mode(prefs))
        assertEquals(Density.COMPACT, MobilePrefs.density(prefs))
        assertEquals(MobilePrefs.DEFAULT_TABS, MobilePrefs.tabs(prefs.mobile))
        assertEquals(SwipePrefs(), MobilePrefs.swipe(prefs.mobile))
    }

    @Test
    fun otherAccentsGetReadableText() {
        val teal = Accent("#2EC4B6", 0xFF2EC4B6.toInt(), 0xFF0F8C81.toInt())
        val dark = fylvoColorScheme(true, teal)
        assertEquals(0xFF2EC4B6.toInt(), dark.primary.value.shr(32).toInt())
        listOf(Accent("#F5A524", 0xFFF5A524.toInt(), 0xFFB07205.toInt()), teal).forEach { a ->
            listOf(a.dark, a.light).forEach { c -> assertTrue(Accents.contrast(c, Accents.onColor(c)) >= 3.0) }
        }
        // Surfaces stay the Fylvo ones.
        assertEquals(DarkColors.surface, dark.surface)
        assertEquals(DarkColors.background, dark.background)
    }

    @Test
    fun outcomes() {
        fun <T> rsp(code: Int, body: String): Response<ApiResponse<T>> {
            return if (code in 200..299) {
                @Suppress("UNCHECKED_CAST")
                Response.success(code, decodeApiResponse(json, serializer<Unit>(), body) as ApiResponse<T>)
            } else Response.error(code, body.toResponseBody("text/plain".toMediaType()))
        }
        assertEquals(Outcome.Missing, outcomeOf(rsp<Unit>(404, "404 page not found")))
        assertEquals(Outcome.Missing, outcomeOf(rsp<Unit>(200, """{"code":404,"msg":"Not found"}""")))
        assertEquals(Outcome.Failed, outcomeOf(rsp<Unit>(502, "Bad gateway")))
        assertEquals(Outcome.Refused(40001, "Invalid"), outcomeOf(rsp<Unit>(200, """{"code":40001,"msg":"Invalid"}""")))
        // An empty success answer counts only where none is expected (a change), else it is a failure.
        assertTrue(outcomeOf(rsp<Unit>(200, """{"code":0}"""), emptyOk = true) is Outcome.Found)
        assertEquals(Outcome.Failed, outcomeOf(rsp<Unit>(200, """{"code":0}""")))
        try {
            outcomeOf(rsp<Unit>(200, """{"code":401,"msg":"Login required"}"""))
            fail("login required must throw")
        } catch (e: ApiException) {
            assertEquals(ApiException.CODE_LOGIN_REQUIRED, e.code)
        }
    }

    // ---- tabs ----------------------------------------------------------------

    @Test
    fun tabsFromMobile() {
        assertEquals(
            listOf(Place.Home, Place.Files, Place.Favorites, Place.Account),
            MobilePrefs.tabs(mobile("""{"v":1,"tabs":["home","files","favorites","account"]}""")),
        )
        // Files and Account are always there; Account last when missing.
        assertEquals(
            listOf(Place.Favorites, Place.Tags, Place.Files, Place.Account),
            MobilePrefs.tabs(mobile("""{"tabs":["favorites","tags"]}""")),
        )
        // Unknown, repeated, broken: skipped. Only Files + Account left: the default.
        assertEquals(MobilePrefs.DEFAULT_TABS, MobilePrefs.tabs(mobile("""{"tabs":["calendar","files","files",3,"account"]}""")))
        assertEquals(MobilePrefs.DEFAULT_TABS, MobilePrefs.tabs(mobile("""{"tabs":"home"}""")))
        assertEquals(MobilePrefs.DEFAULT_TABS, MobilePrefs.tabs(null))
        // At most five, Files and Account kept.
        assertEquals(
            listOf(Place.Home, Place.Shared, Place.Favorites, Place.Files, Place.Account),
            MobilePrefs.tabs(mobile("""{"tabs":["home","shared","favorites","tags","recent","files","account"]}""")),
        )
    }

    @Test
    fun tabsWithLinksStoragesAndCategories() {
        val m = mobile("""{"tabs":["link:cloudreve://my/Projects","connected:abc","category:image","category:books","link:https://x","files","account"]}""")
        assertEquals(
            listOf(Place.Link("cloudreve://my/Projects"), Place.Storage("abc"), Place.Category("image"), Place.Files, Place.Account),
            MobilePrefs.tabs(m),
        )
        // A shortcut or storage that is gone is skipped.
        assertEquals(
            listOf(Place.Category("image"), Place.Files, Place.Account),
            MobilePrefs.tabs(m, linkExists = { false }, storageExists = { false }),
        )
    }

    @Test
    fun writingMobileKeepsOtherFields() {
        val current = mobile("""{"v":1,"swipe":{"left":"delete","right":"none"},"desktop":{"x":1}}""")
        val written = MobilePrefs.withTabs(current, listOf(Place.Favorites, Place.Home))
        assertEquals(JsonObject(mapOf("x" to JsonPrimitive(1))), written["desktop"])
        assertEquals(current["swipe"], written["swipe"])
        assertEquals(listOf("favorites", "home", "files", "account"), written["tabs"]!!.jsonArray.map { (it as JsonPrimitive).content })
        val swiped = MobilePrefs.withSwipe(written, SwipePrefs(SwipeAction.OFFLINE, SwipeAction.FAVORITE))
        assertEquals(SwipePrefs(SwipeAction.OFFLINE, SwipeAction.FAVORITE), MobilePrefs.swipe(swiped))
        assertEquals(written["tabs"], swiped["tabs"])
        assertEquals(SwipePrefs(SwipeAction.NONE, SwipeAction.DELETE), MobilePrefs.swipe(mobile("""{"swipe":{"left":"fly","right":"delete"}}""")))
    }

    // ---- account parts ---------------------------------------------------------

    // ---- star, colour and tags ---------------------------------------------------

    private fun file(path: String, id: String = "f1", owned: Boolean? = true, type: Int = 0, metadata: Map<String, String>? = null) =
        FileObject(type = type, id = id, name = path.substringAfterLast('/'), path = path, owned = owned, metadata = metadata)

    @Test
    fun starRules() {
        val none = emptySet<String>()
        val member: (String) -> Boolean? = { it == "m1" }
        assertEquals(StarState.CAN_ADD, MobilePrefs.starState(file("cloudreve://my/Projects"), none, member))
        assertEquals(StarState.CAN_REMOVE, MobilePrefs.starState(file("cloudreve://my/Projects"), setOf("f1"), member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://my"), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://trash/x"), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://shared_with_me/x"), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://d1@connected/x"), none, member))
        assertEquals(StarState.CAN_ADD, MobilePrefs.starState(file("cloudreve://m1@share/Doc.pdf", owned = false), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://p1@share/Doc.pdf", owned = false), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://m1@share/Doc.pdf", owned = true), none, member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://m1@share/Doc.pdf", owned = false), none) { null })
        // Whatever is a favourite can always lose its star (even a public link or a connected row).
        assertEquals(StarState.CAN_REMOVE, MobilePrefs.starState(file("cloudreve://p1@share/Doc.pdf", owned = false), setOf("f1"), member))
        assertEquals(StarState.NONE, MobilePrefs.starState(file("cloudreve://my/x", id = ""), none, member))
    }

    @Test
    fun metadataOnlyForTheOwner() {
        assertTrue(MobilePrefs.canEditMetadata(listOf(file("cloudreve://my/a"), file("cloudreve://my/b"))))
        assertFalse(MobilePrefs.canEditMetadata(listOf(file("cloudreve://my/a"), file("cloudreve://m1@share/b", owned = false))))
        assertFalse(MobilePrefs.canEditMetadata(listOf(file("cloudreve://m1@share/b", owned = true))))
        assertFalse(MobilePrefs.canEditMetadata(listOf(file("cloudreve://my"))))
        assertFalse(MobilePrefs.canEditMetadata(emptyList()))
    }

}

class SwipeAndViewTest {
    @org.junit.Test
    fun swipeRules() {
        val f = MobilePrefs::swipeAction
        org.junit.Assert.assertEquals(SwipeAction.DELETE, f(SwipeAction.DELETE, StarState.NONE, false, false, true, false))
        org.junit.Assert.assertNull(f(SwipeAction.DELETE, StarState.NONE, false, false, false, false))
        org.junit.Assert.assertNull(f(SwipeAction.DELETE, StarState.NONE, true, true, true, true))
        org.junit.Assert.assertNull(f(SwipeAction.SHARE, StarState.NONE, true, true, true, true))
        org.junit.Assert.assertNull(f(SwipeAction.FAVORITE, StarState.CAN_ADD, true, true, true, true))
        org.junit.Assert.assertEquals(SwipeAction.FAVORITE, f(SwipeAction.FAVORITE, StarState.CAN_REMOVE, true, true, true, true))
        org.junit.Assert.assertEquals(SwipeAction.FAVORITE, f(SwipeAction.FAVORITE, StarState.CAN_ADD, false, false, false, false))
        org.junit.Assert.assertNull(f(SwipeAction.NONE, StarState.CAN_ADD, true, true, true, false))
    }

}

class PlainNameTest {
    @org.junit.Test
    fun sharedNamesStayInTheChosenFolder() {
        val f = io.github.svenbuild.fylvo.android.work.UploadWorker::plainName
        org.junit.Assert.assertEquals("photo.jpg", f("photo.jpg"))
        org.junit.Assert.assertEquals(".._.._secret.txt", f("../../secret.txt"))
        org.junit.Assert.assertEquals("a_b_c", f("a/b\\c"))
        org.junit.Assert.assertEquals("upload.bin", f(".."))
        org.junit.Assert.assertEquals("upload.bin", f("  "))
    }
}
