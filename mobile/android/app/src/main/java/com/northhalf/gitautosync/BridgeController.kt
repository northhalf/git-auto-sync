package com.northhalf.gitautosync

import android.content.Context
import bridge.Bridge
import bridge.CredentialCallback
import bridge.EventCallback
import kotlinx.coroutines.CoroutineExceptionHandler
import kotlinx.coroutines.CoroutineScope
import kotlinx.coroutines.Dispatchers
import kotlinx.coroutines.SupervisorJob
import kotlinx.coroutines.flow.MutableStateFlow
import kotlinx.coroutines.flow.StateFlow
import kotlinx.coroutines.flow.asStateFlow
import kotlinx.coroutines.launch
import kotlinx.coroutines.sync.Mutex
import kotlinx.coroutines.sync.withLock
import kotlinx.coroutines.withContext
import kotlinx.serialization.Serializable
import kotlinx.serialization.json.Json

@Serializable
data class DashboardRepo(
    val path: String = "",
    val name: String = "",
    val status: String = "stopped",
    val stage: String = "",
    val lastSyncedAt: String = "",
    val branch: String = "",
    val remote: String = ""
)

@Serializable
data class DashboardState(
    val engineRunning: Boolean = false,
    val repos: List<DashboardRepo> = emptyList(),
    val globalSyncInterval: Int = 60,
    val globalDebounce: Int = 10,
    val authorName: String = "",
    val authorEmail: String = ""
)

@Serializable
data class RepoLocalConfig(
    val syncInterval: Int = 0,
    val debounce: Int = 0
)

@Serializable
data class SSHKeyPairResult(
    val privateKeyPEM: String = "",
    val publicKey: String = ""
)

object BridgeController {
    private val exceptionHandler = CoroutineExceptionHandler { _, _ -> }
    private val scope = CoroutineScope(SupervisorJob() + Dispatchers.IO + exceptionHandler)
    private val engineMutex = Mutex()
    private val json = Json { ignoreUnknownKeys = true }

    @Volatile
    private var appContext: Context? = null

    @Volatile
    private var credentialStore: CredentialStore? = null

    private val _dashboard = MutableStateFlow(DashboardState())
    val dashboard: StateFlow<DashboardState> = _dashboard.asStateFlow()

    private val _logs = MutableStateFlow<List<String>>(emptyList())
    val logs: StateFlow<List<String>> = _logs.asStateFlow()

    private val _credentials = MutableStateFlow<List<StoredCredential>>(emptyList())
    val credentials: StateFlow<List<StoredCredential>> = _credentials.asStateFlow()

    @Synchronized
    fun init(context: Context) {
        if (appContext != null) return
        val app = context.applicationContext
        appContext = app
        val store = CredentialStore(app)
        credentialStore = store
        _credentials.value = store.list()

        val events = object : EventCallback {
            override fun onAlert(title: String?, body: String?) {
                NotificationHelper.showAlert(
                    app,
                    title ?: app.getString(R.string.app_name),
                    body ?: ""
                )
            }

            override fun onStateChanged() {
                scope.launch { refreshDashboard() }
            }
        }

        val creds = object : CredentialCallback {
            override fun getCredential(remoteURL: String?): String {
                return store.resolveForRemoteJSON(remoteURL.orEmpty())
            }
        }

        Bridge.initialize(app.filesDir.absolutePath, events, creds)
        scope.launch {
            refreshDashboard()
            refreshLogs()
        }
    }

    suspend fun refreshDashboard() {
        withContext(Dispatchers.IO) {
            runCatching {
                val raw = Bridge.getDashboardJSON()
                _dashboard.value = json.decodeFromString<DashboardState>(raw)
            }
        }
    }

    suspend fun refreshLogs(maxLines: Int = 300) {
        withContext(Dispatchers.IO) {
            runCatching {
                val raw = Bridge.readLogsJSON(maxLines)
                _logs.value = json.decodeFromString<List<String>>(raw)
            }
        }
    }

    suspend fun startEngineSafe(): Result<Unit> = withContext(Dispatchers.IO) {
        engineMutex.withLock {
            runCatching {
                Bridge.startEngine()
                refreshDashboard()
            }
        }
    }

    fun stopEngineAsync() {
        scope.launch {
            engineMutex.withLock {
                runCatching {
                    Bridge.stopEngine()
                    refreshDashboard()
                }
            }
        }
    }

    fun notifyWake() {
        runCatching { Bridge.notifyWake() }
    }

    suspend fun syncAllSafe(): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            Bridge.syncAllOnce()
            refreshDashboard()
        }
    }

    suspend fun addRepo(path: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            Bridge.addRepo(path.trim())
            refreshDashboard()
        }
    }

    suspend fun cloneRepo(remoteURL: String, targetDir: String, branch: String): Result<Unit> =
        withContext(Dispatchers.IO) {
            runCatching {
                Bridge.cloneRepo(remoteURL.trim(), targetDir.trim(), branch.trim())
                refreshDashboard()
            }
        }

    suspend fun removeRepo(path: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            Bridge.removeRepo(path)
            refreshDashboard()
        }
    }

    suspend fun triggerSync(path: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            Bridge.triggerSync(path)
            refreshDashboard()
            refreshLogs()
        }
    }

    suspend fun resumeRepo(path: String): Result<Unit> = withContext(Dispatchers.IO) {
        runCatching {
            Bridge.resumeRepo(path)
            refreshDashboard()
            refreshLogs()
        }
    }

    suspend fun getRepoLocalConfig(path: String): Result<RepoLocalConfig> = withContext(Dispatchers.IO) {
        runCatching {
            val raw = Bridge.getRepoLocalConfigJSON(path)
            json.decodeFromString<RepoLocalConfig>(raw)
        }
    }

    suspend fun saveRepoLocalConfig(path: String, syncInterval: Int, debounce: Int): Result<Unit> =
        withContext(Dispatchers.IO) {
            runCatching {
                Bridge.saveRepoLocalConfig(path, syncInterval, debounce)
                refreshDashboard()
            }
        }

    suspend fun saveGlobalConfig(syncInterval: Int, debounce: Int): Result<Unit> =
        withContext(Dispatchers.IO) {
            runCatching {
                Bridge.saveGlobalConfig(syncInterval, debounce)
                refreshDashboard()
            }
        }

    suspend fun saveGitAuthor(name: String, email: String): Result<Unit> =
        withContext(Dispatchers.IO) {
            runCatching {
                Bridge.saveGitAuthor(name, email)
                refreshDashboard()
            }
        }

    suspend fun generateSSHKeyPair(comment: String): Result<SSHKeyPairResult> =
        withContext(Dispatchers.IO) {
            runCatching {
                val raw = Bridge.generateSSHKeyPair(comment)
                json.decodeFromString<SSHKeyPairResult>(raw)
            }
        }

    fun saveCredential(cred: StoredCredential) {
        val store = credentialStore ?: return
        store.save(cred)
        _credentials.value = store.list()
    }

    fun deleteCredential(id: String) {
        val store = credentialStore ?: return
        store.delete(id)
        _credentials.value = store.list()
    }
}
