package io.github.svenbuild.fylvo.android.ui.files

import androidx.compose.foundation.lazy.LazyListState
import androidx.compose.foundation.lazy.grid.LazyGridState
import androidx.compose.runtime.saveable.listSaver
import io.github.svenbuild.fylvo.android.util.CrUri

/** Fylvo: where each place (folder, category, search) was scrolled to, as a list and as a grid. */
class ScrollMemory {
    private val lists = LinkedHashMap<String, LazyListState>()
    private val grids = LinkedHashMap<String, LazyGridState>()

    fun list(place: String): LazyListState = lists.getOrPut(place) { LazyListState() }
    fun grid(place: String): LazyGridState = grids.getOrPut(place) { LazyGridState() }

    /** [place] starts at the top again. */
    fun forget(place: String) {
        lists.remove(place)
        grids.remove(place)
    }

    companion object {
        private const val MAX_SAVED = 50

        /** The places visited first are left out; an address with a share password is never stored. */
        val Saver = listSaver<ScrollMemory, List<Any>>(
            save = { m ->
                m.lists.map { (place, s) -> listOf("list", place, s.firstVisibleItemIndex, s.firstVisibleItemScrollOffset) }.takeLast(MAX_SAVED)
                    .plus(m.grids.map { (place, s) -> listOf("grid", place, s.firstVisibleItemIndex, s.firstVisibleItemScrollOffset) }.takeLast(MAX_SAVED))
                    .filter { !CrUri.hasSecret(it[1] as String) && it[2] != 0 }
            },
            restore = { saved ->
                ScrollMemory().apply {
                    saved.forEach { (kind, place, index, offset) ->
                        if (kind == "list") lists[place as String] = LazyListState(index as Int, offset as Int)
                        else grids[place as String] = LazyGridState(index as Int, offset as Int)
                    }
                }
            },
        )
    }
}
