package io.github.svenbuild.fylvo.android.provider

import android.app.AuthenticationRequiredException
import android.app.PendingIntent
import android.content.Context
import android.content.Intent
import android.database.Cursor
import android.database.MatrixCursor
import android.graphics.Point
import android.os.Binder
import android.os.CancellationSignal
import android.os.ParcelFileDescriptor
import android.os.Process
import android.provider.DocumentsContract
import android.provider.DocumentsContract.Document
import android.provider.DocumentsContract.Root
import android.provider.DocumentsProvider
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.flow.first
import kotlinx.coroutines.runBlocking
import io.github.svenbuild.fylvo.android.FylvoApp
import io.github.svenbuild.fylvo.android.MainActivity
import io.github.svenbuild.fylvo.android.R
import io.github.svenbuild.fylvo.android.api.FileObject
import io.github.svenbuild.fylvo.android.data.FileRepository
import io.github.svenbuild.fylvo.android.util.CrUri
import io.github.svenbuild.fylvo.android.util.localized
import java.io.File
import java.io.FileNotFoundException
import java.security.MessageDigest

/**
 * Exposes the Cloudreve filesystem to the system file picker / Files app.
 * Document IDs are the entries' `cloudreve://` URIs, matching the desktop
 * client's addressing scheme.
 *
 * Provider methods run on binder threads, so the suspend repository calls are
 * bridged with runBlocking. All network errors surface as
 * FileNotFoundException, which the Documents UI renders as "unavailable".
 */
class FylvoDocumentsProvider : DocumentsProvider() {

    private val repo: FileRepository
        get() = (context!!.applicationContext as FylvoApp).fileRepository

    private val app: FylvoApp
        get() = context!!.applicationContext as FylvoApp

    private val ioScope = Dispatchers.IO

    /** Not for the app itself: its folder backup may have a folder of Fylvo as its source. */
    private fun locked() = app.appLock.isLocked() && Binder.getCallingUid() != Process.myUid()

    /** Fylvo: with the app locked nothing is delivered; the system (its Files app) offers to open Fylvo. */
    private fun requireUnlocked() {
        if (!locked()) return
        val open = PendingIntent.getActivity(
            context, 0, Intent(context, MainActivity::class.java).setAction(Intent.ACTION_MAIN), PendingIntent.FLAG_IMMUTABLE,
        )
        throw AuthenticationRequiredException(Exception("Fylvo is locked"), open)
    }

    /** Asked again before anything is delivered: [read] may wait for the server. */
    private inline fun <T> unlocked(read: () -> T): T {
        requireUnlocked()
        return read().also { requireUnlocked() }
    }

    override fun onCreate(): Boolean = true

    override fun queryRoots(projection: Array<out String>?): Cursor {
        val cursor = MatrixCursor(projection ?: DEFAULT_ROOT_COLUMNS)
        // Fylvo: no root while nobody is signed in.
        val app = context?.applicationContext as? io.github.svenbuild.fylvo.android.FylvoApp ?: return cursor
        if (!runBlocking { app.sessionManager.isLoggedIn.first() }) return cursor
        cursor.newRow().apply {
            add(Root.COLUMN_ROOT_ID, ROOT_ID)
            add(Root.COLUMN_DOCUMENT_ID, ROOT_ID)
            add(Root.COLUMN_TITLE, "Fylvo")
            add(Root.COLUMN_SUMMARY, rootSummary())
            add(Root.COLUMN_FLAGS, Root.FLAG_SUPPORTS_SEARCH or Root.FLAG_SUPPORTS_IS_CHILD)
            add(Root.COLUMN_ICON, R.mipmap.ic_launcher)
            add(Root.COLUMN_MIME_TYPES, "*/*")
        }
        return cursor
    }

    private fun rootSummary(): String = runCatching {
        val base = runBlocking(ioScope) {
            (context!!.applicationContext as FylvoApp).apiClient.serverBase()
        }
        java.net.URI(base).host
    }.getOrNull() ?: ""

