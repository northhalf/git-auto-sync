package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/kardianos/service"
	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/daemonservice"
	"github.com/northhalf/git-auto-sync/internal/daemonstate"
)

type fakeServiceController struct {
	status       service.Status
	statusErr    error
	ensureCalls  int
	stopCalls    int
	restartCalls int
	disableCalls int
}

func (f *fakeServiceController) EnsureRunning() error {
	f.ensureCalls++
	f.status = service.StatusRunning
	f.statusErr = nil
	return nil
}

func (f *fakeServiceController) Stop() error {
	f.stopCalls++
	f.status = service.StatusStopped
	return nil
}

func (f *fakeServiceController) Restart() error {
	f.restartCalls++
	f.status = service.StatusRunning
	return nil
}

func (f *fakeServiceController) Disable() error {
	f.disableCalls++
	f.status = service.StatusUnknown
	f.statusErr = daemonservice.ErrNotInstalled
	return nil
}

func (f *fakeServiceController) Status() (service.Status, error) {
	return f.status, f.statusErr
}

func setupGUIAppTest(t *testing.T) (*App, *fakeServiceController) {
	t.Helper()
	cfgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("HOME", cfgDir)
	t.Setenv("APPDATA", cfgDir)

	fakeSvc := &fakeServiceController{
		status:    service.StatusUnknown,
		statusErr: daemonservice.ErrNotInstalled,
	}
	logPath := filepath.Join(t.TempDir(), "daemon.log")
	app := &App{
		daemonLogPath: logPath,
		serviceFactory: func() (serviceController, error) {
			return fakeSvc, nil
		},
	}
	return app, fakeSvc
}

// @description    Verifies AddRepo, RemoveRepo (including deleted directories), and GetDashboard.
//
// @param           t  "test handle used for isolated setup and assertions"
func Test_AppRepoLifecycleAndDashboard(t *testing.T) {
	app, fakeSvc := setupGUIAppTest(t)

	repoA, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := git.PlainInit(repoA, false); err != nil {
		t.Fatal(err)
	}
	repoB := filepath.Join(t.TempDir(), "deleted-repo")

	if err := app.AddRepo(repoA); err != nil {
		t.Fatalf("AddRepo(repoA) failed: %v", err)
	}
	if fakeSvc.ensureCalls != 1 {
		t.Fatalf("ensureCalls = %d, want 1", fakeSvc.ensureCalls)
	}

	if err := daemonstate.RecordSyncSuccess(repoA); err != nil {
		t.Fatal(err)
	}
	// Inject a stale/deleted tracked repo directly into config.json.
	s, err := config.ReadGlobalSettings()
	if err != nil {
		t.Fatal(err)
	}
	s.Repos = append(s.Repos, repoB)
	if err := config.WriteGlobalSettings(s); err != nil {
		t.Fatal(err)
	}

	dash, err := app.GetDashboard()
	if err != nil {
		t.Fatalf("GetDashboard failed: %v", err)
	}
	if dash.DaemonStatus != "running" {
		t.Fatalf("DaemonStatus = %q, want running", dash.DaemonStatus)
	}
	if len(dash.Repos) != 2 {
		t.Fatalf("len(Repos) = %d, want 2", len(dash.Repos))
	}
	if dash.Repos[0].Status != "running" || dash.Repos[0].LastSyncedLabel == "" {
		t.Fatalf("unexpected repoA DTO: %+v", dash.Repos[0])
	}

	// Remove deleted repoB first: service stays active because repoA remains.
	if err := app.RemoveRepo(repoB); err != nil {
		t.Fatalf("RemoveRepo(deleted) failed: %v", err)
	}
	if fakeSvc.disableCalls != 0 {
		t.Fatalf("disableCalls = %d, want 0 while repoA tracked", fakeSvc.disableCalls)
	}

	// Removing final repoA disables the daemon service.
	if err := app.RemoveRepo(repoA); err != nil {
		t.Fatalf("RemoveRepo(repoA) failed: %v", err)
	}
	if fakeSvc.disableCalls != 1 {
		t.Fatalf("disableCalls = %d, want 1 after last repo removed", fakeSvc.disableCalls)
	}
}

