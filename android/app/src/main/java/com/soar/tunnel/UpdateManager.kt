package com.soar.tunnel

import android.app.Activity
import android.app.ProgressDialog
import android.content.Context
import android.content.Intent
import android.net.Uri
import android.widget.Toast
import androidx.appcompat.app.AlertDialog
import androidx.core.content.FileProvider
import kotlinx.coroutines.*
import org.json.JSONObject
import java.io.File
import java.io.FileInputStream
import java.io.FileOutputStream
import java.net.HttpURLConnection
import java.net.URL
import java.security.MessageDigest


/** Pure helpers for update integrity checks; kept Android-free for tests. */
object UpdateVerification {
    /** Parse a `sha256sum`-format file and return the hash for [fileName]. */
    fun expectedHash(sumsText: String, fileName: String): String? {
        for (line in sumsText.lineSequence()) {
            val parts = line.trim().split(Regex("\\s+"), limit = 2)
            if (parts.size != 2) continue
            val name = parts[1].trim().removePrefix("*").substringAfterLast('/')
            if (name == fileName && parts[0].matches(Regex("[0-9a-fA-F]{64}"))) {
                return parts[0].lowercase()
            }
        }
        return null
    }

    fun sha256Hex(bytes: ByteArray): String =
        MessageDigest.getInstance("SHA-256").digest(bytes)
            .joinToString("") { "%02x".format(it) }

    fun sha256Hex(file: File): String {
        val digest = MessageDigest.getInstance("SHA-256")
        FileInputStream(file).use { input ->
            val buffer = ByteArray(64 * 1024)
            while (true) {
                val read = input.read(buffer)
                if (read <= 0) break
                digest.update(buffer, 0, read)
            }
        }
        return digest.digest().joinToString("") { "%02x".format(it) }
    }

    /** Colon-separated uppercase fingerprint, as shown by keytool/apksigner. */
    fun fingerprint(hex: String): String =
        hex.uppercase().chunked(2).joinToString(":")
}

object UpdateManager {
    private const val GITHUB_REPO = "mahdigholamipak/soar-tunnel"

    private fun getAppVersion(activity: Activity): String {
        return BuildConfig.VERSION_NAME
    }

    fun checkForUpdates(activity: Activity, silent: Boolean = false) {
        val currentVersion = getAppVersion(activity)
        CoroutineScope(Dispatchers.IO).launch {
            try {
                val url = URL("https://api.github.com/repos/$GITHUB_REPO/releases/latest")
                val conn = url.openConnection() as HttpURLConnection
                conn.connectTimeout = 8000
                conn.readTimeout = 8000
                conn.setRequestProperty("User-Agent", "SoarAndroidApp/1.0")

                if (conn.responseCode != 200) {
                    if (!silent) {
                        withContext(Dispatchers.Main) {
                            Toast.makeText(activity, "Failed to check updates (HTTP ${conn.responseCode})", Toast.LENGTH_SHORT).show()
                        }
                    }
                    return@launch
                }

                val response = conn.inputStream.bufferedReader().use { it.readText() }
                val json = JSONObject(response)
                val tagName = json.optString("tag_name", "").trim()
                val body = json.optString("body", "Bug fixes and performance improvements.")
                val remoteVer = tagName.removePrefix("v").trim()

                // Find APK asset and the release checksum file. The APK is
                // only installed after its SHA-256 matches SHA256SUMS.txt
                // from the same release.
                var apkDownloadUrl = ""
                var apkName = ""
                var sumsDownloadUrl = ""
                val assets = json.optJSONArray("assets")
                if (assets != null) {
                    for (i in 0 until assets.length()) {
                        val asset = assets.getJSONObject(i)
                        val name = asset.optString("name", "")
                        when {
                            name.endsWith(".apk", ignoreCase = true) -> {
                                apkDownloadUrl = asset.optString("browser_download_url", "")
                                apkName = name
                            }
                            name.equals("SHA256SUMS.txt", ignoreCase = true) ->
                                sumsDownloadUrl = asset.optString("browser_download_url", "")
                        }
                    }
                }

                val hasUpdate = isNewerVersion(remoteVer, currentVersion)

                withContext(Dispatchers.Main) {
                    if (hasUpdate && apkDownloadUrl.isNotBlank()) {
                        showUpdateDialog(activity, tagName, body, apkDownloadUrl, apkName, sumsDownloadUrl)
                    } else if (!silent) {
                        Toast.makeText(activity, "You have the latest version (v$currentVersion)", Toast.LENGTH_SHORT).show()
                    }
                }
            } catch (e: Exception) {
                if (!silent) {
                    withContext(Dispatchers.Main) {
                        Toast.makeText(activity, "Check update failed: ${e.message}", Toast.LENGTH_SHORT).show()
                    }
                }
            }
        }
    }