    override fun isChildDocument(parentDocumentId: String, documentId: String): Boolean =
        documentId != parentDocumentId && documentId.startsWith("${parentDocumentId.trimEnd('/')}/")

    override fun queryDocument(documentId: String, projection: Array<out String>?): Cursor {
        val cursor = MatrixCursor(projection ?: DEFAULT_DOC_COLUMNS)
        if (documentId == ROOT_ID) {
            cursor.newRow().apply {
                add(Document.COLUMN_DOCUMENT_ID, ROOT_ID)
                add(Document.COLUMN_DISPLAY_NAME, context!!.localized().getString(R.string.my_files))
                add(Document.COLUMN_MIME_TYPE, Document.MIME_TYPE_DIR)
                add(Document.COLUMN_FLAGS, 0)
            }
            return cursor
        }
        cursor.addFileRow(unlocked { findObject(documentId) })
        return cursor
    }

    override fun queryChildDocuments(
        parentDocumentId: String,
        projection: Array<out String>?,
        sortOrder: String?,
    ): Cursor {
        val cursor = MatrixCursor(projection ?: DEFAULT_DOC_COLUMNS)
        unlocked { runBlocking(ioScope) {
            var token: String? = null
            do {
                val page = repo.list(parentDocumentId, token)
                page.files.forEach { cursor.addFileRow(it) }
                token = page.pagination.nextToken
            } while (token != null)
        } }
        return cursor
    }

    override fun querySearchDocuments(rootId: String, query: String, projection: Array<out String>?): Cursor {
        val cursor = MatrixCursor(projection ?: DEFAULT_DOC_COLUMNS)
        // Name filter on the listing API; the full-text endpoint is off on stock servers.
        val encoded = java.net.URLEncoder.encode(query, "UTF-8").replace("+", "%20")
        val files = unlocked { runBlocking(ioScope) {
            runCatching { repo.list("${CrUri.MY_PREFIX}?name=$encoded&case_folding").files }.getOrDefault(emptyList())
        } }
        files.forEach { cursor.addFileRow(it) }
        return cursor
    }

    override fun openDocument(
        documentId: String,
        mode: String,
        signal: CancellationSignal?,
    ): ParcelFileDescriptor {
        if (mode.contains('w')) {
            throw FileNotFoundException("Fylvo documents are read-only here")
        }
        // Fylvo: a file kept offline is served from its copy on this phone (also without a connection);
        // a file edited on the phone from its working copy (read-only here as well).
        val app = context!!.applicationContext as FylvoApp
        val local = unlocked { runBlocking(ioScope) { app.offlineEdits.localCopy(documentId, online = true) } ?: fetchToCache(documentId) }
        return ParcelFileDescriptor.open(local, ParcelFileDescriptor.MODE_READ_ONLY)
    }

    override fun openDocumentThumbnail(
        documentId: String,
        sizeHint: Point?,
        signal: CancellationSignal?,
    ): android.content.res.AssetFileDescriptor {
        if (locked()) throw FileNotFoundException("Fylvo is locked")
        // Fylvo: any failure (network, a busy server) is "no thumbnail" for the system, never a crash.
        val local = try {
            runBlocking(ioScope) {
                val url = repo.thumbUrl(documentId)
                    ?: throw FileNotFoundException("No thumbnail")
                downloadTo(url, cacheFile("thumb", documentId))
            }
        } catch (e: FileNotFoundException) {
            throw e
        } catch (e: Exception) {
            throw FileNotFoundException("No thumbnail: ${e.javaClass.simpleName}")
        }
        if (locked()) throw FileNotFoundException("Fylvo is locked")
        val pfd = ParcelFileDescriptor.open(local, ParcelFileDescriptor.MODE_READ_ONLY)
        return android.content.res.AssetFileDescriptor(pfd, 0, local.length())
    }

    override fun deleteDocument(documentId: String) {
        requireUnlocked()
        runBlocking(ioScope) { repo.delete(listOf(documentId)) }
        notifyChange(documentId)
    }

    override fun renameDocument(documentId: String, displayName: String): String {
        requireUnlocked()
        runBlocking(ioScope) { repo.rename(documentId, displayName) }
        val newId = CrUri.join(CrUri.parent(documentId), displayName)
        notifyChange(documentId)
        return newId
    }

