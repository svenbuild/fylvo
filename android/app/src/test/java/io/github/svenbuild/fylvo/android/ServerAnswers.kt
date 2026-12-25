package io.github.svenbuild.fylvo.android

import io.github.svenbuild.fylvo.android.api.ApiResponse
import io.github.svenbuild.fylvo.android.api.decodeApiResponse
import kotlinx.serialization.json.Json
import kotlinx.serialization.serializer
import okhttp3.MediaType.Companion.toMediaType
import okhttp3.ResponseBody.Companion.toResponseBody
import retrofit2.Response

/** The decoder settings of ApiClient.json. */
internal val appJson = Json { ignoreUnknownKeys = true; coerceInputValues = true }

/** The example answer [path] of the server (test resources). */
internal fun exampleText(path: String) = FakeServer::class.java.classLoader!!.getResource("$path.json")!!.readText()

internal inline fun <reified T> example(path: String): ApiResponse<T> = decodeApiResponse(appJson, serializer<T>(), exampleText(path))

/** The HTTP answer [status] with [body], as Retrofit hands it over. */
internal inline fun <reified T> httpAnswer(status: Int, body: String): Response<ApiResponse<T>> =
    if (status in 200..299) Response.success(status, decodeApiResponse(appJson, serializer<T>(), body))
    else Response.error(status, body.toResponseBody("application/json".toMediaType()))
