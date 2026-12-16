package com.northhalf.gitautosync.ui.theme

import android.os.Build
import androidx.compose.foundation.isSystemInDarkTheme
import androidx.compose.material3.MaterialTheme
import androidx.compose.material3.darkColorScheme
import androidx.compose.material3.dynamicDarkColorScheme
import androidx.compose.material3.dynamicLightColorScheme
import androidx.compose.material3.lightColorScheme
import androidx.compose.runtime.Composable
import androidx.compose.ui.graphics.Color
import androidx.compose.ui.platform.LocalContext

private val LightColors = lightColorScheme(
    primary = Color(0xFF1D6FA5),
    onPrimary = Color.White,
    primaryContainer = Color(0xFFD3E7F7),
    onPrimaryContainer = Color(0xFF0A324D),
    secondary = Color(0xFF4F616E),
    background = Color(0xFFF7F9FC),
    surface = Color.White
)

private val DarkColors = darkColorScheme(
    primary = Color(0xFF8CC8F5),
    onPrimary = Color(0xFF063250),
    primaryContainer = Color(0xFF14496D),
    onPrimaryContainer = Color(0xFFD3E7F7),
    secondary = Color(0xFFB7C9D7),
    background = Color(0xFF0F1419),
    surface = Color(0xFF161D24)
)

@Composable
fun GitAutoSyncTheme(
    darkTheme: Boolean = isSystemInDarkTheme(),
    content: @Composable () -> Unit
) {
    val context = LocalContext.current
    val colors = when {
        Build.VERSION.SDK_INT >= Build.VERSION_CODES.S -> {
            if (darkTheme) dynamicDarkColorScheme(context) else dynamicLightColorScheme(context)
        }
        darkTheme -> DarkColors
        else -> LightColors
    }

    MaterialTheme(
        colorScheme = colors,
        content = content
    )
}