// @description    Verifies global and per-repository settings persistence and validation.
//
// @param           t  "test handle used for isolated setup and assertions"
func Test_AppSettingsPersistence(t *testing.T) {
	app, _ := setupGUIAppTest(t)

	repoPath := t.TempDir()
	if _, err := git.PlainInit(repoPath, false); err != nil {
		t.Fatal(err)
	}
	if err := app.AddRepo(repoPath); err != nil {
		t.Fatal(err)
	}

	zero := 0
	if err := app.SaveGlobalSettings(SaveGlobalSettingsInput{SyncInterval: &zero}); err == nil {
		t.Fatal("expected error for non-positive global syncInterval")
	}
	if err := app.SaveGlobalSettings(SaveGlobalSettingsInput{Envs: []string{"NO_EQUALS"}}); err == nil {
		t.Fatal("expected error for malformed env entry")
	}

	gSync, gDeb := 30, 5
	if err := app.SaveGlobalSettings(SaveGlobalSettingsInput{
		SyncInterval: &gSync,
		Debounce:     &gDeb,
		Envs:         []string{"B=2", "A=1"},
	}); err != nil {
		t.Fatalf("SaveGlobalSettings failed: %v", err)
	}

	lSync := 12
	if err := app.SaveRepoSettings(SaveRepoSettingsInput{
		RepoPath:     repoPath,
		SyncInterval: &lSync,
	}); err != nil {
		t.Fatalf("SaveRepoSettings set failed: %v", err)
	}

	dash, err := app.GetDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if len(dash.GlobalSettings.Envs) != 2 || dash.GlobalSettings.Envs[0] != "A=1" {
		t.Fatalf("unexpected sorted envs: %v", dash.GlobalSettings.Envs)
	}
	if dash.Repos[0].EffectiveSyncInterval != 12 || dash.Repos[0].EffectiveDebounce != 5 {
		t.Fatalf("unexpected effective repo intervals: %+v", dash.Repos[0])
	}

	// Clearing local syncInterval reverts effective value to global 30m.
	if err := app.SaveRepoSettings(SaveRepoSettingsInput{RepoPath: repoPath}); err != nil {
		t.Fatalf("SaveRepoSettings clear failed: %v", err)
	}
	dash, err = app.GetDashboard()
	if err != nil {
		t.Fatal(err)
	}
	if dash.Repos[0].EffectiveSyncInterval != 30 {
		t.Fatalf("after clear EffectiveSyncInterval = %d, want 30", dash.Repos[0].EffectiveSyncInterval)
	}

	builtin := config.BuiltinGitExec
	if err := app.SaveGlobalSettings(SaveGlobalSettingsInput{GitExec: &builtin}); err != nil {
		t.Fatalf("SaveGlobalSettings builtin gitexec failed: %v", err)
	}
	if err := app.SaveRepoSettings(SaveRepoSettingsInput{RepoPath: repoPath, GitExec: &builtin}); err != nil {
		t.Fatalf("SaveRepoSettings builtin gitexec failed: %v", err)
	}
}

// @description    Verifies GetDaemonLogs reads lines from the configured log path.
//
// @param           t  "test handle used for temporary log assertions"
func Test_AppGetDaemonLogs(t *testing.T) {
	app, _ := setupGUIAppTest(t)

	if err := os.WriteFile(app.daemonLogPath, []byte("alpha\nbeta\ngamma\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lines, err := app.GetDaemonLogs(2)
	if err != nil {
		t.Fatalf("GetDaemonLogs failed: %v", err)
	}
	if len(lines) != 2 || lines[0] != "beta" || lines[1] != "gamma" {
		t.Fatalf("GetDaemonLogs = %v, want [beta gamma]", lines)
	}
	_ = time.Second
}
