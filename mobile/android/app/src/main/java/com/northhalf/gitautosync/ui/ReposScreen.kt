package com.northhalf.gitautosync.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.CloudDownload
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material.icons.filled.FolderOpen
import androidx.compose.material.icons.filled.PlayArrow
import androidx.compose.material.icons.filled.Refresh
import androidx.compose.material.icons.filled.Stop
import androidx.compose.material.icons.filled.Sync
import androidx.compose.material.icons.filled.Tune
import androidx.compose.material.icons.filled.Warning
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.AssistChip
import androidx.compose.material3.Button
import androidx.compose.material3.ButtonDefaults
import androidx.compose.material3.Card
import androidx.compose.material3.CardDefaults
import androidx.compose.material3.CircularProgressIndicator
import androidx.compose.material3.FilledTonalButton
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Scaffold
import androidx.compose.material3.SmallFloatingActionButton
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
import androidx.compose.runtime.LaunchedEffect
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.rememberCoroutineScope
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.platform.LocalContext
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.text.style.TextOverflow
import androidx.compose.ui.unit.dp
import androidx.compose.foundation.layout.size
import java.io.File
import com.northhalf.gitautosync.BridgeController
import com.northhalf.gitautosync.DashboardRepo
import com.northhalf.gitautosync.DashboardState
import com.northhalf.gitautosync.R
import com.northhalf.gitautosync.SyncForegroundService
import kotlinx.coroutines.launch

