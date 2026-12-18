package com.truvity.example.stat

import java.io.IOException
import java.nio.file.Files
import java.nio.file.Path
import okhttp3.Interceptor
import okhttp3.Response

/** The header a caller of the peer listener proves who it is with. */
const val WORKLOAD_TOKEN_HEADER: String = "Workload-Token"

/**
 * Sends the workload token in [file] as the `Workload-Token` header of every
 * call to an https URL, beside the certificate the connection presents.
 *
 * The file is read afresh for every call, because a projected ServiceAccount
 * token rotates well inside its lifetime and a process that read it once would
 * send an expired one. A call to anything but https goes without, and without
 * reading the file: a bearer credential does not travel in cleartext. An
 * unreadable or empty file fails the call, loudly, rather than sending it
 * without a token to a listener that will refuse it for the wrong stated
 * reason. The same contract as the Go components' workloadtoken.Transport.
 *
 * The failure is an [IOException] because that is what OkHttp turns into a
 * failed call; anything else thrown from an interceptor would escape on the
 * dispatcher's thread.
 */
class WorkloadTokenInterceptor(private val file: Path) : Interceptor {
    override fun intercept(chain: Interceptor.Chain): Response {
        val request = chain.request()
        if (!request.url.isHttps) return chain.proceed(request)
        val token =
            try {
                Files.readString(file).trim()
            } catch (e: IOException) {
                throw IOException("read the workload token: ${e.message}", e)
            }
        if (token.isEmpty()) throw IOException("the workload token file $file is empty")
        return chain.proceed(request.newBuilder().header(WORKLOAD_TOKEN_HEADER, token).build())
    }
}
