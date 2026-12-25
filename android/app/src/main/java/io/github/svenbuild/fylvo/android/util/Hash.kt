package io.github.svenbuild.fylvo.android.util

import java.security.MessageDigest

internal fun ByteArray.toHex(): String = joinToString("") { "%02x".format(it) }

internal fun sha256Hex(text: String): String = MessageDigest.getInstance("SHA-256").digest(text.toByteArray()).toHex()
