package com.northhalf.gitautosync

import android.content.Context

object AppPreferences {
    private const val PREFS_NAME = "git_auto_sync_prefs"
    private const val KEY_AUTO_START_BOOT = "auto_start_boot"
    private const val KEY_WORKMANAGER_SYNC = "workmanager_sync"

    private fun prefs(context: Context) =
        context.applicationContext.getSharedPreferences(PREFS_NAME, Context.MODE_PRIVATE)

    fun isAutoStartEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_AUTO_START_BOOT, false)

    fun setAutoStartEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_AUTO_START_BOOT, enabled).apply()
    }

    fun isWorkManagerEnabled(context: Context): Boolean =
        prefs(context).getBoolean(KEY_WORKMANAGER_SYNC, false)

    fun setWorkManagerEnabled(context: Context, enabled: Boolean) {
        prefs(context).edit().putBoolean(KEY_WORKMANAGER_SYNC, enabled).apply()
    }
}