@OptIn(ExperimentalLayoutApi::class)
@Composable
fun ReposScreen(
    modifier: Modifier = Modifier,
    dashboard: DashboardState,
    hasAllFilesAccess: Boolean,
    onRequestAllFilesAccess: () -> Unit,
    onPickFolder: ((String) -> Unit) -> Unit,
    onMessage: (String) -> Unit
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var showAddDialog by remember { mutableStateOf(false) }
    var showCloneDialog by remember { mutableStateOf(false) }
    var isCloning by remember { mutableStateOf(false) }
    var isSyncingAll by remember { mutableStateOf(false) }
    var localConfigRepo by remember { mutableStateOf<DashboardRepo?>(null) }
    var busyRepo by remember { mutableStateOf<String?>(null) }

    Scaffold(
        modifier = modifier,
        floatingActionButton = {
            Column(
                horizontalAlignment = Alignment.End,
                verticalArrangement = Arrangement.spacedBy(10.dp)
            ) {
                SmallFloatingActionButton(
                    onClick = { showCloneDialog = true }
                ) {
                    Icon(Icons.Filled.CloudDownload, contentDescription = stringResource(R.string.action_clone_remote))
                }
                FloatingActionButton(
                    onClick = { showAddDialog = true }
                ) {
                    Icon(Icons.Filled.Add, contentDescription = stringResource(R.string.action_add_existing))
                }
            }
        }
    ) { innerPadding ->
        LazyColumn(
            modifier = Modifier
                .fillMaxSize()
                .padding(innerPadding)
                .padding(horizontal = 16.dp, vertical = 12.dp),
            verticalArrangement = Arrangement.spacedBy(12.dp)
        ) {
            item {
                ServiceStatusCard(
                    running = dashboard.engineRunning,
                    syncingAll = isSyncingAll,
                    onStart = { SyncForegroundService.start(context) },
                    onStop = { SyncForegroundService.stop(context) },
                    onSyncAll = {
                        if (dashboard.repos.isEmpty()) {
                            onMessage("No repositories configured")
                        } else if (!isSyncingAll) {
                            scope.launch {
                                isSyncingAll = true
                                try {
                                    BridgeController.syncAllSafe()
                                        .onSuccess {
                                            val runningNow = BridgeController.dashboard.value.engineRunning
                                            onMessage(
                                                if (runningNow) {
                                                    "Sync requested for all repositories"
                                                } else {
                                                    "Synced all repositories"
                                                }
                                            )
                                        }
                                        .onFailure { onMessage(it.message ?: "Sync failed") }
                                } finally {
                                    isSyncingAll = false
                                }
                            }
                        }
                    }
                )
            }

            if (!hasAllFilesAccess) {
                item {
                    Card(
                        colors = CardDefaults.cardColors(
                            containerColor = MaterialTheme.colorScheme.errorContainer
                        )
                    ) {
                        Column(modifier = Modifier.padding(16.dp)) {
                            Row(verticalAlignment = Alignment.CenterVertically) {
                                Icon(
                                    Icons.Filled.Warning,
                                    contentDescription = null,
                                    tint = MaterialTheme.colorScheme.onErrorContainer
                                )
                                Spacer(Modifier.width(8.dp))
                                Text(
                                    text = stringResource(R.string.storage_perm_title),
                                    style = MaterialTheme.typography.titleSmall,
                                    color = MaterialTheme.colorScheme.onErrorContainer
                                )
                            }
                            Spacer(Modifier.height(6.dp))
                            Text(
                                text = stringResource(R.string.storage_perm_desc),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onErrorContainer
                            )
                            Spacer(Modifier.height(10.dp))
                            Button(onClick = onRequestAllFilesAccess) {
                                Text(stringResource(R.string.btn_grant_permission))
                            }
                        }
                    }
                }
            }

            if (dashboard.repos.isEmpty()) {
                item {
                    Card(modifier = Modifier.fillMaxWidth()) {
                        Column(modifier = Modifier.padding(20.dp)) {
                            Text(
                                text = stringResource(R.string.no_repos_title),
                                style = MaterialTheme.typography.titleMedium
                            )
                            Spacer(Modifier.height(6.dp))
                            Text(
                                text = stringResource(R.string.no_repos_desc),
                                style = MaterialTheme.typography.bodyMedium,
                                color = MaterialTheme.colorScheme.onSurfaceVariant
                            )
                        }
                    }
                }
            } else {
                items(dashboard.repos, key = { it.path }) { repo ->
                    RepoCard(
                        repo = repo,
                        isBusy = busyRepo == repo.path,
                        onSync = {
                            scope.launch {
                                busyRepo = repo.path
                                val res = BridgeController.triggerSync(repo.path)
                                busyRepo = null
                                res.onFailure { onMessage(it.message ?: "Sync failed") }
                            }
                        },
                        onResume = {
                            scope.launch {
                                busyRepo = repo.path
                                val res = BridgeController.resumeRepo(repo.path)
                                busyRepo = null
                                res.onFailure { onMessage(it.message ?: "Resume failed") }
                            }
                        },
                        onConfig = { localConfigRepo = repo },
                        onRemove = {
                            scope.launch {
                                BridgeController.removeRepo(repo.path)
                                    .onFailure { onMessage(it.message ?: "Remove failed") }
                            }
                        }
                    )
                }
            }

            item { Spacer(Modifier.height(84.dp)) }
        }
    }

    if (showAddDialog) {
        AddExistingRepoDialog(
            onPickFolder = onPickFolder,
            onDismiss = { showAddDialog = false },
            onConfirm = { path ->
                scope.launch {
                    BridgeController.addRepo(path)
                        .onSuccess { showAddDialog = false }
                        .onFailure { onMessage(it.message ?: "Invalid repository path") }
                }
            }
        )
    }

    if (showCloneDialog) {
        CloneRepoDialog(
            cloning = isCloning,
            onPickFolder = onPickFolder,
            onDismiss = { if (!isCloning) showCloneDialog = false },
            onClone = { url, target, branch ->
                scope.launch {
                    isCloning = true
                    try {
                        val res = BridgeController.cloneRepo(url, target, branch)
                        res.onSuccess {
                            showCloneDialog = false
                            onMessage("Repository cloned and tracked")
                        }.onFailure {
                            onMessage(it.message ?: "Clone failed")
                        }
                    } finally {
                        isCloning = false
                    }
                }
            }
        )
    }

    localConfigRepo?.let { repo ->
        LocalRepoConfigDialog(
            repo = repo,
            onDismiss = { localConfigRepo = null },
            onSaved = { msg ->
                localConfigRepo = null
                onMessage(msg)
            }
        )
    }
}

@Composable
private fun ServiceStatusCard(
    running: Boolean,
    syncingAll: Boolean,
    onStart: () -> Unit,
    onStop: () -> Unit,
    onSyncAll: () -> Unit
) {
    Card(
        modifier = Modifier.fillMaxWidth(),
        colors = CardDefaults.cardColors(
            containerColor = if (running) {
                MaterialTheme.colorScheme.primaryContainer
            } else {
                MaterialTheme.colorScheme.surfaceVariant
            }
        )
    ) {
        Column(modifier = Modifier.padding(16.dp)) {
            Text(
                text = if (running) {
                    stringResource(R.string.service_running)
                } else {
                    stringResource(R.string.service_stopped)
                },
                style = MaterialTheme.typography.titleMedium,
                fontWeight = FontWeight.SemiBold
            )
            Spacer(Modifier.height(10.dp))
            Row(horizontalArrangement = Arrangement.spacedBy(8.dp)) {
                if (!running) {
                    Button(onClick = onStart) {
                        Icon(Icons.Filled.PlayArrow, contentDescription = null)
                        Spacer(Modifier.width(4.dp))
                        Text(stringResource(R.string.btn_start))
                    }
                } else {
                    FilledTonalButton(onClick = onStop) {
                        Icon(Icons.Filled.Stop, contentDescription = null)
                        Spacer(Modifier.width(4.dp))
                        Text(stringResource(R.string.btn_stop))
                    }
                }
                OutlinedButton(onClick = onSyncAll, enabled = !syncingAll) {
                    Icon(Icons.Filled.Sync, contentDescription = null)
                    Spacer(Modifier.width(4.dp))
                    Text(stringResource(R.string.btn_sync_all))
                }
            }
        }
    }
}