    private fun notifyChange(documentId: String) {
        context!!.contentResolver.notifyChange(
            DocumentsContract.buildDocumentUri(authority(), documentId),
            null,
        )
    }

    private fun authority(): String = "${context!!.packageName}.documents"

    /** Looks up a file by listing its parent directory. */
    private fun findObject(documentId: String): FileObject = runBlocking(ioScope) {
        val parent = CrUri.parent(documentId)
        var token: String? = null
        do {
            val page = repo.list(parent, token)
            page.files.firstOrNull { it.path == documentId }?.let { return@runBlocking it }
            token = page.pagination.nextToken
        } while (token != null)
        throw FileNotFoundException("Not found: $documentId")
    }

    private fun fetchToCache(documentId: String): File = runBlocking(ioScope) {
        val url = repo.downloadUrl(documentId)
        downloadTo(url, cacheFile("doc", documentId))
    }

    private suspend fun downloadTo(url: String, dest: File): File {
        val resp = repo.download(url)
        if (!resp.isSuccessful) {
            resp.errorBody()?.close()
            throw FileNotFoundException("Download failed: HTTP ${resp.code()}")
        }
        dest.parentFile?.mkdirs()
        resp.body()!!.byteStream().use { input ->
            dest.outputStream().use { output -> input.copyTo(output) }
        }
        return dest
    }

    private fun cacheFile(kind: String, documentId: String): File {
        val hash = MessageDigest.getInstance("SHA-256")
            .digest(documentId.toByteArray())
            .joinToString("") { "%02x".format(it) }
            .take(16)
        val ext = CrUri.fileName(documentId).substringAfterLast('.', "")
        val suffix = if (ext.isEmpty()) "" else ".$ext"
        return File(context!!.cacheDir, "docprovider/$kind-$hash$suffix")
    }

    private fun MatrixCursor.addFileRow(file: FileObject) {
        val isDir = file.isFolder
        val flags = Document.FLAG_SUPPORTS_DELETE or
            Document.FLAG_SUPPORTS_RENAME or
            (if (file.mayHaveThumbnail) Document.FLAG_SUPPORTS_THUMBNAIL else 0)
        newRow().apply {
            add(Document.COLUMN_DOCUMENT_ID, file.path)
            add(Document.COLUMN_DISPLAY_NAME, file.name)
            add(
                Document.COLUMN_MIME_TYPE,
                if (isDir) Document.MIME_TYPE_DIR
                else java.net.URLConnection.guessContentTypeFromName(file.name)
                    ?: "application/octet-stream",
            )
            add(Document.COLUMN_SIZE, if (isDir) null else file.size)
            add(Document.COLUMN_LAST_MODIFIED, parseInstant(file.updatedAt))
            add(Document.COLUMN_FLAGS, flags)
        }
    }

    private fun parseInstant(value: String): Long? {
        if (value.isBlank()) return null
        return runCatching { java.time.Instant.parse(value).toEpochMilli() }
            .recoverCatching { java.time.OffsetDateTime.parse(value).toInstant().toEpochMilli() }
            .getOrNull()
    }

    companion object {
        private const val ROOT_ID = CrUri.MY_PREFIX

        private val DEFAULT_ROOT_COLUMNS = arrayOf(
            Root.COLUMN_ROOT_ID,
            Root.COLUMN_DOCUMENT_ID,
            Root.COLUMN_TITLE,
            Root.COLUMN_SUMMARY,
            Root.COLUMN_FLAGS,
            Root.COLUMN_ICON,
            Root.COLUMN_MIME_TYPES,
        )

        private val DEFAULT_DOC_COLUMNS = arrayOf(
            Document.COLUMN_DOCUMENT_ID,
            Document.COLUMN_DISPLAY_NAME,
            Document.COLUMN_MIME_TYPE,
            Document.COLUMN_SIZE,
            Document.COLUMN_LAST_MODIFIED,
            Document.COLUMN_FLAGS,
        )
    }
}
