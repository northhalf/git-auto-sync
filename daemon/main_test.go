package main

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Verifies order-independent environment slice comparison.
//
// @param           t  "test handle used for assertions"
func Test_EnvsEqual(t *testing.T) {
	if !envsEqual([]string{"A=1", "B=2"}, []string{"B=2", "A=1"}) {
		t.Fatal("expected reordered env slices to be equal")
	}
	if envsEqual([]string{"A=1"}, []string{"A=2"}) {
		t.Fatal("expected modified env value not to be equal")
	}
	if envsEqual([]string{"A=1"}, []string{"A=1", "B=2"}) {
		t.Fatal("expected different lengths not to be equal")
	}
}

// @description    Verifies configReloader survives startup read errors without panicking and recovers on retry.
//
// @param           t  "test handle used to assert resilient startup and subsequent reload recovery"
func Test_ConfigReloader_StartupErrorRecoversWithoutPanic(t *testing.T) {
	var readErr error = errors.New("corrupt config.json")
	cfg := &config.Settings{Repos: []string{"/repo/one"}}
	mod := time.Time{}

	reloader := newConfigReloader(
		func() (*config.Settings, error) {
			if readErr != nil {
				return nil, readErr
			}
			return cfg, nil
		},
		func() (time.Time, error) {
			return mod, nil
		},
	)

	initial := reloader.loadInitial()
	if initial == nil || len(initial.Repos) != 0 {
		t.Fatalf("expected non-nil empty initial config on failure, got %+v", initial)
	}

	readErr = nil
	reloaded, restarted, updated := reloader.syncIfChanged(false)
	if !updated {
		t.Fatal("expected syncIfChanged to retry and load config even when mtime remained zero")
	}
	if restarted {
		t.Fatal("expected initial successful load after startup error not to trigger watcher restart")
	}
	if !slices.Equal(reloaded.Repos, []string{"/repo/one"}) {
		t.Fatalf("expected recovered repo list, got %v", reloaded.Repos)
	}
}

// @description    Verifies failed reload reads do not advance lastMod so the next poll retries at the same mtime.
//
// @param           t  "test handle used to assert transient reload retry behavior"
func Test_ConfigReloader_TransientReadErrorRetriesSameModTime(t *testing.T) {
	t1 := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	t2 := t1.Add(time.Minute)

	interval15 := 15
	curMod := t1
	curCfg := &config.Settings{Repos: []string{"/repo/a"}}
	var readErr error

	reloader := newConfigReloader(
		func() (*config.Settings, error) {
			if readErr != nil {
				return nil, readErr
			}
			return curCfg, nil
		},
		func() (time.Time, error) {
			return curMod, nil
		},
	)

	initial := reloader.loadInitial()
	if !slices.Equal(initial.Repos, []string{"/repo/a"}) {
		t.Fatalf("unexpected initial repos: %v", initial.Repos)
	}

	// Simulate modified config whose read transiently fails.
	curMod = t2
	curCfg = &config.Settings{
		Repos:        []string{"/repo/a", "/repo/b"},
		SyncInterval: &interval15,
	}
	readErr = errors.New("sharing violation")

	got, restarted, updated := reloader.syncIfChanged(false)
	if updated || restarted {
		t.Fatalf("expected failed read not to mark config updated/restarted (updated=%v, restarted=%v)", updated, restarted)
	}
	if !slices.Equal(got.Repos, []string{"/repo/a"}) {
		t.Fatalf("expected previous config preserved on transient read failure, got %v", got.Repos)
	}

	// Next poll sees the same mtime t2 and must retry instead of skipping the update.
	readErr = nil
	got, restarted, updated = reloader.syncIfChanged(false)
	if !updated || !restarted {
		t.Fatalf("expected retry at same mtime to succeed and trigger restart (updated=%v, restarted=%v)", updated, restarted)
	}
	if !slices.Equal(got.Repos, []string{"/repo/a", "/repo/b"}) {
		t.Fatalf("expected updated repos after retry, got %v", got.Repos)
	}
}
