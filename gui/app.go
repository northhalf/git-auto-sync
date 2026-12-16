package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/kardianos/service"
	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/daemonservice"
	"github.com/northhalf/git-auto-sync/internal/daemonstate"
	"github.com/northhalf/git-auto-sync/internal/ipc"
	"github.com/northhalf/git-auto-sync/internal/logging"
	"github.com/northhalf/git-auto-sync/internal/syncer"
	wailsruntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type serviceController interface {
	EnsureRunning() error
	Stop() error
	Restart() error
	Disable() error
	Status() (service.Status, error)
}

type noopDaemon struct{}

func (noopDaemon) Start(service.Service) error { return nil }
func (noopDaemon) Stop(service.Service) error  { return nil }

// GlobalSettingsDTO exposes global daemon settings and built-in defaults to the frontend.
type GlobalSettingsDTO struct {
	SyncInterval        *int     `json:"syncInterval"`
	Debounce            *int     `json:"debounce"`
	GitExec             *string  `json:"gitExec"`
	Envs                []string `json:"envs"`
	DefaultSyncInterval int      `json:"defaultSyncInterval"`
	DefaultDebounce     int      `json:"defaultDebounce"`
	DefaultGitExec      string   `json:"defaultGitExec"`
}

// RepoItemDTO describes a single monitored repository's status, sync timing, and local overrides.
type RepoItemDTO struct {
	Path                  string  `json:"path"`
	Name                  string  `json:"name"`
	Status                string  `json:"status"`
	Stage                 string  `json:"stage,omitempty"`
	PauseReason           string  `json:"pauseReason,omitempty"`
	LastSyncedAt          string  `json:"lastSyncedAt,omitempty"`
	LastSyncedLabel       string  `json:"lastSyncedLabel"`
	LocalSyncInterval     *int    `json:"localSyncInterval"`
	LocalDebounce         *int    `json:"localDebounce"`
	LocalGitExec          *string `json:"localGitExec"`
	EffectiveSyncInterval int     `json:"effectiveSyncInterval"`
	EffectiveDebounce     int     `json:"effectiveDebounce"`
	EffectiveGitExec      string  `json:"effectiveGitExec"`
}

// DashboardData aggregates daemon service health, global settings, and repository rows.
type DashboardData struct {
	DaemonStatus   string            `json:"daemonStatus"`
	IPCConnected   bool              `json:"ipcConnected"`
	DaemonPID      int               `json:"daemonPid,omitempty"`
	LogPath        string            `json:"logPath"`
	GlobalSettings GlobalSettingsDTO `json:"globalSettings"`
	Repos          []RepoItemDTO     `json:"repos"`
}

// SaveGlobalSettingsInput carries user-edited global settings from the frontend.
type SaveGlobalSettingsInput struct {
	SyncInterval *int     `json:"syncInterval"`
	Debounce     *int     `json:"debounce"`
	GitExec      *string  `json:"gitExec"`
	Envs         []string `json:"envs"`
}

// SaveRepoSettingsInput carries per-repository [auto-sync] overrides from the frontend.
type SaveRepoSettingsInput struct {
	RepoPath     string  `json:"repoPath"`
	SyncInterval *int    `json:"syncInterval"`
	Debounce     *int    `json:"debounce"`
	GitExec      *string `json:"gitExec"`
}

// App is the Wails-bound backend controller for git-auto-sync-gui.
type App struct {
	ctx            context.Context
	ipcAddr        string
	daemonLogPath  string
	serviceFactory func() (serviceController, error)
}

// @description    Creates a new App instance with platform default IPC and service factories.
//
// @return          *App  "configured GUI application controller"
func NewApp() *App {
	addr, _ := ipc.DefaultAddress()
	return &App{
		ipcAddr:       addr,
		daemonLogPath: logging.DaemonLogPath(),
		serviceFactory: func() (serviceController, error) {
			return daemonservice.NewServiceWithDaemon(noopDaemon{})
		},
	}
}

func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
}

func (a *App) context() context.Context {
	if a.ctx != nil {
		return a.ctx
	}
	return context.Background()
}

func (a *App) ipcClient() *ipc.Client {
	if a.ipcAddr == "" {
		return nil
	}
	return ipc.NewClient(a.ipcAddr)
}

func (a *App) notifyReload() {
	client := a.ipcClient()
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(a.context(), 2*time.Second)
	defer cancel()
	_ = client.Reload(ctx)
}

