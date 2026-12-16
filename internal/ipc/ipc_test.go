package ipc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHandler struct {
	synced  string
	resumed string
	reloads atomic.Int32
	syncErr error
}

func (f *fakeHandler) TriggerSync(repo string) error {
	f.synced = repo
	return f.syncErr
}

func (f *fakeHandler) ResumeRepo(repo string) error {
	f.resumed = repo
	return nil
}

func (f *fakeHandler) Reload() {
	f.reloads.Add(1)
}

func testIPCAddress(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return fmt.Sprintf(`\\.\pipe\git-auto-sync-test-%d-%d`, os.Getpid(), time.Now().UnixNano())
	}
	return filepath.Join(t.TempDir(), "daemon.sock")
}

// @description    Verifies local IPC client-server round trips and unavailable errors.
//
// @param           t  "test handle used for server lifecycle and assertions"
func Test_IPCRoundTrip(t *testing.T) {
	addr := testIPCAddress(t)
	h := &fakeHandler{}
	srv := NewServer(h)
	if err := srv.Start(addr); err != nil {
		t.Fatalf("Start(%q) returned error: %v", addr, err)
	}

	client := NewClient(addr)
	ctx := context.Background()

	health, err := client.Health(ctx)
	if err != nil {
		t.Fatalf("Health returned error: %v", err)
	}
	if !health.OK || health.PID != os.Getpid() {
		t.Fatalf("unexpected health response: %+v", health)
	}

	if err := client.SyncRepo(ctx, "/repo/one"); err != nil {
		t.Fatalf("SyncRepo returned error: %v", err)
	}
	if h.synced != "/repo/one" {
		t.Fatalf("synced = %q, want /repo/one", h.synced)
	}

	if err := client.ResumeRepo(ctx, "/repo/two"); err != nil {
		t.Fatalf("ResumeRepo returned error: %v", err)
	}
	if h.resumed != "/repo/two" {
		t.Fatalf("resumed = %q, want /repo/two", h.resumed)
	}

	if err := client.Reload(ctx); err != nil {
		t.Fatalf("Reload returned error: %v", err)
	}
	if h.reloads.Load() != 1 {
		t.Fatalf("reloads = %d, want 1", h.reloads.Load())
	}

	h.syncErr = errors.New("repository is not monitored")
	if err := client.SyncRepo(ctx, "/missing"); err == nil || errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("SyncRepo(/missing) error = %v, want server application error", err)
	}

	shutCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := srv.Close(shutCtx); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	if _, err := client.Health(ctx); !errors.Is(err, ErrDaemonUnavailable) {
		t.Fatalf("Health after Close = %v, want ErrDaemonUnavailable", err)
	}
}
