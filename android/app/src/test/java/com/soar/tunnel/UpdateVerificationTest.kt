package com.soar.tunnel

import org.junit.Assert.assertEquals
import org.junit.Assert.assertNull
import org.junit.Test
import java.io.File

class UpdateVerificationTest {

    private val apkHash = "a".repeat(64)
    private val sums = """
        ${"b".repeat(64)}  soar-server-linux-amd64
        $apkHash  Soar-Android-ProxyOnly.apk
        ${"c".repeat(64)} *./dist/soar-client-linux-amd64
    """.trimIndent()

    @Test
    fun parsesHashForApk() {
        assertEquals(apkHash, UpdateVerification.expectedHash(sums, "Soar-Android-ProxyOnly.apk"))
    }

    @Test
    fun missingEntryReturnsNull() {
        assertNull(UpdateVerification.expectedHash(sums, "other.apk"))
        assertNull(UpdateVerification.expectedHash("", "Soar-Android-ProxyOnly.apk"))
        assertNull(UpdateVerification.expectedHash("not-a-hash  Soar-Android-ProxyOnly.apk", "Soar-Android-ProxyOnly.apk"))
    }

    @Test
    fun sha256KnownVector() {
        // SHA-256("abc")
        assertEquals(
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
            UpdateVerification.sha256Hex("abc".toByteArray())
        )
        val tmp = File.createTempFile("soar-hash", ".bin")
        try {
            tmp.writeBytes("abc".toByteArray())
            assertEquals(
                "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
                UpdateVerification.sha256Hex(tmp)
            )
        } finally {
            tmp.delete()
        }
    }

    @Test
    fun fingerprintFormat() {
        assertEquals("AB:CD:EF", UpdateVerification.fingerprint("abcdef"))
    }
}
