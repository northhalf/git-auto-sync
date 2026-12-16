package com.northhalf.gitautosync.ui

import android.content.ClipData
import android.content.ClipboardManager
import android.content.Context
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.width
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.lazy.items
import androidx.compose.material.icons.Icons
import androidx.compose.material.icons.filled.Add
import androidx.compose.material.icons.filled.ContentCopy
import androidx.compose.material.icons.filled.Delete
import androidx.compose.material3.AlertDialog
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.FloatingActionButton
import androidx.compose.material3.Icon
import androidx.compose.material3.IconButton
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.RadioButton
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.material3.TextButton
import androidx.compose.runtime.Composable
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
import androidx.compose.ui.text.input.PasswordVisualTransformation
import androidx.compose.ui.unit.dp
import com.northhalf.gitautosync.BridgeController
import com.northhalf.gitautosync.DashboardState
import com.northhalf.gitautosync.R
import com.northhalf.gitautosync.StoredCredential
import kotlinx.coroutines.launch

@Composable
fun CredentialsScreen(
    modifier: Modifier = Modifier,
    dashboard: DashboardState,
    credentials: List<StoredCredential>,
    onMessage: (String) -> Unit
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var authorName by remember(dashboard.authorName) { mutableStateOf(dashboard.authorName) }
    var authorEmail by remember(dashboard.authorEmail) { mutableStateOf(dashboard.authorEmail) }
    var showAddCredDialog by remember { mutableStateOf(false) }

    Scaffold(
        modifier = modifier,
        floatingActionButton = {
            FloatingActionButton(onClick = { showAddCredDialog = true }) {
                Icon(Icons.Filled.Add, contentDescription = stringResource(R.string.dialog_add_cred_title))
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
                Card(modifier = Modifier.fillMaxWidth()) {
                    Column(
                        modifier = Modifier.padding(16.dp),
                        verticalArrangement = Arrangement.spacedBy(8.dp)
                    ) {
                        Text(
                            text = stringResource(R.string.section_git_author),
                            style = MaterialTheme.typography.titleMedium,
                            fontWeight = FontWeight.SemiBold
                        )
                        OutlinedTextField(
                            value = authorName,
                            onValueChange = { authorName = it },
                            label = { Text(stringResource(R.string.label_author_name)) },
                            singleLine = true,
                            modifier = Modifier.fillMaxWidth()
                        )
                        OutlinedTextField(
                            value = authorEmail,
                            onValueChange = { authorEmail = it },
                            label = { Text(stringResource(R.string.label_author_email)) },
                            singleLine = true,
                            modifier = Modifier.fillMaxWidth()
                        )
                        Button(onClick = {
                            scope.launch {
                                BridgeController.saveGitAuthor(authorName, authorEmail)
                                    .onSuccess { onMessage("Saved Git author identity") }
                                    .onFailure { onMessage(it.message ?: "Save failed") }
                            }
                        }) {
                            Text(stringResource(R.string.btn_save))
                        }
                    }
                }
            }

            item {
                Text(
                    text = stringResource(R.string.section_credentials),
                    style = MaterialTheme.typography.titleMedium,
                    fontWeight = FontWeight.SemiBold
                )
            }

            if (credentials.isEmpty()) {
                item {
                    Card(modifier = Modifier.fillMaxWidth()) {
                        Text(
                            text = stringResource(R.string.no_credentials),
                            modifier = Modifier.padding(16.dp),
                            color = MaterialTheme.colorScheme.onSurfaceVariant
                        )
                    }
                }
            } else {
                items(credentials, key = { it.id }) { cred ->
                    Card(modifier = Modifier.fillMaxWidth()) {
                        Column(modifier = Modifier.padding(16.dp)) {
                            Row(
                                modifier = Modifier.fillMaxWidth(),
                                horizontalArrangement = Arrangement.SpaceBetween,
                                verticalAlignment = Alignment.CenterVertically
                            ) {
                                Column(modifier = Modifier.weight(1f)) {
                                    Text(
                                        text = cred.hostPattern,
                                        style = MaterialTheme.typography.titleSmall,
                                        fontWeight = FontWeight.SemiBold
                                    )
                                    Text(
                                        text = if (cred.type == "ssh") {
                                            "SSH Private Key"
                                        } else {
                                            "HTTPS (${cred.username.ifBlank { "token" }})"
                                        },
                                        style = MaterialTheme.typography.bodySmall,
                                        color = MaterialTheme.colorScheme.onSurfaceVariant
                                    )
                                }
                                if (cred.publicKey.isNotBlank()) {
                                    IconButton(onClick = {
                                        copyToClipboard(context, "SSH Public Key", cred.publicKey)
                                        onMessage("Copied SSH public key")
                                    }) {
                                        Icon(Icons.Filled.ContentCopy, contentDescription = stringResource(R.string.btn_copy))
                                    }
                                }
                                IconButton(onClick = { BridgeController.deleteCredential(cred.id) }) {
                                    Icon(
                                        Icons.Filled.Delete,
                                        contentDescription = stringResource(R.string.btn_delete),
                                        tint = MaterialTheme.colorScheme.error
                                    )
                                }
                            }
                        }
                    }
                }
            }

            item { Spacer(Modifier.height(80.dp)) }
        }
    }

    if (showAddCredDialog) {
        AddCredentialDialog(
            onDismiss = { showAddCredDialog = false },
            onSave = { cred ->
                BridgeController.saveCredential(cred)
                showAddCredDialog = false
                onMessage("Credential saved in Android Keystore")
            },
            onMessage = onMessage
        )
    }
}

