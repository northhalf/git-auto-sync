package engine

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/daemonstate"
	"github.com/northhalf/git-auto-sync/internal/logging"
	"github.com/northhalf/git-auto-sync/internal/watcher"
)

// ErrRepoNotTracked indicates a control operation targeted a repository not currently monitored by
// the engine.
var ErrRepoNotTracked = errors.New("repository is not monitored")

// LocalChangePollInterval controls how often each watcher polls its .git/config for [auto-sync]
// changes. Tests override it to run without waiting a full minute.
var LocalChangePollInterval = time.Minute

// watcherHandle tracks a running repository watcher through its done channel and manual trigger
// channel.
type watcherHandle struct {
	done    <-chan struct{}
	cancel  context.CancelFunc
	trigger chan struct{}
}

// Manager owns the set of running repository watchers and reconciles it against configuration: it
// cancels watchers whose repository left the configuration, starts watchers for newly added
// repositories, supports on-demand sync/resume triggers, and persists per-repository runtime status
// to state.json via daemonstate.Recorder.
type Manager struct {
	mu            sync.Mutex
	watchers      map[string]*watcherHandle
	start         func(repoPath string, envs []string) *watcherHandle
	recorder      *daemonstate.Recorder
	onStateChange func()
}

// @description    Creates a new repository watcher manager.
//
// NewManager returns a Manager that starts repository watchers with startWatcher and records their
// runtime status through a new daemon state recorder.
//
// @return          *Manager  "manager backed by startWatcher and a state recorder"
func NewManager() *Manager {
	m := &Manager{
		watchers: make(map[string]*watcherHandle),
		recorder: daemonstate.NewRecorder(),
	}
	m.start = m.startWatcher
	return m
}

// @description    Reconciles running watchers against the configured repository list.
//
// Reconcile removes handles for watchers that have exited, cancels every watcher whose repository
// is no longer listed, then starts a watcher for every repository in repos that is not already
// running. A canceled watcher exits asynchronously and its handle is cleaned up on a later pass.
// An unexpected exit forgets only the active heartbeat so a replacement can recover the persisted
// LastSyncedAt; an exit after configuration removal deletes the repository state.
//
// @param           repos  "repository paths that should be monitored"
//
// @param           envs   "daemon-level environment entries applied to newly started watchers"
func (m *Manager) Reconcile(repos []string, envs []string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for repo, handle := range m.watchers {
		select {
		case <-handle.done:
			delete(m.watchers, repo)
			if m.recorder != nil {
				if slices.Contains(repos, repo) {
					m.recorder.Forget(repo)
				} else {
					m.recorder.Remove(repo)
				}
			}
			continue
		default:
		}
		if !slices.Contains(repos, repo) {
			handle.cancel()
		}
	}

	for _, repo := range repos {
		if _, exists := m.watchers[repo]; exists {
			continue
		}
		m.watchers[repo] = m.start(repo, envs)
	}
}

// @description    Requests an immediate synchronization for a tracked repository.
//
// TriggerSync sends a non-blocking manual trigger to the watcher monitoring repoPath. When a sync
// trigger is already queued, the extra send is coalesced. Returns ErrRepoNotTracked when repoPath
// is not currently monitored.
//
// @param           repoPath  "path to the monitored repository"
//
// @return          error     "nil on success, or ErrRepoNotTracked when repoPath is not monitored"
func (m *Manager) TriggerSync(repoPath string) error {
	m.mu.Lock()
	handle, exists := m.watchers[repoPath]
	m.mu.Unlock()

	if !exists || handle == nil || handle.trigger == nil {
		return ErrRepoNotTracked
	}

	select {
	case <-handle.done:
		return ErrRepoNotTracked
	default:
	}

	select {
	case handle.trigger <- struct{}{}:
	default:
	}
	return nil
}

