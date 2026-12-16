package engine

import (
	"testing"
	"time"

	"github.com/northhalf/git-auto-sync/internal/daemonstate"
	"github.com/northhalf/git-auto-sync/internal/watcher"
)

// setupStateReporterEnv isolates XDG_CONFIG_HOME, HOME, and APPDATA so the manager's recorder writes
// state.json to a temporary directory.
func setupStateReporterEnv(t *testing.T) {
	t.Helper()
	newConfigDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", newConfigDir)
	t.Setenv("HOME", newConfigDir)
	t.Setenv("APPDATA", newConfigDir)
}

// @description    Verifies stateReporter records watcher transitions.
//
// @param           t  "test handle used for isolated state setup and assertions"
func Test_StateReporterRecordsTransitions(t *testing.T) {
	setupStateReporterEnv(t)
	m := NewManager()

	cb := m.stateReporter("/repo")
	if cb == nil {
		t.Fatalf("assertion failed: cb != nil")
	}

	cb(watcher.StateReport{Paused: false})
	cb(watcher.StateReport{Paused: true, Stage: "rebase"})

	state, err := daemonstate.ReadState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(state.Repos) != 1 {
		t.Fatalf("got %v, want %v", len(state.Repos), 1)
	}
	if state.Repos[0].Repo != "/repo" || state.Repos[0].Status != daemonstate.StatusPaused || state.Repos[0].Stage != "rebase" {
		t.Fatalf("unexpected state entry: %+v", state.Repos[0])
	}
}

// @description    Verifies stateReporter returns nil without a recorder.
//
// @param           t  "test handle used for assertions"
func Test_StateReporterNilWithoutRecorder(t *testing.T) {
	m := &Manager{watchers: make(map[string]*watcherHandle)}
	if m.stateReporter("/repo") != nil {
		t.Fatalf("expected nil stateReporter without recorder")
	}
}

// @description    Verifies Heartbeat refreshes persisted timestamps.
//
// @param           t  "test handle used for isolated state setup and assertions"
func Test_HeartbeatRefreshesState(t *testing.T) {
	setupStateReporterEnv(t)
	m := NewManager()

	m.stateReporter("/repo")(watcher.StateReport{Paused: false})
	before, err := daemonstate.ReadState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	time.Sleep(10 * time.Millisecond)
	m.Heartbeat()

	after, err := daemonstate.ReadState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !after.Repos[0].UpdatedAt.After(before.Repos[0].UpdatedAt) {
		t.Fatalf("expected UpdatedAt to advance on Heartbeat")
	}
}

// @description    Verifies Reconcile deletes state on config removal and preserves it on unexpected exit.
//
// @param           t  "test handle used for isolated state setup and assertions"
func Test_ReconcileStateLifecycle(t *testing.T) {
	setupStateReporterEnv(t)
	fs := newFakeStart()
	m := &Manager{
		watchers: make(map[string]*watcherHandle),
		start:    fs.start,
		recorder: daemonstate.NewRecorder(),
	}
	lastSynced := time.Unix(5000, 0)
	m.recorder.Set("/repo", daemonstate.StatusRunning, "", lastSynced)

	m.Reconcile([]string{"/repo"}, nil)
	fs.close("/repo")
	m.Reconcile([]string{"/repo"}, nil)

	state, err := daemonstate.ReadState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(state.Repos) != 1 || !state.Repos[0].LastSyncedAt.Equal(lastSynced) {
		t.Fatalf("unexpected state after watcher restart: %+v", state.Repos)
	}

	fs.close("/repo")
	m.Reconcile(nil, nil)

	state, err = daemonstate.ReadState()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(state.Repos) != 0 {
		t.Fatalf("got %v, want 0 after config removal", len(state.Repos))
	}
}
