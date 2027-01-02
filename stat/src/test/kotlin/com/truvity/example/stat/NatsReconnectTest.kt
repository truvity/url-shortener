package com.truvity.example.stat

import io.nats.client.Connection
import io.nats.client.Nats as NatsClient
import java.io.IOException
import java.net.InetAddress
import java.net.ServerSocket
import java.net.Socket
import java.time.Duration
import java.util.concurrent.CopyOnWriteArrayList
import java.util.concurrent.atomic.AtomicInteger
import kotlin.concurrent.thread
import kotlin.test.Test
import kotlin.test.assertEquals
import kotlin.test.assertNull

// More than the client's default of 60 reconnect attempts, so that both limits are passed: that one, and the one on
// repeated authorisation errors, which is two.
private const val REFUSALS = 65

/** As much of a broker as a login needs. It lets every client in, except for the next [refuse] logins. */
private class FakeBroker : AutoCloseable {
    val refuse = AtomicInteger()
    val refused = AtomicInteger()
    val accepted = AtomicInteger()
    private val server = ServerSocket(0, 50, InetAddress.getLoopbackAddress())
    private val clients = CopyOnWriteArrayList<Socket>()
    val url = "nats://127.0.0.1:${server.localPort}"

    init {
        thread(isDaemon = true) {
            while (!server.isClosed) {
                val client = try { server.accept() } catch (e: IOException) { break }
                clients += client
                thread(isDaemon = true) { try { serve(client) } catch (e: IOException) { client.close() } }
            }
        }
    }

    private fun serve(client: Socket) {
        val input = client.getInputStream().bufferedReader()
        val output = client.getOutputStream()
        fun send(line: String) {
            output.write("$line\r\n".toByteArray())
            output.flush()
        }
        send("""INFO {"server_id":"fake","version":"2.10.0","proto":1,"max_payload":1048576,"headers":true,"auth_required":true}""")
        var loggedIn = false
        while (true) {
            val line = input.readLine() ?: return
            if (!line.startsWith("PING")) continue
            if (!loggedIn) {
                if (refuse.getAndDecrement() > 0) {
                    refused.incrementAndGet()
                    send("-ERR 'Authorization Violation'")
                    client.close()
                    return
                }
                loggedIn = true
                accepted.incrementAndGet()
            }
            send("PONG")
        }
    }

    fun drop() = clients.forEach { it.close() }

    override fun close() {
        server.close()
        drop()
    }
}

class NatsReconnectTest {
    @Test
    fun `the connection survives refused logins`() {
        FakeBroker().use { broker ->
            val options =
                natsOptions(Nats(broker.url, null))
                    .reconnectWait(Duration.ofMillis(10))
                    .reconnectJitter(Duration.ZERO)
                    .build()
            NatsClient.connect(options).use { connection ->
                broker.refuse.set(REFUSALS)
                broker.drop()

                val deadline = System.nanoTime() + Duration.ofSeconds(30).toNanos()
                fun back() = broker.accepted.get() == 2 && connection.status == Connection.Status.CONNECTED
                while (!back() && connection.status != Connection.Status.CLOSED && System.nanoTime() < deadline) {
                    Thread.sleep(10)
                }

                assertEquals(
                    Connection.Status.CONNECTED,
                    connection.status,
                    "after ${broker.refused.get()} refused logins: ${connection.lastError}",
                )
                assertEquals(REFUSALS, broker.refused.get())
                connection.flush(Duration.ofSeconds(5))
            }
        }
    }

    @Test
    fun `subscribing is tried again until it works`() {
        var attempts = 0
        val subscription =
            subscribeWhile({ true }, Duration.ofMillis(1)) {
                if (++attempts < 3) throw IOException("no response from the broker")
                "subscribed"
            }

        assertEquals("subscribed", subscription)
        assertEquals(3, attempts)
    }

    @Test
    fun `subscribing is given up when the consumer stops`() {
        var attempts = 0
        val subscription =
            subscribeWhile<String>({ attempts < 2 }, Duration.ofMillis(1)) {
                attempts++
                throw IOException("no response from the broker")
            }

        assertNull(subscription)
        assertEquals(2, attempts)
    }
}