@Composable
private fun AddCredentialDialog(
    onDismiss: () -> Unit,
    onSave: (StoredCredential) -> Unit,
    onMessage: (String) -> Unit
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var hostPattern by remember { mutableStateOf("github.com") }
    var type by remember { mutableStateOf("https") }
    var username by remember { mutableStateOf("git") }
    var password by remember { mutableStateOf("") }
    var privateKeyPEM by remember { mutableStateOf("") }
    var passphrase by remember { mutableStateOf("") }
    var publicKey by remember { mutableStateOf("") }

    AlertDialog(
        onDismissRequest = onDismiss,
        title = { Text(stringResource(R.string.dialog_add_cred_title)) },
        text = {
            Column(verticalArrangement = Arrangement.spacedBy(8.dp)) {
                OutlinedTextField(
                    value = hostPattern,
                    onValueChange = { hostPattern = it },
                    label = { Text(stringResource(R.string.label_host_pattern)) },
                    singleLine = true,
                    modifier = Modifier.fillMaxWidth()
                )
                Row(verticalAlignment = Alignment.CenterVertically) {
                    RadioButton(selected = type == "https", onClick = { type = "https" })
                    Text(stringResource(R.string.type_https))
                    Spacer(Modifier.width(8.dp))
                    RadioButton(selected = type == "ssh", onClick = { type = "ssh" })
                    Text(stringResource(R.string.type_ssh))
                }

                if (type == "https") {
                    OutlinedTextField(
                        value = username,
                        onValueChange = { username = it },
                        label = { Text(stringResource(R.string.label_username)) },
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                    OutlinedTextField(
                        value = password,
                        onValueChange = { password = it },
                        label = { Text(stringResource(R.string.label_token_password)) },
                        visualTransformation = PasswordVisualTransformation(),
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                } else {
                    OutlinedButton(
                        onClick = {
                            scope.launch {
                                BridgeController.generateSSHKeyPair("git-auto-sync-android")
                                    .onSuccess { res ->
                                        privateKeyPEM = res.privateKeyPEM
                                        publicKey = res.publicKey
                                        copyToClipboard(context, "SSH Public Key", res.publicKey)
                                        onMessage("Generated Ed25519 key & copied public key")
                                    }
                                    .onFailure { onMessage(it.message ?: "Key generation failed") }
                            }
                        },
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Text(stringResource(R.string.btn_generate_ssh))
                    }
                    OutlinedTextField(
                        value = privateKeyPEM,
                        onValueChange = { privateKeyPEM = it },
                        label = { Text(stringResource(R.string.label_private_key_pem)) },
                        maxLines = 4,
                        modifier = Modifier.fillMaxWidth()
                    )
                    OutlinedTextField(
                        value = passphrase,
                        onValueChange = { passphrase = it },
                        label = { Text(stringResource(R.string.label_passphrase)) },
                        visualTransformation = PasswordVisualTransformation(),
                        singleLine = true,
                        modifier = Modifier.fillMaxWidth()
                    )
                    if (publicKey.isNotBlank()) {
                        OutlinedTextField(
                            value = publicKey,
                            onValueChange = {},
                            readOnly = true,
                            label = { Text(stringResource(R.string.label_public_key)) },
                            maxLines = 3,
                            modifier = Modifier.fillMaxWidth()
                        )
                    }
                }
            }
        },
        confirmButton = {
            Button(
                onClick = {
                    val item = if (type == "ssh") {
                        StoredCredential(
                            hostPattern = hostPattern.trim(),
                            type = "ssh",
                            username = "",
                            password = "",
                            privateKeyPEM = privateKeyPEM,
                            passphrase = passphrase,
                            publicKey = publicKey
                        )
                    } else {
                        StoredCredential(
                            hostPattern = hostPattern.trim(),
                            type = "https",
                            username = username.trim(),
                            password = password,
                            privateKeyPEM = "",
                            passphrase = "",
                            publicKey = ""
                        )
                    }
                    onSave(item)
                },
                enabled = hostPattern.isNotBlank() && (
                    (type == "https" && (username.isNotBlank() || password.isNotBlank())) ||
                        (type == "ssh" && privateKeyPEM.isNotBlank())
                    )
            ) {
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

private fun copyToClipboard(context: Context, label: String, text: String) {
    val cb = context.getSystemService(Context.CLIPBOARD_SERVICE) as ClipboardManager
    cb.setPrimaryClip(ClipData.newPlainText(label, text))
}