@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun RepoCard(
    repo: DashboardRepo,
    isBusy: Boolean,
    onSync: () -> Unit,
    onResume: () -> Unit,
    onConfig: () -> Unit,
    onRemove: () -> Unit
) {
    Card(modifier = Modifier.fillMaxWidth()) {
        Column(modifier = Modifier.padding(16.dp)) {
            Row(
                modifier = Modifier.fillMaxWidth(),
                horizontalArrangement = Arrangement.SpaceBetween,
                verticalAlignment = Alignment.CenterVertically
            ) {
                Text(
                    text = repo.name.ifBlank { repo.path },
                    style = MaterialTheme.typography.titleMedium,
                    fontWeight = FontWeight.SemiBold,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                    modifier = Modifier.weight(1f)
                )
                Spacer(Modifier.width(8.dp))
                val statusLabel = when (repo.status) {
                    "running" -> stringResource(R.string.status_running)
                    "paused" -> {
                        val base = stringResource(R.string.status_paused)
                        if (repo.stage.isNotBlank()) "$base (${repo.stage})" else base
                    }
                    else -> stringResource(R.string.status_stopped)
                }
                AssistChip(onClick = {}, label = { Text(statusLabel) })
            }

            Text(
                text = repo.path,
                style = MaterialTheme.typography.bodySmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant,
                maxLines = 2,
                overflow = TextOverflow.Ellipsis
            )

            val metaParts = buildList {
                if (repo.branch.isNotBlank()) add("Branch: ${repo.branch}")
                if (repo.remote.isNotBlank()) add("Remote: ${repo.remote}")
                add(
                    if (repo.lastSyncedAt.isNotBlank()) {
                        "Last: ${repo.lastSyncedAt}"
                    } else {
                        stringResource(R.string.never_synced)
                    }
                )
            }
            Spacer(Modifier.height(4.dp))
            Text(
                text = metaParts.joinToString(" • "),
                style = MaterialTheme.typography.labelSmall,
                color = MaterialTheme.colorScheme.onSurfaceVariant
            )

            Spacer(Modifier.height(10.dp))
            FlowRow(
                horizontalArrangement = Arrangement.spacedBy(8.dp),
                verticalArrangement = Arrangement.spacedBy(6.dp)
            ) {
                if (isBusy) {
                    CircularProgressIndicator(modifier = Modifier.padding(4.dp))
                } else {
                    if (repo.status == "paused") {
                        Button(onClick = onResume) {
                            Icon(Icons.Filled.Refresh, contentDescription = null)
                            Spacer(Modifier.width(4.dp))
                            Text(stringResource(R.string.btn_resume))
                        }
                    } else {
                        FilledTonalButton(onClick = onSync) {
                            Icon(Icons.Filled.Sync, contentDescription = null)
                            Spacer(Modifier.width(4.dp))
                            Text(stringResource(R.string.btn_sync_now))
                        }
                    }
                    OutlinedButton(onClick = onConfig) {
                        Icon(Icons.Filled.Tune, contentDescription = null)
                        Spacer(Modifier.width(4.dp))
                        Text(stringResource(R.string.btn_config))
                    }
                    OutlinedButton(
                        onClick = onRemove,
                        colors = ButtonDefaults.outlinedButtonColors(
                            contentColor = MaterialTheme.colorScheme.error
                        )
                    ) {
                        Icon(Icons.Filled.Delete, contentDescription = null)
                        Spacer(Modifier.width(4.dp))
                        Text(stringResource(R.string.btn_remove))
                    }
                }
            }
        }
    }
}

@Composable
private fun AddExistingRepoDialog(
    onPickFolder: ((String) -> Unit) -> Unit,
    onDismiss: () -> Unit,
    onConfirm: (String) -> Unit
) {
    var path by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.dialog_add_repo_title)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(
                    value = path,
                    onValueChange = { path = it },
                    label = { Text(stringResource(R.string.label_repo_path)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedButton(
                    onClick = { onPickFolder { picked -> path = picked } },
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Icon(Icons.Filled.FolderOpen, contentDescription = null)
                    Spacer(Modifier.width(6.dp))
                    Text(stringResource(R.string.btn_browse))
                }
            }
        },
        confirmButton = {
            Button(
                onClick = { onConfirm(path) },
                enabled = path.isNotBlank()
            ) {
                Text(stringResource(R.string.btn_add))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.btn_cancel))
            }
        }
    )
}

