package watcher

import (
	"context"
	"log/slog"

	"github.com/prashantgupta24/mac-sleep-notifier/notifier"
)

var darwinAwakeHub = newAwakeHub(startDarwinAwakeSource)

// @description    Starts the process-wide Darwin sleep/wake listener.
//
// startDarwinAwakeSource initializes mac-sleep-notifier once and broadcasts every Awake activity to
// all active repository watchers so multiple repositories wake reliably.
//
// @param           broadcast  "callback invoked on each Darwin awake event"
//
// @return          error      "always nil"
func startDarwinAwakeSource(broadcast func()) error {
	suspendResumeNotifier := notifier.GetInstance().Start()
	slog.Info("awake notifier started")

	go func() {
		for activity := range suspendResumeNotifier {
			if activity.Type != notifier.Awake {
				continue
			}
			broadcast()
		}
	}()

	return nil
}

// AwakeNotifierDarwin forwards Darwin suspend-and-resume wake events from the shared system IOKit
// notification hub.
type AwakeNotifierDarwin struct {
	logger *slog.Logger
}

// @description    Creates the Darwin wake notifier.
//
// NewAwakeNotifier creates a Darwin notifier backed by the shared process-wide suspend-and-resume
// notification hub.
//
// @param           logger  "repository-scoped logger retained for diagnostics"
//
// @return          *AwakeNotifierDarwin  "notifier that subscribes to shared system wake events"
//
// @return          error                "always nil"
func NewAwakeNotifier(logger *slog.Logger) (*AwakeNotifierDarwin, error) {
	return &AwakeNotifierDarwin{logger: logger}, nil
}

// @description    Subscribes to Darwin wake events until cancellation.
//
// Start registers out with the shared Darwin wake hub so every monitored repository receives awake
// events until ctx is canceled.
//
// @param           ctx    "context whose cancellation stops forwarding to out"
//
// @param           out    "channel that receives wake notifications"
//
// @return          error  "always nil"
func (a *AwakeNotifierDarwin) Start(ctx context.Context, out chan<- bool) error {
	return darwinAwakeHub.subscribe(ctx, out)
}
