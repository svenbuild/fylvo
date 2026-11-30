package io.github.svenbuild.fylvo.android.data

import android.content.Context

/** Fylvo: where each video was left, on this phone only (the last [MAX] videos; gone at sign-out). */
class PlaybackPositions(context: Context) {
    private val prefs = context.getSharedPreferences("video_positions", Context.MODE_PRIVATE)

    /** Where to start the video [fileId], in ms. */
    fun get(fileId: String): Long = prefs.getString(fileId, null)?.substringBefore(' ')?.toLongOrNull() ?: 0L

    fun set(fileId: String, positionMs: Long, durationMs: Long) {
        val keep = resumePosition(positionMs, durationMs)
        if (fileId.isEmpty() || (keep == 0L && !prefs.contains(fileId))) return
        val edit = prefs.edit()
        if (keep == 0L) edit.remove(fileId) else edit.putString(fileId, "$keep ${System.currentTimeMillis()}")
        prefs.all.entries.filter { it.key != fileId }
            .sortedByDescending { (it.value as? String)?.substringAfter(' ')?.toLongOrNull() ?: 0L }
            .drop(MAX - 1).forEach { edit.remove(it.key) }
        edit.apply()
    }

    fun clear() = prefs.edit().clear().apply()

    companion object {
        private const val MAX = 100
        private const val SHORT_MS = 2 * 60 * 1000L
        private const val START_MS = 5_000L

        /** What is remembered of [positionMs]: nothing for short videos, at the very start and in the last 5 %. */
        fun resumePosition(positionMs: Long, durationMs: Long): Long =
            if (durationMs < SHORT_MS || positionMs < START_MS || positionMs > durationMs * 95 / 100) 0L else positionMs
    }
}
