package io.github.svenbuild.fylvo.android.data.prefs

import org.junit.Assert.assertEquals
import org.junit.Test

class RecentFoldersTest {
    @Test fun onlyFoldersBelowMyFilesWithAnId() =
        assertEquals(emptyList<Any>(), decodeRecent("cloudreve://abc@share/x 1\ncloudreve://my 2\ncloudreve://my/a\n\ncloudreve://my/a "))
}