    private fun isNewerVersion(remote: String, current: String): Boolean {
        try {
            val rParts = remote.split(".").map { it.toIntOrNull() ?: 0 }
            val cParts = current.split(".").map { it.toIntOrNull() ?: 0 }
            val maxLen = maxOf(rParts.size, cParts.size)
            for (i in 0 until maxLen) {
                val r = rParts.getOrElse(i) { 0 }
                val c = cParts.getOrElse(i) { 0 }
                if (r > c) return true
                if (r < c) return false
            }
        } catch (e: Exception) { }
        return false
    }

    private fun showUpdateDialog(
        activity: Activity,
        newVersion: String,
        notes: String,
        downloadUrl: String,
        apkName: String,
        sumsDownloadUrl: String
    ) {
        AlertDialog.Builder(activity)
            .setTitle("New Update Available ($newVersion)")
            .setMessage("A new release of Soar Tunnel is available on GitHub.\n\n$notes\n\nWould you like to download and install it?")
            .setPositiveButton("Download & Install") { _, _ ->
                downloadAndInstallApk(activity, downloadUrl, apkName, sumsDownloadUrl, newVersion)
            }
            .setNegativeButton("Later", null)
            .show()
    }

    @Suppress("DEPRECATION")
    private fun downloadAndInstallApk(activity: Activity, downloadUrl: String, apkName: String, sumsDownloadUrl: String, version: String) {
        val progressDialog = ProgressDialog(activity).apply {
            setTitle("Downloading Update")
            setMessage("Downloading Soar Tunnel $version...")
            isIndeterminate = false
            setProgressStyle(ProgressDialog.STYLE_HORIZONTAL)
            max = 100
            setCancelable(false)
            show()
        }

        CoroutineScope(Dispatchers.IO).launch {
            val cacheDir = activity.cacheDir
            val apkFile = File(cacheDir, "soar-update.apk")
            try {
                val url = URL(downloadUrl)
                val conn = url.openConnection() as HttpURLConnection
                conn.connectTimeout = 15000
                conn.readTimeout = 15000
                conn.connect()

                val fileLength = conn.contentLength
                val input = conn.inputStream
                val output = FileOutputStream(apkFile)

                val data = ByteArray(8192)
                var total: Long = 0
                var count: Int
                while (input.read(data).also { count = it } != -1) {
                    total += count
                    if (fileLength > 0) {
                        val progress = ((total * 100) / fileLength).toInt()
                        withContext(Dispatchers.Main) {
                            progressDialog.progress = progress
                        }
                    }
                    output.write(data, 0, count)
                }

                output.flush()
                output.close()
                input.close()

                // Integrity gate: never hand an unverified APK to the
                // installer. A missing checksum file or a hash mismatch
                // aborts the update.
                val expected = fetchExpectedHash(sumsDownloadUrl, apkName)
                val actual = UpdateVerification.sha256Hex(apkFile)
                if (expected == null || !expected.equals(actual, ignoreCase = true)) {
                    apkFile.delete()
                    withContext(Dispatchers.Main) {
                        progressDialog.dismiss()
                        AlertDialog.Builder(activity)
                            .setTitle("Update verification failed")
                            .setMessage(
                                "The downloaded update could not be verified against " +
                                "SHA256SUMS.txt from the GitHub release, so it was " +
                                "deleted and NOT installed.\n\n" +
                                "Download the APK manually from the official release page " +
                                "and check its SHA-256 before installing."
                            )
                            .setPositiveButton("OK", null)
                            .show()
                    }
                    return@launch
                }

                val newFingerprint = archiveSigningFingerprint(activity, apkFile)
                val currentFingerprint = installedSigningFingerprint(activity)
                withContext(Dispatchers.Main) {
                    progressDialog.dismiss()
                    confirmInstall(activity, apkFile, version, newFingerprint, currentFingerprint)
                }
            } catch (e: Exception) {
                withContext(Dispatchers.Main) {
                    progressDialog.dismiss()
                    Toast.makeText(activity, "Download failed: ${e.message}", Toast.LENGTH_LONG).show()
                }
            }
        }
    }