// @description    Restarts a single repository watcher to clear a paused state.
//
// ResumeRepo cancels any running or paused watcher for repoPath, waits outside the mutex for its
// goroutine to exit, then starts a fresh watcher with envs. Callers should ensure repoPath is still
// present in configuration before calling ResumeRepo.
//
// @param           repoPath  "path to the repository to resume"
//
// @param           envs      "daemon-level environment entries applied to the restarted watcher"
//
// @return          error     "nil after starting the replacement watcher"
func (m *Manager) ResumeRepo(repoPath string, envs []string) error {
	m.mu.Lock()
	handle, exists := m.watchers[repoPath]
	if exists && handle != nil {
		handle.cancel()
		delete(m.watchers, repoPath)
	}
	m.mu.Unlock()

	if exists && handle != nil && handle.done != nil {
		<-handle.done
	}

	m.mu.Lock()
	if _, already := m.watchers[repoPath]; !already {
		m.watchers[repoPath] = m.start(repoPath, envs)
	}
	m.mu.Unlock()
	return nil
}

// @description    Starts one repository watcher.
//
// startWatcher builds the repository configuration, applies daemon-level environment entries, and
// runs WatchForChangesWithTrigger until the manager cancels its context.
//
// @param           repoPath  "path to the repository to watch"
//
// @param           envs      "daemon-level environment entries applied to the repository configuration"
//
// @return          *watcherHandle  "handle carrying done, cancel, and manual trigger channels"
func (m *Manager) startWatcher(repoPath string, envs []string) *watcherHandle {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	trigger := make(chan struct{}, 1)

	go func() {
		defer close(done)
		defer cancel()

		logger := logging.WithRepo(repoPath)
		cfg, err := config.NewRepoConfig(repoPath)
		if err != nil {
			logger.Error("build repo config failed", "error", err)
			return
		}
		logger.Info("monitoring repo")
		cfg.Env = append(cfg.Env, envs...)

		// Daemon-level environment entries are captured at start time. Changing global Envs triggers
		// RestartAll on the next config poll or IPC reload so active watchers pick up updated env.
		go watchForLocalChange(ctx, cancel, logger, repoPath)

		if err := watcher.WatchForChangesWithTrigger(ctx, logger, cfg, m.stateReporter(repoPath), trigger); err != nil {
			logger.Error("watcher exited with error", "error", err)
		}
	}()

	return &watcherHandle{done: done, cancel: cancel, trigger: trigger}
}

// @description    Registers a callback invoked whenever any watcher reports a state transition.
//
// SetOnStateChange allows embedders (such as mobile UI bridges) to push immediate state updates
// without polling state.json. Passing nil clears the callback.
//
// @param           fn  "callback invoked after a watcher reports a state change, or nil"
func (m *Manager) SetOnStateChange(fn func()) {
	m.mu.Lock()
	m.onStateChange = fn
	m.mu.Unlock()
}

// @description    Builds a watcher state callback for a repository.
//
// stateReporter returns a callback that records repoPath's runtime status through the manager's
// recorder (if configured) and invokes any registered onStateChange listener, or nil when neither is
// configured.
//
// @param           repoPath  "path to the repository whose status is recorded"
//
// @return          func(watcher.StateReport)  "state callback, or nil when no recorder or listener is configured"
func (m *Manager) stateReporter(repoPath string) func(watcher.StateReport) {
	recorder := m.recorder
	m.mu.Lock()
	hasListener := m.onStateChange != nil
	m.mu.Unlock()
	if recorder == nil && !hasListener {
		return nil
	}
	return func(r watcher.StateReport) {
		if recorder != nil {
			status := daemonstate.StatusRunning
			stage := ""
			if r.Paused {
				status = daemonstate.StatusPaused
				stage = r.Stage
			}
			recorder.Set(repoPath, status, stage, r.LastSyncedAt)
		}

		m.mu.Lock()
		cb := m.onStateChange
		m.mu.Unlock()
		if cb != nil {
			cb()
		}
	}
}

// @description    Refreshes the heartbeat for every running watcher.
//
// Heartbeat bumps the persisted UpdatedAt timestamp for every tracked repository so the CLI and
// GUI can distinguish a live daemon from one that has stopped.
func (m *Manager) Heartbeat() {
	if m.recorder != nil {
		m.recorder.Heartbeat()
	}
}