// @description    Returns the current daemon, settings, and repository status snapshot.
//
// @return          DashboardData  "aggregated dashboard snapshot for the UI"
//
// @return          error          "nil on success, or an error reading config or state"
func (a *App) GetDashboard() (DashboardData, error) {
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return DashboardData{}, err
	}
	state, err := daemonstate.ReadState()
	if err != nil {
		return DashboardData{}, err
	}

	daemonStatus := a.queryDaemonStatus()
	ipcConnected := false
	daemonPID := 0
	if client := a.ipcClient(); client != nil {
		ctx, cancel := context.WithTimeout(a.context(), time.Second)
		health, hErr := client.Health(ctx)
		cancel()
		if hErr == nil && health.OK {
			ipcConnected = true
			daemonPID = health.PID
		}
	}

	now := time.Now()
	envs := slices.Clone(settings.Envs)
	if envs == nil {
		envs = []string{}
	}

	repos := make([]RepoItemDTO, 0, len(settings.Repos))
	for _, repoPath := range settings.Repos {
		local, localErr := config.ReadLocalSettings(repoPath)
		if localErr != nil {
			local = &config.Settings{}
		}
		effSync, effDebounce, effGit := config.Resolve(settings, local)

		status, stage, pauseReason, lastSyncedAt, lastLabel := resolveRepoDisplayState(repoPath, state, now)
		repos = append(repos, RepoItemDTO{
			Path:                  repoPath,
			Name:                  filepath.Base(repoPath),
			Status:                status,
			Stage:                 stage,
			PauseReason:           pauseReason,
			LastSyncedAt:          lastSyncedAt,
			LastSyncedLabel:       lastLabel,
			LocalSyncInterval:     local.SyncInterval,
			LocalDebounce:         local.Debounce,
			LocalGitExec:          local.GitExec,
			EffectiveSyncInterval: int(effSync / time.Minute),
			EffectiveDebounce:     int(effDebounce / time.Minute),
			EffectiveGitExec:      effGit,
		})
	}

	return DashboardData{
		DaemonStatus: daemonStatus,
		IPCConnected: ipcConnected,
		DaemonPID:    daemonPID,
		LogPath:      a.daemonLogPath,
		GlobalSettings: GlobalSettingsDTO{
			SyncInterval:        settings.SyncInterval,
			Debounce:            settings.Debounce,
			GitExec:             settings.GitExec,
			Envs:                envs,
			DefaultSyncInterval: int(config.DefaultSyncInterval / time.Minute),
			DefaultDebounce:     int(config.DefaultDebounce / time.Minute),
			DefaultGitExec:      config.DefaultGitExec,
		},
		Repos: repos,
	}, nil
}

// @description    Opens a native directory picker dialog.
//
// @return          string  "selected folder path, or empty string if canceled"
//
// @return          error   "nil on success, or an error opening the native dialog"
func (a *App) BrowseDirectory() (string, error) {
	if a.ctx == nil {
		return "", errors.New("GUI runtime is not initialized")
	}
	return wailsruntime.OpenDirectoryDialog(a.ctx, wailsruntime.OpenDialogOptions{
		Title: "Select Git Repository",
	})
}

// @description    Validates and adds a Git repository to daemon monitoring.
//
// @param           repoPath  "directory path selected by the user"
//
// @return          error     "nil on success, or a validation, config, or service error"
func (a *App) AddRepo(repoPath string) error {
	trimmed := strings.TrimSpace(repoPath)
	if trimmed == "" {
		return errors.New("repository path cannot be empty")
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return err
	}
	validRoot, err := config.ValidateGitRepo(absPath)
	if err != nil {
		return err
	}

	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	if !slices.Contains(settings.Repos, validRoot) {
		settings.Repos = append(settings.Repos, validRoot)
		if err := config.WriteGlobalSettings(settings); err != nil {
			return err
		}
	}

	srv, err := a.serviceFactory()
	if err != nil {
		return err
	}
	if err := srv.EnsureRunning(); err != nil {
		return err
	}
	a.notifyReload()
	return nil
}

// @description    Removes a repository from daemon monitoring.
//
// @param           repoPath  "tracked repository path to untrack"
//
// @return          error     "nil on success, or a validation, config, or service error"
func (a *App) RemoveRepo(repoPath string) error {
	absPath, err := filepath.Abs(strings.TrimSpace(repoPath))
	if err != nil {
		return err
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}

	target := absPath
	if validRoot, validErr := config.ValidateGitRepo(absPath); validErr == nil {
		target = validRoot
	} else if !slices.Contains(settings.Repos, absPath) {
		return validErr
	}

	pos := slices.Index(settings.Repos, target)
	if pos == -1 {
		return fmt.Errorf("repo not tracked - %s", target)
	}

	settings.Repos = append(settings.Repos[:pos], settings.Repos[pos+1:]...)
	if err := config.WriteGlobalSettings(settings); err != nil {
		return err
	}

	if len(settings.Repos) == 0 {
		srv, err := a.serviceFactory()
		if err != nil {
			return err
		}
		return srv.Disable()
	}

	a.notifyReload()
	return nil
}

