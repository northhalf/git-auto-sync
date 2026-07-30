//go:build linux && !android

package daemonservice

import (
	"log/slog"
	"os"
	"os/exec"
	"os/user"
	"strings"
)

// systemdMarkerPath is the runtime marker kardianos also checks to decide it is running under
// systemd. The autostart hooks stay inert when it is absent, so SysV/Upstart/OpenRC environments
// (where kardianos rejects user services anyway) are left untouched.
const systemdMarkerPath = "/run/systemd/system"

// userDefaultTarget is the user manager's default boot target. kardianos hard-codes
// WantedBy=multi-user.target, a system-level target the user manager never reaches, so the
// generated user service is re-bound here to actually start with the user session.
const userDefaultTarget = "default.target"

// cmdRunner runs a command and returns its combined output. It is abstracted as a type so tests
// can inject a fake runner instead of shelling out to systemctl and loginctl.
type cmdRunner func(name string, args ...string) ([]byte, error)

// defaultCmdRunner is the production cmdRunner, capturing stdout and stderr together so failed
// systemctl/loginctl invocations surface a useful message in debug logs.
var defaultCmdRunner cmdRunner = func(name string, args ...string) ([]byte, error) {
	return exec.Command(name, args...).CombinedOutput()
}

// linuxAutostart repairs the systemd user-service autostart defects on Linux: it re-binds the
// service to default.target (kardianos writes a dead multi-user.target wanted-by) and enables
// lingering so the user manager runs at WSL boot rather than only on the first login session.
type linuxAutostart struct {
	run          cmdRunner
	user         string
	systemdCheck func() bool
}

// @description    Builds the Linux autostart hooks for the daemon user service.
//
// newLinuxAutostart wires the production command runner, the current Unix user name, and the
// systemd detection check so the returned hooks shell out to systemctl and loginctl at install
// time.
//
// @return          *linuxAutostart  "autostart hooks backed by systemctl and loginctl"
func newLinuxAutostart() *linuxAutostart {
	return &linuxAutostart{
		run:          defaultCmdRunner,
		user:         currentUserName(),
		systemdCheck: systemdAvailable,
	}
}

// @description    Returns the current platform's autostart hooks.
//
// On Linux the hooks repair the systemd user-service autostart configuration; on other platforms
// the no-op implementation from autostart_other.go is returned instead.
//
// @return          autostartHooks  "Linux systemd hooks, or a no-op on unsupported platforms"
func newAutostartHooks() autostartHooks {
	return newLinuxAutostart()
}

// @description    Reports the current Unix user name for linger management.
//
// currentUserName prefers the account database via os/user, falls back to the USER environment
// variable, and finally returns an empty string. An empty user makes loginctl operate on the
// caller's own user, which is correct when the CLI runs as the target daemon user.
//
// @return          string  "login name, or empty to let loginctl target the caller"
func currentUserName() string {
	if u, err := user.Current(); err == nil && u.Username != "" {
		return u.Username
	}
	return os.Getenv("USER")
}

// @description    Reports whether the current process runs under systemd.
//
// systemdAvailable mirrors kardianos's detection by checking for the runtime marker directory, so
// the autostart hooks stay inert on SysV/Upstart/OpenRC where user services are unsupported.
//
// @return          bool  "true when /run/systemd/system exists as a directory"
func systemdAvailable() bool {
	info, err := os.Stat(systemdMarkerPath)
	return err == nil && info.IsDir()
}

// @description    Repairs autostart after the service is installed.
//
// AfterInstall re-binds the user service to default.target and enables lingering so the daemon
// starts at WSL boot. Every step is idempotent and best-effort: failures are logged at debug level
// and never propagated, because a partially repaired install still starts the daemon on the first
// session and must not block the Install/Start pipeline.
//
// @return          error  "always nil; repair failures are logged, not returned"
func (a *linuxAutostart) AfterInstall() error {
	if !a.systemdCheck() {
		return nil
	}
	a.ensureDefaultTargetWants()
	a.ensureLinger()
	return nil
}

// @description    Removes autostart wiring before the service is uninstalled.
//
// BeforeUninstall drops the default.target wanted-by link that AfterInstall added, since kardianos
// only disables its own multi-user.target wanted-by. The removal is idempotent and best-effort so a
// missing link never blocks uninstall.
//
// @return          error  "always nil; removal failures are logged, not returned"
func (a *linuxAutostart) BeforeUninstall() error {
	if !a.systemdCheck() {
		return nil
	}
	if _, err := a.run("systemctl", "--user", "remove-wants", userDefaultTarget, daemonServiceName); err != nil {
		slog.Debug("remove-wants failed", "target", userDefaultTarget, "error", err)
	}
	return nil
}

// @description    Idempotently binds the user service to default.target.
//
// ensureDefaultTargetWants runs systemctl --user add-wants so the user manager pulls the daemon up
// when it reaches default.target, correcting the dead multi-user.target wanted-by that kardianos
// writes. add-wants is idempotent, so repeating it on every run is safe.
func (a *linuxAutostart) ensureDefaultTargetWants() {
	if _, err := a.run("systemctl", "--user", "add-wants", userDefaultTarget, daemonServiceName); err != nil {
		slog.Debug("add-wants failed", "target", userDefaultTarget, "error", err)
	}
}

// @description    Enables user lingering when it is not already enabled.
//
// ensureLinger queries the current linger state and, when it is not yes, runs loginctl
// enable-linger so the user manager starts at WSL boot. A failure (typically missing polkit
// privileges) is logged as a warning with the exact sudo command the user should run, but is not
// propagated: the daemon still starts when a WSL or shell session opens.
func (a *linuxAutostart) ensureLinger() {
	if a.lingerEnabled() {
		return
	}
	args := []string{"enable-linger"}
	if a.user != "" {
		args = append(args, a.user)
	}
	if _, err := a.run("loginctl", args...); err != nil {
		slog.Warn("could not enable lingering for the user service; the daemon will start when a session opens",
			"error", err, "manual", sudoLingerHint(a.user))
	}
}

// @description    Reports whether lingering is already enabled for the user.
//
// lingerEnabled queries loginctl for the Linger property. A query failure returns false so the
// caller conservatively attempts to enable lingering rather than silently skipping it.
//
// @return          bool  "true when loginctl reports Linger=yes, false otherwise or on query error"
func (a *linuxAutostart) lingerEnabled() bool {
	args := []string{"show-user"}
	if a.user != "" {
		args = append(args, a.user)
	}
	args = append(args, "-p", "Linger", "--value")
	out, err := a.run("loginctl", args...)
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) == "yes"
}

// @description    Builds the sudo command a user should run to enable lingering manually.
//
// sudoLingerHint returns the explicit sudo loginctl enable-linger command for the given user, or a
// $USER-quoted form when the user name is unknown so the hint is always copy-pasteable.
//
// @param           username  "target user name, or empty to quote $USER"
//
// @return          string    "sudo loginctl enable-linger command for the user"
func sudoLingerHint(username string) string {
	if username == "" {
		return `sudo loginctl enable-linger "$USER"`
	}
	return "sudo loginctl enable-linger " + username
}
