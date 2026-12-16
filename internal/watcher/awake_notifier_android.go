//go:build android

package watcher

import (
	"context"
	"log/slog"
)

// AwakeNotifierAndroid delivers manual wake and network-recovery events triggered via NotifyWake
// to active repository watchers on Android.
type AwakeNotifierAndroid struct{}

// @description    Creates the Android awake notifier.
//
// @param           logger  "unused repository logger retained for platform signature parity"
//
// @return          *AwakeNotifierAndroid  "Android notifier backed by manualWakeHub"
//
// @return          error                  "always nil"
func NewAwakeNotifier(logger *slog.Logger) (*AwakeNotifierAndroid, error) {
	return &AwakeNotifierAndroid{}, nil
}

// @description    Subscribes the watcher channel to manual Android wake events.
//
// @param           ctx    "context whose cancellation unsubscribes out"
//
// @param           out    "buffered channel receiving wake events"
//
// @return          error  "nil on success, or an error subscribing to the wake hub"
func (a *AwakeNotifierAndroid) Start(ctx context.Context, out chan<- bool) error {
	return manualWakeHub.subscribe(ctx, out)
}
