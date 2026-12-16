package com.northhalf.gitautosync.ui

import android.Manifest
import android.content.Intent
import android.content.pm.PackageManager
import android.net.Uri
import android.os.Build
import android.os.Bundle
import android.os.Environment
import android.provider.DocumentsContract
import android.provider.Settings
import androidx.activity.ComponentActivity
import androidx.activity.compose.setContent
import androidx.activity.result.contract.ActivityResultContracts
import androidx.compose.foundation.layout.padding
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Description
import androidx.compose.material.icons.filled.Folder
import androidx.compose.material.icons.filled.Key
import androidx.compose.material.icons.filled.Settings
import androidx.compose.material3.Icon
import androidx.compose.material3.NavigationBar
import androidx.compose.material3.NavigationBarItem
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SnackbarHost
import androidx.compose.material3.SnackbarHostState
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableIntStateOf
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Modifier
import androidx.compose.ui.res.stringResource
import androidx.core.content.ContextCompat
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import androidx.lifecycle.lifecycleScope
import com.northhalf.gitautosync.BridgeController
import com.northhalf.gitautosync.R
import com.northhalf.gitautosync.ui.theme.GitAutoSyncTheme
import kotlinx.coroutines.launch
import java.io.File

class MainActivity : ComponentActivity() {
    private var onFolderPicked: ((String) -> Unit)? = null
    private var hasAllFilesAccess by mutableStateOf(checkAllFilesAccess())

    private val requestNotifPermission = registerForActivityResult(
        ActivityResultContracts.RequestPermission()
    ) { }

    private val pickTreeLauncher = registerForActivityResult(
        ActivityResultContracts.OpenDocumentTree()
    ) { uri ->
        val path = uri?.let(::resolveTreeUriToPath)
        if (!path.isNullOrBlank()) {
            onFolderPicked?.invoke(path)
        }
        onFolderPicked = null
    }

    override fun onCreate(savedInstanceState: Bundle?) {
        super.onCreate(savedInstanceState)
        BridgeController.init(this)

        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU) {
            if (ContextCompat.checkSelfPermission(this, Manifest.permission.POST_NOTIFICATIONS)
                != PackageManager.PERMISSION_GRANTED
            ) {
                requestNotifPermission.launch(Manifest.permission.POST_NOTIFICATIONS)
            }
        }

        setContent {
            GitAutoSyncTheme {
                GitAutoSyncRoot(
                    hasAllFilesAccess = hasAllFilesAccess,
                    onRequestAllFilesAccess = ::openAllFilesAccessSettings,
                    onRequestBatteryOptimizationExemption = ::openBatteryOptimizationSettings,
                    onPickFolder = { callback ->
                        onFolderPicked = callback
                        pickTreeLauncher.launch(null)
                    }
                )
            }
        }
    }

    override fun onResume() {
        super.onResume()
        hasAllFilesAccess = checkAllFilesAccess()
        lifecycleScope.launch { BridgeController.refreshDashboard() }
    }

    private fun checkAllFilesAccess(): Boolean {
        return if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            Environment.isExternalStorageManager()
        } else {
            true
        }
    }

    private fun openAllFilesAccessSettings() {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            runCatching {
                startActivity(
                    Intent(
                        Settings.ACTION_MANAGE_APP_ALL_FILES_ACCESS_PERMISSION,
                        Uri.parse("package:$packageName")
                    )
                )
            }.onFailure {
                runCatching {
                    startActivity(Intent(Settings.ACTION_MANAGE_ALL_FILES_ACCESS_PERMISSION))
                }
            }
        }
    }

    private fun openBatteryOptimizationSettings() {
        runCatching {
            val intent = Intent(Settings.ACTION_REQUEST_IGNORE_BATTERY_OPTIMIZATIONS).apply {
                data = Uri.parse("package:$packageName")
            }
            startActivity(intent)
        }.onFailure {
            runCatching {
                startActivity(Intent(Settings.ACTION_IGNORE_BATTERY_OPTIMIZATION_SETTINGS))
            }
        }
    }

    private fun resolveTreeUriToPath(uri: Uri): String? = runCatching {
        val docId = DocumentsContract.getTreeDocumentId(uri) ?: return@runCatching null
        if (docId.startsWith("raw:", ignoreCase = true)) {
            return@runCatching docId.substringAfter(':')
        }
        val parts = docId.split(":", limit = 2)
        val type = parts.getOrNull(0) ?: return@runCatching null
        val rel = parts.getOrNull(1).orEmpty()
        val root = Environment.getExternalStorageDirectory().absolutePath
        when {
            type.equals("primary", ignoreCase = true) ->
                if (rel.isEmpty()) root else File(root, rel).absolutePath
            type.equals("home", ignoreCase = true) ->
                File(File(root, "Documents"), rel).absolutePath
            else -> File("/storage/$type", rel).absolutePath
        }
    }.getOrNull()
}

