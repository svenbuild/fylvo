package io.github.svenbuild.fylvo.android

import android.content.ContentProvider
import android.content.ContentValues
import android.database.Cursor
import android.net.Uri

/** A provider of another app that holds nothing; [insertAt] answers inserts. */
class StubProvider(private val insertAt: (Uri) -> Uri?) : ContentProvider() {
    override fun onCreate() = true
    override fun query(uri: Uri, p: Array<String>?, s: String?, a: Array<String>?, o: String?): Cursor? = null
    override fun getType(uri: Uri): String? = null
    override fun insert(uri: Uri, values: ContentValues?): Uri? = insertAt(uri)
    override fun delete(uri: Uri, s: String?, a: Array<String>?) = 1
    override fun update(uri: Uri, values: ContentValues?, s: String?, a: Array<String>?) = 1
}
