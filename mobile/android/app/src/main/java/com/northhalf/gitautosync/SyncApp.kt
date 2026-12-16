package com.northhalf.gitautosync

import android.app.Application

class SyncApp : Application() {
    override fun onCreate() {
        super.onCreate()
        NotificationHelper.ensureChannels(this)
        BridgeController.init(this)
        if (AppPreferences.isWorkManagerEnabled(this) && !AppPreferences.isAutoStartEnabled(this)) {
            PeriodicSyncWorker.schedule(this)
        }
    }
}