@Composable
private fun GitAutoSyncRoot(
    hasAllFilesAccess: Boolean,
    onRequestAllFilesAccess: () -> Unit,
    onRequestBatteryOptimizationExemption: () -> Unit,
    onPickFolder: ((String) -> Unit) -> Unit
) {
    val dashboard by BridgeController.dashboard.collectAsStateWithLifecycle()
    val logs by BridgeController.logs.collectAsStateWithLifecycle()
    val credentials by BridgeController.credentials.collectAsStateWithLifecycle()

    var selectedTab by remember { mutableIntStateOf(0) }
    val snackbarHostState = remember { SnackbarHostState() }
    val scope = rememberCoroutineScope()

    val showMessage: (String) -> Unit = { msg ->
        scope.launch { snackbarHostState.showSnackbar(msg) }
    }

    Scaffold(
        snackbarHost = { SnackbarHost(snackbarHostState) },
        bottomBar = {
            NavigationBar {
                NavigationBarItem(
                    selected = selectedTab == 0,
                    onClick = { selectedTab = 0 },
                    icon = { Icon(Icons.Filled.Folder, contentDescription = null) },
                    label = { Text(stringResource(R.string.nav_repos)) }
                )
                NavigationBarItem(
                    selected = selectedTab == 1,
                    onClick = { selectedTab = 1 },
                    icon = { Icon(Icons.Filled.Key, contentDescription = null) },
                    label = { Text(stringResource(R.string.nav_credentials)) }
                )
                NavigationBarItem(
                    selected = selectedTab == 2,
                    onClick = { selectedTab = 2 },
                    icon = { Icon(Icons.Filled.Settings, contentDescription = null) },
                    label = { Text(stringResource(R.string.nav_settings)) }
                )
                NavigationBarItem(
                    selected = selectedTab == 3,
                    onClick = {
                        selectedTab = 3
                        scope.launch { BridgeController.refreshLogs() }
                    },
                    icon = { Icon(Icons.Filled.Description, contentDescription = null) },
                    label = { Text(stringResource(R.string.nav_logs)) }
                )
            }
        }
    ) { innerPadding ->
        when (selectedTab) {
            0 -> ReposScreen(
                modifier = Modifier.padding(innerPadding),
                dashboard = dashboard,
                hasAllFilesAccess = hasAllFilesAccess,
                onRequestAllFilesAccess = onRequestAllFilesAccess,
                onPickFolder = onPickFolder,
                onMessage = showMessage
            )

            1 -> CredentialsScreen(
                modifier = Modifier.padding(innerPadding),
                dashboard = dashboard,
                credentials = credentials,
                onMessage = showMessage
            )

            2 -> SettingsScreen(
                modifier = Modifier.padding(innerPadding),
                dashboard = dashboard,
                onRequestBatteryOptimizationExemption = onRequestBatteryOptimizationExemption,
                onMessage = showMessage
            )

            else -> LogsScreen(
                modifier = Modifier.padding(innerPadding),
                logs = logs,
                onRefresh = { scope.launch { BridgeController.refreshLogs() } },
                onMessage = showMessage
            )
        }
    }
}
