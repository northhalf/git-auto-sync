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

        val host = extractHost(trimmedURL)
        val matched = items
            .filter { it.hostPattern.isNotBlank() && it.type.equals(expectedType, ignoreCase = true) }
            .sortedByDescending { if (it.hostPattern == "*") 0 else it.hostPattern.length }
            .firstOrNull { item ->
                val pat = item.hostPattern.trim()
                when {
                    pat == "*" -> true
                    trimmedURL.contains(pat, ignoreCase = true) -> true
                    host.isNotEmpty() && host.equals(pat, ignoreCase = true) -> true
                    else -> false
                }
            } ?: return ""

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

    private fun extractHost(remoteURL: String): String {
        if (remoteURL.contains("://")) {
            return try {
                URI(remoteURL).host.orEmpty()
            } catch (_: Exception) {
                ""
            }
        }
        val at = remoteURL.indexOf('@')
        val colon = remoteURL.indexOf(':')
        if (at >= 0 && colon > at) {
            return remoteURL.substring(at + 1, colon)
        }
        return ""
    }

    companion object {
        private const val PREFS_FILE = "git_auto_sync_keystore_creds"
        private const val KEY_ITEMS = "credentials_v1"
    }
}