// @description    Triggers an immediate synchronization for repoPath.
//
// SyncRepoNow asks the running daemon over local IPC to trigger an immediate watcher sync. When
// the daemon IPC endpoint is unavailable, it runs syncer.AutoSync directly and records the sync
// timestamp in state.json.
//
// @param           repoPath  "tracked repository root path"
//
// @return          error     "nil on success, or a synchronization or IPC error"
func (a *App) SyncRepoNow(repoPath string) error {
	if client := a.ipcClient(); client != nil {
		ctx, cancel := context.WithTimeout(a.context(), 5*time.Second)
		err := client.SyncRepo(ctx, repoPath)
		cancel()
		if err == nil {
			return nil
		}
		if !errors.Is(err, ipc.ErrDaemonUnavailable) {
			return err
		}
	}

	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	repoCfg, err := config.NewRepoConfig(repoPath)
	if err != nil {
		return err
	}
	repoCfg.Env = append(repoCfg.Env, settings.Envs...)

	if err := syncer.AutoSync(logging.WithRepo(repoPath), repoCfg); err != nil {
		return err
	}
	return daemonstate.RecordSyncSuccess(repoPath)
}

// @description    Resumes a paused repository watcher without restarting other repositories.
//
// @param           repoPath  "paused repository root path"
//
// @return          error     "nil on success, or an IPC or service restart error"
func (a *App) ResumeRepo(repoPath string) error {
	if client := a.ipcClient(); client != nil {
		ctx, cancel := context.WithTimeout(a.context(), 5*time.Second)
		err := client.ResumeRepo(ctx, repoPath)
		cancel()
		if err == nil {
			return nil
		}
		if !errors.Is(err, ipc.ErrDaemonUnavailable) {
			return err
		}
	}
	return a.RestartDaemon()
}

// @description    Installs (if needed) and starts the daemon background service.
//
// @return          error  "nil on success, or a service lifecycle error"
func (a *App) StartDaemon() error {
	srv, err := a.serviceFactory()
	if err != nil {
		return err
	}
	return srv.EnsureRunning()
}

// @description    Stops the running daemon background service.
//
// @return          error  "nil on success, or a service lifecycle error"
func (a *App) StopDaemon() error {
	srv, err := a.serviceFactory()
	if err != nil {
		return err
	}
	return srv.Stop()
}

// @description    Restarts the daemon background service.
//
// @return          error  "nil on success, or a service lifecycle error"
func (a *App) RestartDaemon() error {
	srv, err := a.serviceFactory()
	if err != nil {
		return err
	}
	err = srv.Restart()
	if errors.Is(err, daemonservice.ErrNotInstalled) {
		return srv.EnsureRunning()
	}
	return err
}

// @description    Stops and uninstalls the daemon background service while preserving config.
//
// @return          error  "nil on success, or a service lifecycle error"
func (a *App) UninstallDaemon() error {
	srv, err := a.serviceFactory()
	if err != nil {
		return err
	}
	return srv.Disable()
}

// @description    Validates and persists global daemon settings and reloads active watchers.
//
// @param           input  "global interval, debounce, gitexec, and environment entries"
//
// @return          error  "nil on success, or a validation or persistence error"
func (a *App) SaveGlobalSettings(input SaveGlobalSettingsInput) error {
	if input.SyncInterval != nil && *input.SyncInterval <= 0 {
		return fmt.Errorf("syncInterval must be positive: %d", *input.SyncInterval)
	}
	if input.Debounce != nil && *input.Debounce <= 0 {
		return fmt.Errorf("debounce must be positive: %d", *input.Debounce)
	}

	var gitExec *string
	if input.GitExec != nil {
		trimmed := strings.TrimSpace(*input.GitExec)
		if trimmed != "" {
			if trimmed != config.BuiltinGitExec {
				if _, err := os.Stat(trimmed); err != nil {
					return err
				}
			}
			gitExec = &trimmed
		}
	}

	envMap := make(map[string]string, len(input.Envs))
	for _, entry := range input.Envs {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return fmt.Errorf("env variable must be in the format 'KEY=VALUE': %s", entry)
		}
		envMap[strings.TrimSpace(k)] = v
	}
	envs := make([]string, 0, len(envMap))
	for k, v := range envMap {
		envs = append(envs, k+"="+v)
	}
	sort.Strings(envs)

	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	settings.SyncInterval = input.SyncInterval
	settings.Debounce = input.Debounce
	settings.GitExec = gitExec
	settings.Envs = envs

	if err := config.WriteGlobalSettings(settings); err != nil {
		return err
	}
	a.notifyReload()
	return nil
}

