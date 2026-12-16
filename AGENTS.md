# AGENTS.md

This file provides guidance to coding agents working in this repository (`github.com/northhalf/git-auto-sync`), a lightweight CLI and background daemon that automatically commits, rebases, and pushes personal Git repositories across Linux, macOS, Windows, and Android (Termux).

## Prerequisites

- Go 1.25 or newer (`go.mod` declares `go 1.25.0`; CI runs Go 1.26).
- The `git` executable. Sync operations shell out to Git, and repository tests create commits and local remotes.
- A Git identity for tests that create commits:

  ```bash
  git config --global user.email "test@example.com"
  git config --global user.name "Git Auto Sync Tests"
  ```

- CI uses `golangci-lint` v2.12.2 (matching `.github/workflows/ci.yml`). Install the same version when reproducing its lint job:

  ```bash
  curl -sSfL https://raw.githubusercontent.com/golangci/golangci-lint/master/install.sh | sh -s -- -b $(go env GOPATH)/bin v2.12.2
  ```

## Build, test, and lint

Run commands from the repository root unless a command says otherwise.

```bash
# Build both executables into ./bin (keeps debug symbols)
make

# Build stripped release binaries (-s -w); set GOOS=windows to cross-compile with .exe suffix
RELEASE=true make

# Run the full test suite
go test ./...

# Run one package
go test ./internal/syncer

# Run one test by exact name
go test ./internal/syncer -run '^Test_NewFile$'

# Disable the test cache while iterating
go test -count=1 ./internal/syncer -run '^Test_RebaseBothCommitsConflict$'

# Run the CI linter
golangci-lint run ./...

# Check formatting across all 10 Go packages without modifying files
test -z "$(gofmt -l -- *.go daemon/*.go internal/config/*.go internal/daemonservice/*.go internal/daemonstate/*.go internal/logging/*.go internal/notification/*.go internal/syncer/*.go internal/termux/*.go internal/watcher/*.go)"

# Apply formatting across all 10 Go packages
gofmt -w -- *.go daemon/*.go internal/config/*.go internal/daemonservice/*.go internal/daemonstate/*.go internal/logging/*.go internal/notification/*.go internal/syncer/*.go internal/termux/*.go internal/watcher/*.go
```

The integration-style tests under `internal/syncer` copy repositories from `internal/syncer/testdata` into temporary directories using `os.CopyFS`. Fixtures store repository metadata as `.gitted`; test helpers rename it to `.git` after copying. Fetch and rebase fixtures also rewrite `$TESTDATA$` remote paths. Preserve that layout when adding fixture cases.

## Architecture

The project produces two executables:

- The root `main` package builds `git-auto-sync`, the user-facing CLI:
  - `main.go` defines `watch`, `sync`, `check`, `config`, and `daemon` commands. On Android, it applies the local device timezone and sanitizes `os.Args` via `internal/termux`.
  - `daemon_cmd.go` implements daemon service lifecycle subcommands (`status`, `run`, `stop`, `restart`, `uninstall`), repository/environment management (`list`, `add`, `remove`, `env`), and aligned repository status table rendering using `internal/daemonstate`.
  - `config_cmd.go` implements the `git-config`-style settings command (`--global`, `--local`, `--get`, `--list`, `--unset`).
  - `repository.go` contains shared CLI repository validation via `go-git`.
- `daemon/` builds `git-auto-sync-daemon`, the background service process:
  - `daemon/main.go` implements `Daemon`, starts repository watchers, and polls `config.json` modification time every minute to reconcile added/removed repositories and restart watchers when global sync settings change.
  - `daemon/watcher_manager.go` implements `watcherManager`, reconciling per-repository watcher goroutines, polling `<repo>/.git/config` for `[auto-sync]` fingerprint changes, and refreshing `daemonstate` heartbeats.
  - `daemon/main_nonandroid.go` runs `Daemon` through `internal/daemonservice` (`kardianos/service`).
  - `daemon/main_android.go` runs `Daemon` in the foreground for Termux `runit` supervision.
  - Service setup expects `git-auto-sync-daemon` to live beside `git-auto-sync`.

