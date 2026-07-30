//go:build linux && !android

package daemonservice

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

// scriptedRunner records each command as a joined string and returns scripted output and errors in
// call order, so tests can assert the exact systemctl/loginctl invocations without shelling out.
type scriptedRunner struct {
	calls []string
	outs  []string
	errs  []error
	i     int
}

func (s *scriptedRunner) run(name string, args ...string) ([]byte, error) {
	s.calls = append(s.calls, name+" "+strings.Join(args, " "))
	var out []byte
	var err error
	if s.i < len(s.outs) {
		out = []byte(s.outs[s.i])
	}
	if s.i < len(s.errs) {
		err = s.errs[s.i]
	}
	s.i++
	return out, err
}

// newTestAutostart wires a scripted runner and a deterministic systemd check so the hooks' command
// behavior is independent of the host running the test.
func newTestAutostart(r *scriptedRunner, systemd bool) *linuxAutostart {
	return &linuxAutostart{
		run:          r.run,
		user:         "tester",
		systemdCheck: func() bool { return systemd },
	}
}

// @description    Verifies AfterInstall binds default.target and enables lingering.
//
// @param           t  "test handle used for assertions"
func TestAfterInstallBindsDefaultTargetAndEnablesLinger(t *testing.T) {
	r := &scriptedRunner{outs: []string{"", "no", ""}, errs: []error{nil, nil, nil}}
	a := newTestAutostart(r, true)

	if err := a.AfterInstall(); err != nil {
		t.Fatalf("AfterInstall = %v, want nil", err)
	}

	want := []string{
		"systemctl --user add-wants default.target git-auto-sync-daemon",
		"loginctl show-user tester -p Linger --value",
		"loginctl enable-linger tester",
	}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

// @description    Verifies AfterInstall skips enable-linger when lingering is already on.
//
// @param           t  "test handle used for assertions"
func TestAfterInstallSkipsLingerWhenAlreadyEnabled(t *testing.T) {
	r := &scriptedRunner{outs: []string{"", "yes"}, errs: []error{nil, nil}}
	a := newTestAutostart(r, true)

	if err := a.AfterInstall(); err != nil {
		t.Fatalf("AfterInstall = %v, want nil", err)
	}

	for _, call := range r.calls {
		if strings.Contains(call, "enable-linger") {
			t.Fatalf("enable-linger should not run when Linger=yes; calls = %v", r.calls)
		}
	}
	if len(r.calls) != 2 {
		t.Fatalf("calls = %v, want exactly add-wants and the linger query", r.calls)
	}
}

// @description    Verifies AfterInstall logs a sudo hint when enable-linger lacks privileges.
//
// @param           t  "test handle used for assertions"
func TestAfterInstallLingerFailureLogsSudoHint(t *testing.T) {
	r := &scriptedRunner{
		outs: []string{"", "no", ""},
		errs: []error{nil, nil, errors.New("Interactive authentication required")},
	}
	a := newTestAutostart(r, true)

	logs := captureSlog(t, func() {
		if err := a.AfterInstall(); err != nil {
			t.Fatalf("AfterInstall = %v, want nil", err)
		}
	})

	if !strings.Contains(logs, "could not enable lingering") {
		t.Fatalf("logs = %q, want a lingering warning", logs)
	}
	if !strings.Contains(logs, "sudo loginctl enable-linger tester") {
		t.Fatalf("logs = %q, want the sudo hint for the user", logs)
	}
}

// @description    Verifies AfterInstall is a no-op when systemd is unavailable.
//
// @param           t  "test handle used for assertions"
func TestAfterInstallNoSystemdIsNoop(t *testing.T) {
	r := &scriptedRunner{}
	a := newTestAutostart(r, false)

	if err := a.AfterInstall(); err != nil {
		t.Fatalf("AfterInstall = %v, want nil", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls = %v, want none without systemd", r.calls)
	}
}

// @description    Verifies AfterInstall survives an add-wants failure and still checks lingering.
//
// @param           t  "test handle used for assertions"
func TestAfterInstallAddWantsFailureIsLogged(t *testing.T) {
	r := &scriptedRunner{
		outs: []string{"", "yes"},
		errs: []error{errors.New("systemctl: command not found"), nil, nil},
	}
	a := newTestAutostart(r, true)

	logs := captureSlog(t, func() {
		if err := a.AfterInstall(); err != nil {
			t.Fatalf("AfterInstall = %v, want nil", err)
		}
	})

	if !strings.Contains(logs, "add-wants failed") {
		t.Fatalf("logs = %q, want the add-wants failure debug line", logs)
	}
	if len(r.calls) < 2 {
		t.Fatalf("calls = %v, want lingering to be checked after add-wants fails", r.calls)
	}
}

// @description    Verifies BeforeUninstall removes the default.target wanted-by link.
//
// @param           t  "test handle used for assertions"
func TestBeforeUninstallRemovesDefaultTargetWants(t *testing.T) {
	r := &scriptedRunner{}
	a := newTestAutostart(r, true)

	if err := a.BeforeUninstall(); err != nil {
		t.Fatalf("BeforeUninstall = %v, want nil", err)
	}

	want := []string{"systemctl --user remove-wants default.target git-auto-sync-daemon"}
	if !reflect.DeepEqual(r.calls, want) {
		t.Fatalf("calls = %v, want %v", r.calls, want)
	}
}

// @description    Verifies BeforeUninstall is a no-op when systemd is unavailable.
//
// @param           t  "test handle used for assertions"
func TestBeforeUninstallNoSystemdIsNoop(t *testing.T) {
	r := &scriptedRunner{}
	a := newTestAutostart(r, false)

	if err := a.BeforeUninstall(); err != nil {
		t.Fatalf("BeforeUninstall = %v, want nil", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls = %v, want none without systemd", r.calls)
	}
}

// @description    Verifies sudoLingerHint quotes $USER when the name is unknown.
//
// @param           t  "test handle used for assertions"
func TestSudoLingerHint(t *testing.T) {
	if got := sudoLingerHint(""); got != `sudo loginctl enable-linger "$USER"` {
		t.Fatalf("sudoLingerHint(\"\") = %q, want the $USER-quoted form", got)
	}
	if got := sudoLingerHint("bob"); got != "sudo loginctl enable-linger bob" {
		t.Fatalf("sudoLingerHint(\"bob\") = %q, want the explicit user form", got)
	}
}
