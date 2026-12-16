package notification

import (
	"log/slog"
	"sync"
)

type notifier interface {
	Alert(title, content string) error
	WarnIfUnavailable(logger *slog.Logger)
}

var (
	defaultNotifier = newPlatformNotifier()
	handlerMu       sync.RWMutex
	customHandler   func(title, content string) error
)

// @description    Installs or clears a custom process-wide alert handler.
//
// SetHandler lets embedders (such as the mobile bridge) route pause and conflict alerts to a
// native notification manager. Passing nil restores the platform default notifier.
//
// @param           fn  "custom alert callback, or nil to restore the platform notifier"
func SetHandler(fn func(title, content string) error) {
	handlerMu.Lock()
	customHandler = fn
	handlerMu.Unlock()
}

// @description    Sends a platform-native notification.
//
// @param           title    "notification title"
//
// @param           content  "notification body"
//
// @return          error    "nil on success, or a platform notification error"
func Alert(title, content string) error {
	handlerMu.RLock()
	fn := customHandler
	handlerMu.RUnlock()
	if fn != nil {
		return fn(title, content)
	}
	return defaultNotifier.Alert(title, content)
}

// @description    Warns when an optional platform notification dependency is unavailable.
//
// @param           logger  "logger that receives the non-fatal availability warning"
func WarnIfUnavailable(logger *slog.Logger) {
	defaultNotifier.WarnIfUnavailable(logger)
}
