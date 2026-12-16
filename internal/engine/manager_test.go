package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	git "github.com/go-git/go-git/v5"
	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/logging"
	"github.com/northhalf/git-auto-sync/internal/watcher"
)

type fakeStartCall struct {
	repo string
	envs []string
}

type fakeStart struct {
	started  []fakeStartCall
	handles  map[string]chan struct{}
	triggers map[string]chan struct{}
}

func newFakeStart() *fakeStart {
	return &fakeStart{
		handles:  make(map[string]chan struct{}),
		triggers: make(map[string]chan struct{}),
	}
}

func (f *fakeStart) start(repo string, envs []string) *watcherHandle {
	f.started = append(f.started, fakeStartCall{repo: repo, envs: append([]string(nil), envs...)})
	done := make(chan struct{})
	trigger := make(chan struct{}, 1)
	f.handles[repo] = done
	f.triggers[repo] = trigger
	var once sync.Once
	return &watcherHandle{
		done:    done,
		trigger: trigger,
		cancel:  func() { once.Do(func() { close(done) }) },
	}
}

func (f *fakeStart) close(repo string) {
	if done, ok := f.handles[repo]; ok {
		close(done)
	}
}

func (f *fakeStart) exited(repo string) bool {
	select {
	case <-f.handles[repo]:
		return true
	default:
		return false
	}
}

// @description    Verifies Manager reconciliation across start, removal, and restart passes.
//
// @param           t  "test handle used for assertions"
func Test_ManagerReconcile(t *testing.T) {
	fs := newFakeStart()
	mgr := &Manager{watchers: make(map[string]*watcherHandle), start: fs.start}

	mgr.Reconcile([]string{"/a", "/b"}, []string{"K=V"})
	if len(fs.started) != 2 {
		t.Fatalf("got %v, want %v", len(fs.started), 2)
	}
	if fs.started[0].repo != "/a" || fs.started[1].repo != "/b" {
		t.Fatalf("unexpected started order: %+v", fs.started)
	}
	if !reflect.DeepEqual(fs.started[0].envs, []string{"K=V"}) {
		t.Fatalf("got %#v, want %#v", fs.started[0].envs, []string{"K=V"})
	}

	mgr.Reconcile([]string{"/a", "/b"}, []string{"K=V"})
	if len(fs.started) != 2 {
		t.Fatalf("got %v, want %v", len(fs.started), 2)
	}

	mgr.Reconcile([]string{"/a"}, []string{"K=V"})
	if !fs.exited("/b") || fs.exited("/a") {
		t.Fatalf("unexpected exit state: a=%v b=%v", fs.exited("/a"), fs.exited("/b"))
	}

	mgr.Reconcile([]string{"/a"}, []string{"K=V"})
	mgr.Reconcile([]string{"/a", "/b"}, []string{"K=V"})
	if len(fs.started) != 3 || fs.started[2].repo != "/b" {
		t.Fatalf("unexpected restart after re-add: %+v", fs.started)
	}
}

// @description    Verifies RestartAll cancels every handle, waits for exit, and clears the map.
//
// @param           t  "test handle used for concurrency assertions"
func Test_RestartAllWaitsForWatcherExit(t *testing.T) {
	exited := make(chan struct{})
	mgr := &Manager{
		watchers: map[string]*watcherHandle{
			"/repo/a": {
				cancel: func() {
					go func() {
						time.Sleep(50 * time.Millisecond)
						close(exited)
					}()
				},
				done: exited,
			},
		},
	}

	mgr.RestartAll()

	select {
	case <-exited:
	default:
		t.Fatal("RestartAll returned before watcher finished exiting")
	}
	if len(mgr.watchers) != 0 {
		t.Fatalf("got %d watchers, want 0", len(mgr.watchers))
	}
}

// @description    Verifies TriggerSync sends non-blockingly and errors for untracked repos.
//
// @param           t  "test handle used for assertions"
func Test_TriggerSync(t *testing.T) {
	fs := newFakeStart()
	mgr := &Manager{watchers: make(map[string]*watcherHandle), start: fs.start}

	if err := mgr.TriggerSync("/missing"); !errors.Is(err, ErrRepoNotTracked) {
		t.Fatalf("TriggerSync(/missing) = %v, want ErrRepoNotTracked", err)
	}

	mgr.Reconcile([]string{"/repo/a"}, nil)
	if err := mgr.TriggerSync("/repo/a"); err != nil {
		t.Fatalf("TriggerSync(/repo/a) error = %v", err)
	}
	// Second immediate send must coalesce without blocking.
	if err := mgr.TriggerSync("/repo/a"); err != nil {
		t.Fatalf("second TriggerSync(/repo/a) error = %v", err)
	}

	select {
	case <-fs.triggers["/repo/a"]:
	default:
		t.Fatal("expected trigger signal in channel")
	}
}

// @description    Verifies ResumeRepo cancels the existing watcher and starts a replacement.
//
// @param           t  "test handle used for assertions"
func Test_ResumeRepo(t *testing.T) {
	fs := newFakeStart()
	mgr := &Manager{watchers: make(map[string]*watcherHandle), start: fs.start}

	mgr.Reconcile([]string{"/repo/a"}, []string{"OLD=1"})
	oldDone := fs.handles["/repo/a"]

	if err := mgr.ResumeRepo("/repo/a", []string{"NEW=2"}); err != nil {
		t.Fatalf("ResumeRepo error = %v", err)
	}

	select {
	case <-oldDone:
	default:
		t.Fatal("old watcher was not canceled before replacement started")
	}
	if len(fs.started) != 2 {
		t.Fatalf("started count = %d, want 2", len(fs.started))
	}
	if !reflect.DeepEqual(fs.started[1].envs, []string{"NEW=2"}) {
		t.Fatalf("restarted envs = %v, want [NEW=2]", fs.started[1].envs)
	}
}