@Composable
private fun CloneRepoDialog(
    cloning: Boolean,
    onPickFolder: ((String) -> Unit) -> Unit,
    onDismiss: () -> Unit,
    onClone: (String, String, String) -> Unit
) {
    var remoteURL by remember { mutableStateOf("") }
    var targetDir by remember { mutableStateOf("") }
    var branch by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = { if (!cloning) onDismiss() },
        title = { Text(stringResource(R.string.dialog_clone_title)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(
                    value = remoteURL,
                    onValueChange = { remoteURL = it },
                    enabled = !cloning,
                    label = { Text(stringResource(R.string.label_remote_url)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = branch,
                    onValueChange = { branch = it },
                    enabled = !cloning,
                    label = { Text(stringResource(R.string.label_branch_optional)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = targetDir,
                    onValueChange = { targetDir = it },
                    enabled = !cloning,
                    label = { Text(stringResource(R.string.label_target_dir)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedButton(
                    enabled = !cloning,
                    onClick = {
                        onPickFolder { picked ->
                            targetDir = resolveCloneTargetDir(picked, remoteURL)
                        }
                    },
                    modifier = Modifier.fillMaxWidth()
                ) {
                    Icon(Icons.Filled.FolderOpen, contentDescription = null)
                    Spacer(Modifier.width(6.dp))
                    Text(stringResource(R.string.btn_browse))
                }
                if (cloning) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        CircularProgressIndicator(modifier = Modifier.size(18.dp), strokeWidth = 2.dp)
                        Text(
                            text = stringResource(R.string.btn_clone) + "...",
                            style = MaterialTheme.typography.bodySmall
                        )
                    }
                }
            }
        },
        confirmButton = {
            Button(
                onClick = { onClone(remoteURL, targetDir, branch) },
                enabled = !cloning && remoteURL.isNotBlank() && targetDir.isNotBlank()
            ) {
                Text(stringResource(R.string.btn_clone))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss, enabled = !cloning) {
                Text(stringResource(R.string.btn_cancel))
            }
        }
    )
}

private fun resolveCloneTargetDir(pickedPath: String, remoteURL: String): String {
    val picked = File(pickedPath)
    val children = picked.listFiles()
    if (!picked.exists() || !picked.isDirectory || children.isNullOrEmpty()) {
        return pickedPath
    }
    val derived = deriveRepoDirName(remoteURL)
    if (derived.isBlank() || picked.name.equals(derived, ignoreCase = true)) {
        return pickedPath
    }
    return File(picked, derived).absolutePath
}

private fun deriveRepoDirName(remoteURL: String): String {
    val cleaned = remoteURL.trim().trimEnd('/')
    if (cleaned.isEmpty()) return ""
    val lastPart = cleaned.substringAfterLast('/').substringAfterLast(':')
    return lastPart.removeSuffix(".git").trim()
}

@Composable
private fun LocalRepoConfigDialog(
    repo: DashboardRepo,
    onDismiss: () -> Unit,
    onSaved: (String) -> Unit
) {
    val scope = rememberCoroutineScope()
    var syncInt by remember(repo.path) { mutableStateOf("0") }
    var debounce by remember(repo.path) { mutableStateOf("0") }

    LaunchedEffect(repo.path) {
        BridgeController.getRepoLocalConfig(repo.path).onSuccess { cfg ->
            syncInt = cfg.syncInterval.toString()
            debounce = cfg.debounce.toString()
        }
    }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text("${stringResource(R.string.dialog_local_config_title)}: ${repo.name}") },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(
                    value = syncInt,
                    onValueChange = { syncInt = it.filter { ch -> ch.isDigit() } },
                    label = { Text(stringResource(R.string.label_sync_interval_min)) },
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                OutlinedTextField(
                    value = debounce,
                    onValueChange = { debounce = it.filter { ch -> ch.isDigit() } },
                    label = { Text(stringResource(R.string.label_debounce_min)) },
                    keyboardOptions = KeyboardOptions(keyboardType = KeyboardType.Number),
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
            }
        },
        confirmButton = {
            Button(onClick = {
                scope.launch {
                    val s = syncInt.toIntOrNull() ?: 0
                    val d = debounce.toIntOrNull() ?: 0
                    BridgeController.saveRepoLocalConfig(repo.path, s, d)
                        .onSuccess { onSaved("Saved local repository configuration") }
                        .onFailure { onSaved(it.message ?: "Save failed") }
                }
            }) {
                Text(stringResource(R.string.btn_save))
            }
        },
        dismissButton = {
            TextButton(onClick = onDismiss) {
                Text(stringResource(R.string.btn_cancel))
            }
        }
    )
}