// @description    Validates and persists per-repository [auto-sync] settings.
//
// Passing nil or empty values clears the corresponding repository-local override so the repository
// inherits global or default values.
//
// @param           input  "repository path and optional per-repository overrides"
//
// @return          error  "nil on success, or a validation or config write error"
func (a *App) SaveRepoSettings(input SaveRepoSettingsInput) error {
	if strings.TrimSpace(input.RepoPath) == "" {
		return errors.New("repository path cannot be empty")
	}

	if input.SyncInterval != nil {
		if *input.SyncInterval <= 0 {
			return fmt.Errorf("syncInterval must be positive: %d", *input.SyncInterval)
		}
		if err := config.SetLocalSetting(input.RepoPath, "syncInterval", strconv.Itoa(*input.SyncInterval)); err != nil {
			return err
		}
	} else if err := config.UnsetLocalSetting(input.RepoPath, "syncInterval"); err != nil {
		return err
	}

	if input.Debounce != nil {
		if *input.Debounce <= 0 {
			return fmt.Errorf("debounce must be positive: %d", *input.Debounce)
		}
		if err := config.SetLocalSetting(input.RepoPath, "debounce", strconv.Itoa(*input.Debounce)); err != nil {
			return err
		}
	} else if err := config.UnsetLocalSetting(input.RepoPath, "debounce"); err != nil {
		return err
	}

	if input.GitExec != nil && strings.TrimSpace(*input.GitExec) != "" {
		trimmed := strings.TrimSpace(*input.GitExec)
		if trimmed != config.BuiltinGitExec {
			if _, err := os.Stat(trimmed); err != nil {
				return err
			}
		}
		if err := config.SetLocalSetting(input.RepoPath, "gitexec", trimmed); err != nil {
			return err
		}
	} else if err := config.UnsetLocalSetting(input.RepoPath, "gitexec"); err != nil {
		return err
	}

	if client := a.ipcClient(); client != nil {
		ctx, cancel := context.WithTimeout(a.context(), 5*time.Second)
		_ = client.ResumeRepo(ctx, input.RepoPath)
		cancel()
	}

	return nil
}

// @description    Returns up to limit trailing lines from the daemon log file.
//
// @param           limit     "maximum trailing log lines to read"
//
// @return          []string  "log lines in chronological order"
//
// @return          error     "nil on success or absence, or a file read error"
func (a *App) GetDaemonLogs(limit int) ([]string, error) {
	return logging.ReadRecentLogs(a.daemonLogPath, limit)
}

func (a *App) queryDaemonStatus() string {
	srv, err := a.serviceFactory()
	if err != nil {
		return "unknown"
	}
	status, err := srv.Status()
	switch {
	case errors.Is(err, daemonservice.ErrNotInstalled):
		return "not installed"
	case err != nil:
		return "unknown"
	case status == service.StatusRunning:
		return "running"
	case status == service.StatusStopped:
		return "not running"
	default:
		return "unknown"
	}
}

func resolveRepoDisplayState(repoPath string, state *daemonstate.State, now time.Time) (status, stage, pauseReason, lastSyncedAt, lastLabel string) {
	for i := range state.Repos {
		r := &state.Repos[i]
		if r.Repo != repoPath {
			continue
		}
		if r.IsStale(now) {
			return "unknown", "", "", "", ""
		}
		if !r.LastSyncedAt.IsZero() {
			lastSyncedAt = r.LastSyncedAt.Local().Format(time.RFC3339)
			lastLabel = r.LastSyncedAt.Local().Format("2006-01-02 15:04:05")
		}
		if r.Status == daemonstate.StatusPaused {
			return "paused", r.Stage, reasonForStage(r.Stage), lastSyncedAt, lastLabel
		}
		return "running", "", "", lastSyncedAt, lastLabel
	}
	return "unknown", "", "", "", ""
}

func reasonForStage(stage string) string {
	switch stage {
	case syncer.SyncStageRebase:
		return "rebase conflict"
	case syncer.SyncStageAuthor:
		return "git author not configured"
	case syncer.SyncStageCommit:
		return "commit failed"
	case syncer.SyncStageCompare:
		return "upstream comparison failed"
	case syncer.SyncStageRepoBusy:
		return "git operation in progress"
	case syncer.SyncStageDetachedHead:
		return "HEAD is detached"
	case syncer.SyncStageNoUpstream:
		return "branch has no upstream"
	default:
		return "unknown error"
	}
}