// @description    Verifies watchForLocalChange ignores unrelated changes and detects first-minute edits.
//
// @param           t  "test handle used to create the repo and drive the poller"
func Test_WatchForLocalChange(t *testing.T) {
	LocalChangePollInterval = 40 * time.Millisecond
	t.Cleanup(func() { LocalChangePollInterval = time.Minute })

	repoPath := t.TempDir()
	repo, err := git.PlainInit(repoPath, false)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled := make(chan struct{}, 1)
	go watchForLocalChange(ctx, func() { cancel(); canceled <- struct{}{} }, logging.WithRepo(repoPath), repoPath)

	// Allow startup baseline to settle, then write an unrelated section.
	time.Sleep(15 * time.Millisecond)
	cfg, err := repo.Config()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	cfg.Raw.Section("remote").Subsection("origin").SetOption("url", "https://example.com/repo")
	if err := repo.SetConfig(cfg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	select {
	case <-canceled:
		t.Fatal("watcher restarted on unrelated .git/config change")
	case <-time.After(120 * time.Millisecond):
	}

	if err := config.SetLocalSetting(repoPath, "syncInterval", "15"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not restart on [auto-sync] change")
	}
}

// @description    Verifies SetOnStateChange invokes the registered listener on watcher reports.
//
// @param           t  "test handle used for assertions"
func Test_SetOnStateChangeNotified(t *testing.T) {
	mgr := &Manager{watchers: make(map[string]*watcherHandle)}
	var calls atomic.Int32
	mgr.SetOnStateChange(func() { calls.Add(1) })

	report := mgr.stateReporter("/repo/example")
	report(watcher.StateReport{Paused: false, LastSyncedAt: time.Now()})
	report(watcher.StateReport{Paused: true, Stage: "rebase"})

	if got := calls.Load(); got != 2 {
		t.Fatalf("onStateChange calls = %d, want 2", got)
	}
}

// @description    Verifies resolveGitConfigPath resolves linked worktree and submodule .git pointer files.
//
// @param           t  "test handle used for filesystem assertions"
func Test_ResolveGitConfigPath_LinkedWorktree(t *testing.T) {
	root := t.TempDir()

	mainRepo := filepath.Join(root, "main")
	wtGitDir := filepath.Join(mainRepo, ".git", "worktrees", "wt1")
	wtRepo := filepath.Join(root, "wt1")
	for _, d := range []string{wtGitDir, wtRepo} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	mainConfig := filepath.Join(mainRepo, ".git", "config")
	if err := os.WriteFile(mainConfig, []byte("[core]\n\tbare = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtGitDir, "commondir"), []byte("../..\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtRepo, ".git"), []byte("gitdir: "+wtGitDir+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got := resolveGitConfigPath(wtRepo); got != mainConfig {
		t.Fatalf("resolveGitConfigPath(linked worktree) = %q, want %q", got, mainConfig)
	}

	// Submodule-style .git file without commondir resolves to <gitDir>/config.
	subGitDir := filepath.Join(root, "modules", "sub")
	subWorktree := filepath.Join(root, "sub")
	for _, d := range []string{subGitDir, subWorktree} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(subWorktree, ".git"), []byte("gitdir: ../modules/sub\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantSubCfg := filepath.Join(subGitDir, "config")
	if got := resolveGitConfigPath(subWorktree); got != wantSubCfg {
		t.Fatalf("resolveGitConfigPath(submodule) = %q, want %q", got, wantSubCfg)
	}
}

// @description    Verifies watchForLocalChange retries after a failed config read even if mtime does not advance.
//
// @param           t  "test handle used to drive corrupt-then-restored config reads"
func Test_WatchForLocalChange_RetriesAfterReadError(t *testing.T) {
	LocalChangePollInterval = 30 * time.Millisecond
	t.Cleanup(func() { LocalChangePollInterval = time.Minute })

	repoPath := t.TempDir()
	if _, err := git.PlainInit(repoPath, false); err != nil {
		t.Fatalf("PlainInit: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	canceled := make(chan struct{}, 1)
	go watchForLocalChange(ctx, func() { cancel(); canceled <- struct{}{} }, logging.WithRepo(repoPath), repoPath)

	// Let initial baseline establish.
	time.Sleep(15 * time.Millisecond)

	cfgPath := resolveGitConfigPath(repoPath)
	origBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read initial config: %v", err)
	}

	// Write malformed INI so config.ReadLocalSettings fails, and capture its mtime.
	tBad := time.Now().Add(2 * time.Second).Truncate(time.Second)
	if err := os.WriteFile(cfgPath, []byte("[broken\n"), 0o600); err != nil {
		t.Fatalf("write invalid config: %v", err)
	}
	if err := os.Chtimes(cfgPath, tBad, tBad); err != nil {
		t.Fatalf("chtimes invalid config: %v", err)
	}

	// Allow at least one failing poll cycle.
	time.Sleep(90 * time.Millisecond)

	// Restore valid config with [auto-sync] change while keeping the exact same mtime tBad.
	updatedCfg := string(origBytes) + "\n[auto-sync]\n\tsyncInterval = 15\n"
	if err := os.WriteFile(cfgPath, []byte(updatedCfg), 0o600); err != nil {
		t.Fatalf("write updated config: %v", err)
	}
	if err := os.Chtimes(cfgPath, tBad, tBad); err != nil {
		t.Fatalf("chtimes updated config: %v", err)
	}

	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("watcher did not retry and detect [auto-sync] change after transient read error")
	}
}
