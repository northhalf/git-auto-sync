//go:build !linux || android

package daemonservice

// noopAutostart is the autostart hooks implementation for platforms that do not use systemd user
// services (darwin, windows, and android). All operations are no-ops so Service can hold a non-nil
// hooks value uniformly across platforms.
type noopAutostart struct{}

// @description    Returns the platform's autostart hooks.
//
// On non-Linux platforms the hooks are no-ops because only Linux systemd user services need the
// kardianos WantedBy/linger repair implemented in autostart_linux.go.
//
// @return          autostartHooks  "no-op hooks that never alter the service configuration"
func newAutostartHooks() autostartHooks {
	return noopAutostart{}
}

// @description    Satisfies autostartHooks without altering the service.
//
// @return          error  "always nil"
func (noopAutostart) AfterInstall() error { return nil }

// @description    Satisfies autostartHooks without altering the service.
//
// @return          error  "always nil"
func (noopAutostart) BeforeUninstall() error { return nil }