    private fun launchInstallIntent(context: Context, apkFile: File) {
        try {
            val contentUri = FileProvider.getUriForFile(
                context,
                "${context.packageName}.provider",
                apkFile
            )

            val installIntent = Intent(Intent.ACTION_VIEW).apply {
                setDataAndType(contentUri, "application/vnd.android.package-archive")
                addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
                addFlags(Intent.FLAG_ACTIVITY_NEW_TASK)
            }
            context.startActivity(installIntent)
        } catch (e: Exception) {
            Toast.makeText(context, "Could not open installer: ${e.message}", Toast.LENGTH_LONG).show()
        }
    }

    private fun fetchExpectedHash(sumsDownloadUrl: String, apkName: String): String? {
        if (sumsDownloadUrl.isBlank() || apkName.isBlank()) return null
        return try {
            val conn = URL(sumsDownloadUrl).openConnection() as HttpURLConnection
            conn.connectTimeout = 10000
            conn.readTimeout = 10000
            conn.setRequestProperty("User-Agent", "SoarAndroidApp/1.0")
            if (conn.responseCode != 200) return null
            val text = conn.inputStream.bufferedReader().use { it.readText() }
            UpdateVerification.expectedHash(text, apkName)
        } catch (_: Exception) {
            null
        }
    }

    /** SHA-256 fingerprint of the first signing certificate, or null. */
    private fun signingFingerprint(signatures: Array<out android.content.pm.Signature>?): String? {
        val cert = signatures?.firstOrNull() ?: return null
        return UpdateVerification.fingerprint(UpdateVerification.sha256Hex(cert.toByteArray()))
    }

    fun installedSigningFingerprint(context: Context): String? = try {
        val pm = context.packageManager
        if (android.os.Build.VERSION.SDK_INT >= 28) {
            val info = pm.getPackageInfo(
                context.packageName,
                android.content.pm.PackageManager.GET_SIGNING_CERTIFICATES
            )
            signingFingerprint(info.signingInfo?.apkContentsSigners)
        } else {
            @Suppress("DEPRECATION")
            val info = pm.getPackageInfo(
                context.packageName,
                android.content.pm.PackageManager.GET_SIGNATURES
            )
            @Suppress("DEPRECATION")
            signingFingerprint(info.signatures)
        }
    } catch (_: Exception) {
        null
    }

    private fun archiveSigningFingerprint(context: Context, apkFile: File): String? = try {
        val pm = context.packageManager
        if (android.os.Build.VERSION.SDK_INT >= 28) {
            val info = pm.getPackageArchiveInfo(
                apkFile.absolutePath,
                android.content.pm.PackageManager.GET_SIGNING_CERTIFICATES
            )
            signingFingerprint(info?.signingInfo?.apkContentsSigners)
        } else {
            @Suppress("DEPRECATION")
            val info = pm.getPackageArchiveInfo(
                apkFile.absolutePath,
                android.content.pm.PackageManager.GET_SIGNATURES
            )
            @Suppress("DEPRECATION")
            signingFingerprint(info?.signatures)
        }
    } catch (_: Exception) {
        null
    }

    private fun confirmInstall(
        activity: Activity,
        apkFile: File,
        version: String,
        newFingerprint: String?,
        currentFingerprint: String?
    ) {
        val signatureChanged = newFingerprint != null && currentFingerprint != null &&
            !newFingerprint.equals(currentFingerprint, ignoreCase = true)
        val message = StringBuilder()
        message.append("SHA-256 verified against the GitHub release.\n\n")
        if (newFingerprint != null) {
            message.append("Signing certificate (SHA-256):\n$newFingerprint\n\n")
        }
        if (signatureChanged) {
            // One-time key-rotation migration: Android refuses to update
            // across signing keys, so guide the manual path explicitly.
            message.append(
                "IMPORTANT: this release is signed with a NEW security key. " +
                "Android will not install it over the current version.\n\n" +
                "1. Export your profiles first.\n" +
                "2. Uninstall the current Soar app.\n" +
                "3. Install this verified APK manually.\n" +
                "4. Import your profiles.\n\n" +
                "Future updates will work normally again."
            )
        } else {
            message.append("Install Soar Tunnel $version now?")
        }
        AlertDialog.Builder(activity)
            .setTitle("Verified update $version")
            .setMessage(message.toString())
            .setPositiveButton(if (signatureChanged) "Open installer" else "Install") { _, _ ->
                launchInstallIntent(activity, apkFile)
            }
            .setNegativeButton("Later", null)
            .show()
    }
}