Shared behavior is organized into 8 packages under `internal/` by responsibility:

1. `internal/config`: Stores global settings (`repos`, `envs`, `syncInterval`, `debounce`, `gitexec`) in the platform `config.json` and per-repository settings in the Git config section `[auto-sync]`. Precedence is repository-local > global > defaults (`syncInterval` 60 minutes, `debounce` 10 minutes, `gitexec` `git` via `PATH`). `SettingKeys` is the single key-accessor table, and `SyncSettingsFingerprint` drives hot reload without restarting the daemon. Manual `sync` accepts `--env KEY=VALUE` overrides.
2. `internal/syncer`: Implements `AutoSync(logger, repoConfig)`:
   - `checkRepoState`: pauses with a platform alert before mutating if a Git operation is in progress, `HEAD` is detached, or the current branch has no upstream.
   - `ensureGitAuthor`: verifies `user.email` and `user.name`.
   - `commit`: stages and commits eligible changes via `git status --porcelain`, `git add`, and `git commit`; skips nested Git repositories (including linked worktrees) and unchanged pointer-only Git LFS files; caches the Git index and `.gitignore` rules once per round via `IgnoreChecker`.
   - `fetch`: fetches the current branch's configured upstream branch.
   - `resolveUpstreamState`: classifies `HEAD` vs upstream as `none`, `equal`, `local-ahead`, `upstream-ahead`, or `diverged`.
   - `rebase` / `push`: acts according to upstream state; a rebase conflict runs `git rebase --abort`, returns `errRebaseFailed`, sends a notification alert, and stops before push.
   - Uses `go-git` only for read-only inspection; mutating and network operations run through package-private `gitCommand` (inherits parent environment with overrides, redacts environment values from command errors, passes `-c safe.directory=<repo>` on Windows, and routes via `termux.Command` on Android).
   - `sync_error.go` attaches pipeline stages to errors, and `IsRemoteSyncError` classifies retryable `fetch`/`push` failures.
