package com.northhalf.gitautosync

import android.content.Context
import android.content.SharedPreferences
import androidx.security.crypto.EncryptedSharedPreferences
import androidx.security.crypto.MasterKey
import kotlinx.serialization.Serializable
import kotlinx.serialization.encodeToString
import kotlinx.serialization.json.Json
import java.net.URI
import java.util.UUID

@Serializable
data class StoredCredential(
    val id: String = UUID.randomUUID().toString(),
    val hostPattern: String,
    val type: String, // "https" or "ssh"
    val username: String = "",
    val password: String = "",
    val privateKeyPEM: String = "",
    val passphrase: String = "",
    val publicKey: String = ""
)

@Serializable
private data class BridgeCredentialPayload(
    val type: String,
    val username: String = "",
    val password: String = "",
    val privateKeyPEM: String = "",
    val passphrase: String = ""
)

class CredentialStore(context: Context) {
    private val json = Json { ignoreUnknownKeys = true }
    private val prefs: SharedPreferences = createEncryptedPrefs(context.applicationContext)

    private fun createEncryptedPrefs(appContext: Context): SharedPreferences {
        return try {
            val masterKey = MasterKey.Builder(appContext)
                .setKeyScheme(MasterKey.KeyScheme.AES256_GCM)
                .build()
            EncryptedSharedPreferences.create(
                appContext,
                PREFS_FILE,
                masterKey,
                EncryptedSharedPreferences.PrefKeyEncryptionScheme.AES256_SIV,
                EncryptedSharedPreferences.PrefValueEncryptionScheme.AES256_GCM
            )
        } catch (_: Exception) {
            appContext.getSharedPreferences(PREFS_FILE + "_fallback", Context.MODE_PRIVATE)
        }
    }

    @Synchronized
    fun list(): List<StoredCredential> {
        val raw = prefs.getString(KEY_ITEMS, null) ?: return emptyList()
        return try {
            json.decodeFromString<List<StoredCredential>>(raw)
        } catch (_: Exception) {
            emptyList()
        }
    }

    @Synchronized
    fun save(item: StoredCredential) {
        val current = list().filterNot { it.id == item.id } + item
        prefs.edit().putString(KEY_ITEMS, json.encodeToString(current)).apply()
    }

    @Synchronized
    fun delete(id: String) {
        val current = list().filterNot { it.id == id }
        prefs.edit().putString(KEY_ITEMS, json.encodeToString(current)).apply()
    }

    fun resolveForRemoteJSON(remoteURL: String): String {
        val items = list()
        if (items.isEmpty()) return ""

        val trimmedURL = remoteURL.trim()
        val expectedType = if (
            trimmedURL.startsWith("http://", ignoreCase = true) ||
            trimmedURL.startsWith("https://", ignoreCase = true)
        ) {
            "https"
        } else {
            "ssh"
        }

        val (host, repoPath) = extractHostAndPath(trimmedURL)
        val matched = items
            .filter { it.hostPattern.isNotBlank() && it.type.equals(expectedType, ignoreCase = true) }
            .sortedByDescending {
                val pat = it.hostPattern.trim()
                if (pat == "*") 0 else pat.length
            }
            .firstOrNull { item -> matchesHostPattern(item.hostPattern, host, repoPath) }
            ?: return ""

        return json.encodeToString(
            BridgeCredentialPayload(
                type = matched.type,
                username = matched.username,
                password = matched.password,
                privateKeyPEM = matched.privateKeyPEM,
                passphrase = matched.passphrase
            )
        )
    }

    private fun matchesHostPattern(pattern: String, host: String, repoPath: String): Boolean {
        var pat = pattern.trim().lowercase()
        for (scheme in listOf("https://", "http://", "ssh://")) {
            if (pat.startsWith(scheme)) {
                pat = pat.removePrefix(scheme)
                break
            }
        }
        pat = pat.trimEnd('/')
        if (pat.isEmpty()) return false
        if (pat == "*") return true
        if (host.isEmpty()) return false

        val slash = pat.indexOf('/')
        if (slash >= 0) {
            val patHost = pat.substring(0, slash)
            val patPath = pat.substring(slash + 1).trimStart('/').removeSuffix(".git").trimEnd('/')
            if (!hostMatches(patHost, host)) return false
            if (patPath.isEmpty()) return true
            return repoPath == patPath || repoPath.startsWith("$patPath/")
        }
        return hostMatches(pat, host)
    }

    private fun hostMatches(patHost: String, host: String): Boolean {
        if (patHost == "*") return true
        if (patHost.startsWith("*.")) {
            val suffix = patHost.removePrefix("*")
            return host.endsWith(suffix) && host.length > suffix.length
        }
        return host == patHost
    }

    private fun extractHostAndPath(remoteURL: String): Pair<String, String> {
        if (remoteURL.contains("://")) {
            return try {
                val uri = URI(remoteURL)
                val host = uri.host.orEmpty().lowercase()
                val path = uri.path.orEmpty().trimStart('/').removeSuffix(".git").trimEnd('/').lowercase()
                host to path
            } catch (_: Exception) {
                "" to ""
            }
        }
        val at = remoteURL.indexOf('@')
        val colon = remoteURL.indexOf(':')
        if (colon > 0) {
            val host = if (at in 0 until colon) {
                remoteURL.substring(at + 1, colon)
            } else {
                remoteURL.substring(0, colon)
            }.lowercase()
            val path = remoteURL.substring(colon + 1).trimStart('/').removeSuffix(".git").trimEnd('/').lowercase()
            return host to path
        }
        return "" to ""
    }

    companion object {
        private const val PREFS_FILE = "git_auto_sync_keystore_creds"
        private const val KEY_ITEMS = "credentials_v1"
    }
}
