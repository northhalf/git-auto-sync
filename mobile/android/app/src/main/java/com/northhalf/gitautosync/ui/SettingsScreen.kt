package com.northhalf.gitautosync.ui

import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.Spacer
import androidx.compose.foundation.layout.fillMaxSize
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.height
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.lazy.LazyColumn
import androidx.compose.foundation.text.KeyboardOptions
import androidx.compose.material3.Button
import androidx.compose.material3.Card
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.OutlinedButton
import androidx.compose.material3.OutlinedTextField
import androidx.compose.material3.Switch
import androidx.compose.material3.Text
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
import androidx.compose.ui.text.input.KeyboardType
import androidx.compose.ui.unit.dp
import com.northhalf.gitautosync.AppPreferences
import com.northhalf.gitautosync.BridgeController
import com.northhalf.gitautosync.DashboardState
import com.northhalf.gitautosync.PeriodicSyncWorker
import com.northhalf.gitautosync.R
import kotlinx.coroutines.launch

@Composable
fun SettingsScreen(
    modifier: Modifier = Modifier,
    dashboard: DashboardState,
    onRequestBatteryOptimizationExemption: () -> Unit,
    onMessage: (String) -> Unit
) {
    val context = LocalContext.current
    val scope = rememberCoroutineScope()

    var syncInterval by remember(dashboard.globalSyncInterval) {
        mutableStateOf(dashboard.globalSyncInterval.toString())
    }
    var debounce by remember(dashboard.globalDebounce) {
        mutableStateOf(dashboard.globalDebounce.toString())
    }
    var autoStartBoot by remember { mutableStateOf(AppPreferences.isAutoStartEnabled(context)) }
    var workManagerEnabled by remember { mutableStateOf(AppPreferences.isWorkManagerEnabled(context)) }

    LazyColumn(
        modifier = modifier
            .fillMaxSize()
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
                        text = stringResource(R.string.section_global_timing),
                        style = MaterialTheme.typography.titleMedium,
                        fontWeight = FontWeight.SemiBold
                    )
                    OutlinedTextField(
                        value = syncInterval,
                        onValueChange = { syncInterval = it.filter { ch -> ch.isDigit() } },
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
                    Button(onClick = {
                        scope.launch {
                            val s = syncInterval.toIntOrNull() ?: 0
                            val d = debounce.toIntOrNull() ?: 0
                            BridgeController.saveGlobalConfig(s, d)
                                .onSuccess { onMessage("Saved global synchronization timing") }
                                .onFailure { onMessage(it.message ?: "Save failed") }
                        }
                    }) {
                        Text(stringResource(R.string.btn_save))
                    }
                }
            }
        }

        item {
            Card(modifier = Modifier.fillMaxWidth()) {
                Column(
                    modifier = Modifier.padding(16.dp),
                    verticalArrangement = Arrangement.spacedBy(12.dp)
                ) {
                    Text(
                        text = stringResource(R.string.section_background_mode),
                        style = MaterialTheme.typography.titleMedium,
                        fontWeight = FontWeight.SemiBold
                    )

                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Text(
                            text = stringResource(R.string.label_auto_start_boot),
                            modifier = Modifier.weight(1f),
                            style = MaterialTheme.typography.bodyMedium
                        )
                        Switch(
                            checked = autoStartBoot,
                            onCheckedChange = { checked ->
                                autoStartBoot = checked
                                AppPreferences.setAutoStartEnabled(context, checked)
                            }
                        )
                    }

                    Row(
                        modifier = Modifier.fillMaxWidth(),
                        horizontalArrangement = Arrangement.SpaceBetween,
                        verticalAlignment = Alignment.CenterVertically
                    ) {
                        Column(modifier = Modifier.weight(1f)) {
                            Text(
                                text = stringResource(R.string.label_workmanager_sync),
                                style = MaterialTheme.typography.bodyMedium
                            )
                            Text(
                                text = stringResource(R.string.desc_workmanager_sync),
                                style = MaterialTheme.typography.bodySmall,
                                color = MaterialTheme.colorScheme.onSurfaceVariant
                            )
                        }
                        Switch(
                            checked = workManagerEnabled,
                            onCheckedChange = { checked ->
                                workManagerEnabled = checked
                                AppPreferences.setWorkManagerEnabled(context, checked)
                                if (checked) {
                                    PeriodicSyncWorker.schedule(context)
                                } else {
                                    PeriodicSyncWorker.cancel(context)
                                }
                            }
                        )
                    }

                    Spacer(Modifier.height(4.dp))
                    OutlinedButton(
                        onClick = onRequestBatteryOptimizationExemption,
                        modifier = Modifier.fillMaxWidth()
                    ) {
                        Text(stringResource(R.string.label_battery_opt))
                    }
                    Text(
                        text = stringResource(R.string.desc_battery_opt),
                        style = MaterialTheme.typography.bodySmall,
                        color = MaterialTheme.colorScheme.onSurfaceVariant
                    )
                }
            }
        }
    }
}