// @description    Cancels, waits for exit, and clears every running watcher.
//
// StopAll cancels every active watcher context, empties the handle map under lock, and blocks
// outside the lock until every watcher goroutine has closed its done channel.
func (m *Manager) StopAll() {
	m.mu.Lock()
	handles := make([]*watcherHandle, 0, len(m.watchers))
	for _, handle := range m.watchers {
		handle.cancel()
		handles = append(handles, handle)
	}
	m.watchers = make(map[string]*watcherHandle)
	m.mu.Unlock()

	for _, handle := range handles {
		<-handle.done
	}
}

// @description    Cancels, waits for exit, and clears every running watcher for restart.
//
// RestartAll stops all active watchers so the next Reconcile pass can safely start fresh watchers
// without concurrent .git/index.lock contention.
func (m *Manager) RestartAll() {
	m.StopAll()
}

// @description    Resolves the repository's shared Git config file path for normal and linked worktree layouts.
//
// @param           repoPath  "repository or linked worktree root path"
//
// @return          string    "path to the repository config file"
func resolveGitConfigPath(repoPath string) string {
	dotGit := filepath.Join(repoPath, ".git")
	info, err := os.Stat(dotGit)
	if err == nil && !info.IsDir() {
		raw, readErr := os.ReadFile(dotGit)
		if readErr == nil {
			line := strings.TrimSpace(string(raw))
			if len(line) >= len("gitdir:") && strings.EqualFold(line[:len("gitdir:")], "gitdir:") {
				gitDir := strings.TrimSpace(line[len("gitdir:"):])
				if gitDir != "" {
					if !filepath.IsAbs(gitDir) {
						gitDir = filepath.Join(repoPath, gitDir)
					}
					gitDir = filepath.Clean(gitDir)
					if commonRaw, commonErr := os.ReadFile(filepath.Join(gitDir, "commondir")); commonErr == nil {
						commonRel := strings.TrimSpace(string(commonRaw))
						if commonRel != "" {
							commonDir := commonRel
							if !filepath.IsAbs(commonDir) {
								commonDir = filepath.Join(gitDir, commonRel)
							}
							return filepath.Join(filepath.Clean(commonDir), "config")
						}
					}
					return filepath.Join(gitDir, "config")
				}
			}
		}
	}
	return filepath.Join(dotGit, "config")
}

// @description    Restarts the watcher when its repository [auto-sync] settings change.
//
// watchForLocalChange establishes the initial [auto-sync] baseline immediately at startup when
// the repository config file is readable, then polls its modification time every
// LocalChangePollInterval. When [auto-sync] changes, it cancels the watcher context so Reconcile
// restarts it with updated settings.
//
// @param           ctx       "context shared with the watcher; canceling it stops the watcher"
//
// @param           cancel    "cancellation function called when [auto-sync] changes"
//
// @param           logger    "repository-scoped logger"
//
// @param           repoPath  "path to the repository being watched"
func watchForLocalChange(ctx context.Context, cancel context.CancelFunc, logger *slog.Logger, repoPath string) {
	ticker := time.NewTicker(LocalChangePollInterval)
	defer ticker.Stop()

	gitConfigPath := resolveGitConfigPath(repoPath)
	var lastMod time.Time
	var lastFingerprint string
	initialized := false

	if info, err := os.Stat(gitConfigPath); err == nil {
		if local, err := config.ReadLocalSettings(repoPath); err == nil {
			lastMod = info.ModTime()
			lastFingerprint = config.SyncSettingsFingerprint(local)
			initialized = true
		}
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			info, err := os.Stat(gitConfigPath)
			if err != nil {
				if !os.IsNotExist(err) {
					logger.Error("stat git config failed", "error", err)
				}
				continue
			}
			mod := info.ModTime()
			if initialized && mod.Equal(lastMod) {
				continue
			}

			local, err := config.ReadLocalSettings(repoPath)
			if err != nil {
				logger.Error("read local settings failed", "error", err)
				continue
			}
			lastMod = mod
			fp := config.SyncSettingsFingerprint(local)
			if !initialized {
				lastFingerprint = fp
				initialized = true
				continue
			}
			if fp == lastFingerprint {
				continue
			}
			logger.Info("local auto-sync settings changed, restarting watcher")
			cancel()
			return
		}
	}
}
