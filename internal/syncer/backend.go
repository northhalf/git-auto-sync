package syncer

import (
	"errors"
	"log/slog"
	"sync"

	"github.com/northhalf/git-auto-sync/internal/config"
)

// GitBackend defines the Git operations required by AutoSync. Desktop deployments default to
// cliBackend (which shells out to the platform git executable), while embedded and mobile
// deployments use NativeBackend (pure Go with go-git, Git LFS, and lightweight rebase).
type GitBackend interface {
	EnsureAuthor(logger *slog.Logger, repoConfig config.RepoConfig) error
	Commit(logger *slog.Logger, repoConfig config.RepoConfig) error
	Fetch(logger *slog.Logger, repoConfig config.RepoConfig) error
	ResolveUpstreamState(logger *slog.Logger, repoConfig config.RepoConfig) (upstreamState, error)
	Rebase(logger *slog.Logger, repoConfig config.RepoConfig) error
	Push(logger *slog.Logger, repoConfig config.RepoConfig) error
}

type cliBackend struct{}

// @description    Validates Git author identity via the git CLI.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to inspect"
//
// @return          error       "nil when both author fields exist, or an author or Git error"
func (cliBackend) EnsureAuthor(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return ensureGitAuthor(logger, repoConfig)
}

// @description    Commits eligible worktree changes via the git CLI.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to commit"
//
// @return          error       "nil on success or no eligible changes, or a repository or Git error"
func (cliBackend) Commit(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return commit(logger, repoConfig)
}

// @description    Fetches the configured upstream branch via the git CLI.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to fetch"
//
// @return          error       "nil on success or skip, or the fetch error"
func (cliBackend) Fetch(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return fetch(logger, repoConfig)
}

// @description    Resolves HEAD vs upstream state via the git CLI.
//
// @param           logger        "repository-scoped logger"
//
// @param           repoConfig    "configuration for the repository to inspect"
//
// @return          upstreamState "resolved synchronization state"
//
// @return          error         "nil on success, or an error inspecting Git refs"
func (cliBackend) ResolveUpstreamState(logger *slog.Logger, repoConfig config.RepoConfig) (upstreamState, error) {
	return resolveUpstreamState(logger, repoConfig)
}

// @description    Rebases onto the configured upstream via the git CLI.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to rebase"
//
// @return          error       "nil on success, errRebaseFailed on conflict, or another error"
func (cliBackend) Rebase(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return rebase(logger, repoConfig)
}

// @description    Pushes local commits to the configured upstream via the git CLI.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to push"
//
// @return          error       "nil on success or skip, or a push error"
func (cliBackend) Push(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return push(logger, repoConfig)
}

var (
	backendMu      sync.RWMutex
	defaultBackend GitBackend = cliBackend{}
)

// @description    Sets the process-wide default Git backend used by AutoSync.
//
// SetDefaultBackend installs b for subsequent AutoSync calls across CLI, daemon, and embedded
// mobile engines. Passing nil resets the backend to the standard git CLI implementation.
//
// @param           b  "GitBackend implementation to install, or nil to restore cliBackend"
func SetDefaultBackend(b GitBackend) {
	backendMu.Lock()
	if b == nil {
		defaultBackend = cliBackend{}
	} else {
		defaultBackend = b
	}
	backendMu.Unlock()
}

// @description    Returns the current process-wide default Git backend.
//
// @return          GitBackend  "active default backend"
func getDefaultBackend() GitBackend {
	backendMu.RLock()
	b := defaultBackend
	backendMu.RUnlock()
	if b == nil {
		return cliBackend{}
	}
	return b
}

// @description    Synchronizes a Git repository using an explicit GitBackend.
//
// AutoSyncWithBackend executes the full synchronization pipeline against backend: repository state
// check, author verification, commit, fetch, upstream state resolution, rebase, and push. Pause
// alerts on invalid repository state or rebase conflict behave identically to AutoSync.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to synchronize"
//
// @param           backend     "Git backend implementation; nil falls back to cliBackend"
//
// @return          error       "nil on success, or an error tagged with its failing synchronization stage"
func AutoSyncWithBackend(logger *slog.Logger, repoConfig config.RepoConfig, backend GitBackend) error {
	if backend == nil {
		backend = cliBackend{}
	}

	logger.Debug("starting sync")

	if err := checkRepoState(logger, repoConfig); err != nil {
		alertPaused(logger, "send repo state alert failed", "Git Auto Sync - Paused", "Sync paused for - "+repoConfig.RepoPath+": "+err.Error())
		return newSyncError(repoStateStage(err), err)
	}

	if err := backend.EnsureAuthor(logger, repoConfig); err != nil {
		return newSyncError(SyncStageAuthor, err)
	}

	if err := backend.Commit(logger, repoConfig); err != nil {
		return newSyncError(SyncStageCommit, err)
	}

	if err := backend.Fetch(logger, repoConfig); err != nil {
		return newSyncError(SyncStageFetch, err)
	}

	state, err := backend.ResolveUpstreamState(logger, repoConfig)
	if err != nil {
		return newSyncError(SyncStageCompare, err)
	}
	logger.Info("sync state resolved", "state", state)

	switch state {
	case upstreamStateNone, upstreamStateEqual:
		// Nothing to rebase or push: HEAD has no upstream or already matches it.
	case upstreamStateLocalAhead:
		if err := backend.Push(logger, repoConfig); err != nil {
			return newSyncError(SyncStagePush, err)
		}
	case upstreamStateUpstreamAhead, upstreamStateDiverged:
		if err := backend.Rebase(logger, repoConfig); err != nil {
			if errors.Is(err, errRebaseFailed) {
				alertPaused(logger, "send rebase conflict alert failed", "Git Auto Sync - Conflict", "Could not rebase for - "+repoConfig.RepoPath)
			}
			return newSyncError(SyncStageRebase, err)
		}
		if state == upstreamStateDiverged {
			if err := backend.Push(logger, repoConfig); err != nil {
				return newSyncError(SyncStagePush, err)
			}
		}
	}

	logger.Info("sync completed")
	return nil
}