3. `internal/watcher`: Implements `WatchForChanges`, combining recursive filesystem notifications (`rjeczalik/notify`), periodic `syncInterval` ticks, and platform wake notifications (`NewAwakeNotifier`) in a per-repository state machine. Eligible filesystem events are debounced; periodic and wake events trigger immediate syncs; triggers during an active sync coalesce; remote errors retry with capped backoff (2, 4, 8, 15, 30, then 60 minutes); non-remote errors pause only that repository and report state transitions through `reportState`.
4. `internal/daemonstate`: Persists per-repository runtime status (`running` / `paused`, pause `stage`, `updatedAt` heartbeat, `lastSyncedAt`) atomically to `state.json` beside `config.json`. The daemon writes updates via `Recorder` and refreshes heartbeats; CLI `sync` updates `LastSyncedAt` via `RecordSyncSuccess`; CLI commands treat entries older than `StaleThreshold` (3 minutes) as stale.
5. `internal/daemonservice`: Abstracts service lifecycle (`EnsureRunning`, `Stop`, `Restart`, `Disable`, `Status`, `ErrNotInstalled`) across `kardianos/service` (`backend_nonandroid.go`, capturing Windows `APPDATA`, `LOCALAPPDATA`, `USERPROFILE`, and `Path` for `LocalSystem`), Linux systemd user-service autostart repair (`autostart_linux.go`: binding to `default.target` and running `loginctl enable-linger` for WSL/boot), and Termux `runit` (`backend_android.go`, `runit.go`).
6. `internal/notification`: Sends platform-native pause and conflict alerts (`beeep` with embedded `warning.png` via `go:embed` on desktop; `termux-notification` on Android), degrading gracefully when notification services are unavailable (`ErrUnavailable`, `WarnIfUnavailable`).
7. `internal/logging`: Configures structured `log/slog` logging to separate rotating log files (`lumberjack`, 10 MB, 3 backups) for the CLI (`git-auto-sync.log`) and daemon (`git-auto-sync-daemon.log`), optional `--debug` / `DEBUG=true` stdout output, and `WithRepo` repository-scoped loggers.
8. `internal/termux`: Centralizes Android/Termux workarounds for `CGO_ENABLED=0` binaries: `Command` (runs static-PIE Termux binaries via `linker64`), `ProgramPath`, `SanitizeArgs` (drops duplicated `argv[1]` from `termux-app#4630`), and `ApplyLocalTimezone` (adopts the Android device timezone instead of Go Android's UTC default).

### Shared ignore rules (`IgnoreChecker` / `ShouldIgnoreFile`)

- Tracked files always bypass every ignore rule.
- Untracked paths exclude editor swap/backup files (`.swp`, `~*`, `*~`), `.git/` metadata, OS hidden attributes (Windows `FILE_ATTRIBUTE_HIDDEN` and macOS `UF_HIDDEN`, with no name exceptions), dot-prefixed path components (except `.github/`, `.gitignore`, `.gitattributes`, `.gitmodules`, `.gitkeep`, `.mailmap`, and `*.example`), empty files (except `.gitkeep`), and `.gitignore`/exclude matches.
- `IgnoreChecker` resolves symlinked repository roots (and walks to the nearest existing ancestor for deleted or renamed paths) when checking repository boundaries. Keep watcher event filtering and commit filtering aligned when changing ignore behavior.

### Platform wake and CGO behavior

- **Darwin** (`awake_notifier_darwin.go`): uses `mac-sleep-notifier`.
- **Linux** (`awake_notifier_linux.go`, `linux && !android`): subscribes to `systemd-logind` `PrepareForSleep` over the system D-Bus (degrades to a no-op if unavailable).
- **Windows** (`awake_notifier_windows.go`): registers Win32 `RegisterSuspendResumeNotification` callbacks (degrades to a no-op if unavailable).
- **Android** (`awake_notifier_android.go`, `android && arm64`): no-op implementation.
- Release builds (`.goreleaser.yaml`) enable `CGO_ENABLED=1` only for Darwin (required by `rjeczalik/notify`); Linux, Windows, and Android builds set `CGO_ENABLED=0`.

## Code style

- Use standard-library error wrapping (do not add `tracerr`) and standard-library test assertions (do not add `gotest.tools`).
- All functions — especially exported ones — **must** include structured doc comments using the following tag-based style:
  - `@description` – place a brief summary on the tag line. When more context is needed, add a blank comment line and a separate detail paragraph that starts with the function name.
  - `@param` – add one entry for each parameter: its name and a short explanation (for example, `"configuration for the repository to synchronize"`).
  - `@return` – add one entry for each return value: its name, when available, and what it represents or when it is returned.
  - Insert a blank `//` comment line between every two `@...` tag lines, including consecutive `@param` and `@return` entries. IDE documentation renderers otherwise join the tags into one paragraph.
  - Keep blank `//` comment lines around the detail paragraph as well.
  - Write detail paragraphs as regular `// text` comments. Do not align continuation lines under `@description`; `gofmt` converts those lines into indented comment text and visually separates them from the tag line.

Example:

```go
// @description    Synchronizes a Git repository.
//
// AutoSync verifies that the repository is in a syncable state, verifies the Git author, commits
// eligible worktree changes, and fetches the current branch's upstream branch. A rebase conflict
// aborts the rebase, sends a platform alert, and stops the pipeline before push.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to synchronize"
//
// @return          error       "nil on success, or an error from any synchronization stage"
func AutoSync(logger *slog.Logger, repoConfig config.RepoConfig) error {
	// ...
}
```

## Project skills

Repository-specific skills live under `.agents/skills/`:

- [verify](.agents/skills/verify/SKILL.md): build and drive the real `git-auto-sync` binary against an isolated throwaway repository for end-to-end verification.
- [writing-commit-message](.agents/skills/writing-commit-message/SKILL.md): specification and workflow for generating commit messages into `.tmp/commit_message.md`.
