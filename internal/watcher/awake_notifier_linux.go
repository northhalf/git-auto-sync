//go:build linux && !android

package watcher

import (
	"context"
	"log/slog"

	"github.com/godbus/dbus/v5"
)

// logindBusName is the D-Bus service name of systemd-logind, the system daemon that broadcasts
// suspend and resume activity.
const logindBusName = "org.freedesktop.login1"

// logindManagerInterface is the D-Bus interface that carries the PrepareForSleep signal.
const logindManagerInterface = "org.freedesktop.login1.Manager"

// logindPrepareForSleep is the signal member systemd-logind emits before the system suspends
// (with a true argument) and after it resumes (with a false argument).
const logindPrepareForSleep = "PrepareForSleep"

var linuxAwakeHub = newAwakeHub(startLinuxAwakeSource)

// @description    Starts the process-wide Linux systemd-logind resume listener.
//
// startLinuxAwakeSource opens a dedicated private connection to the system D-Bus, authenticates,
// subscribes to logind's PrepareForSleep signal, and invokes broadcast whenever the system resumes
// (argument false). When D-Bus or logind is unavailable, it degrades to a no-op and returns nil.
//
// @param           broadcast  "callback invoked on each system resume event"
//
// @return          error      "always nil; connection or subscription failures degrade to a no-op"
func startLinuxAwakeSource(broadcast func()) error {
	conn, err := dbus.SystemBusPrivate()
	if err != nil {
		slog.Info("awake notifier disabled", "reason", "system dbus unavailable", "error", err)
		return nil
	}
	if err := conn.Auth(nil); err != nil {
		slog.Info("awake notifier disabled", "reason", "system dbus auth failed", "error", err)
		_ = conn.Close()
		return nil
	}
	if err := conn.Hello(); err != nil {
		slog.Info("awake notifier disabled", "reason", "system dbus hello failed", "error", err)
		_ = conn.Close()
		return nil
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchSender(logindBusName),
		dbus.WithMatchInterface(logindManagerInterface),
		dbus.WithMatchMember(logindPrepareForSleep),
	); err != nil {
		slog.Info("awake notifier disabled", "reason", "subscribe prepare-for-sleep failed", "error", err)
		_ = conn.Close()
		return nil
	}
	slog.Info("awake notifier started")

	signals := make(chan *dbus.Signal, 16)
	conn.Signal(signals)

	go func() {
		defer func() { _ = conn.Close() }()
		for sig := range signals {
			if len(sig.Body) == 0 {
				continue
			}
			resumed, ok := sig.Body[0].(bool)
			if !ok || resumed {
				// PrepareForSleep(true) is the pre-suspend signal; only forward the resume (false).
				continue
			}
			broadcast()
		}
	}()

	return nil
}

// AwakeNotifierLinux forwards systemd-logind resume events received over the shared system D-Bus
// hub. When D-Bus or logind is unavailable (headless servers, containers, WSL), the hub degrades
// to a no-op that never forwards events, so the watcher keeps running on its periodic and
// filesystem triggers.
type AwakeNotifierLinux struct {
	logger *slog.Logger
}

// @description    Creates the Linux wake notifier.
//
// NewAwakeNotifier returns a notifier backed by the shared process-wide systemd-logind hub.
//
// @param           logger  "repository-scoped logger retained for diagnostics"
//
// @return          *AwakeNotifierLinux  "notifier backed by the shared D-Bus wake hub"
//
// @return          error                "always nil"
func NewAwakeNotifier(logger *slog.Logger) (*AwakeNotifierLinux, error) {
	return &AwakeNotifierLinux{logger: logger}, nil
}

// @description    Subscribes to Linux resume events until cancellation.
//
// Start registers out with the shared Linux wake hub so it receives resume events until ctx is
// canceled, without closing the underlying D-Bus connection for other active watchers.
//
// @param           ctx    "context whose cancellation unsubscribes out"
//
// @param           out    "channel that receives wake notifications"
//
// @return          error  "always nil; subscription failures degrade to a no-op instead of an error"
func (a *AwakeNotifierLinux) Start(ctx context.Context, out chan<- bool) error {
	return linuxAwakeHub.subscribe(ctx, out)
}
