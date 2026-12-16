package main

import (
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/kardianos/service"
	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/engine"
	"github.com/northhalf/git-auto-sync/internal/ipc"
)

const (
	configPollInterval = time.Minute
	daemonStopTimeout  = 10 * time.Second
)

// Daemon manages the lifecycle of repository watchers and the local IPC control server under the
// platform service host.
type Daemon struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
}

// daemonIPCHandler bridges local IPC control requests to the running engine manager and reload
// notification channel.
type daemonIPCHandler struct {
	mgr      *engine.Manager
	reloadCh chan struct{}

	mu    sync.RWMutex
	envs  []string
	repos []string
}

func (h *daemonIPCHandler) update(repos, envs []string) {
	h.mu.Lock()
	h.repos = slices.Clone(repos)
	h.envs = slices.Clone(envs)
	h.mu.Unlock()
}

func (h *daemonIPCHandler) TriggerSync(repo string) error {
	return h.mgr.TriggerSync(repo)
}

func (h *daemonIPCHandler) ResumeRepo(repo string) error {
	h.mu.RLock()
	tracked := slices.Contains(h.repos, repo)
	envs := slices.Clone(h.envs)
	h.mu.RUnlock()

	if !tracked {
		return engine.ErrRepoNotTracked
	}
	return h.mgr.ResumeRepo(repo, envs)
}

func (h *daemonIPCHandler) Reload() {
	select {
	case h.reloadCh <- struct{}{}:
	default:
	}
}

// @description    Starts repository watchers.
//
// Start launches the daemon's repository watchers in a goroutine bound to a cancellable context and
// returns immediately as required by the service interface.
//
// @param           s      "service instance requesting the daemon start"
//
// @return          error  "always nil after scheduling the daemon goroutine"
func (d *Daemon) Start(s service.Service) error {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	d.mu.Lock()
	d.cancel = cancel
	d.done = done
	d.mu.Unlock()

	go func() {
		defer close(done)
		d.run(ctx)
	}()
	return nil
}

// @description    Runs and reconciles repository watchers against the daemon configuration.
//
// run reads the daemon configuration, starts the local IPC server and repository watchers, then
// reacts immediately to IPC reload requests or periodically polls config.json until ctx is
// canceled. When synchronization settings or environment entries change, watchers are restarted.
// On cancellation, it shuts down the IPC server and waits for active watchers via StopAll.
//
// @param           ctx  "context whose cancellation triggers graceful watcher shutdown"
func (d *Daemon) run(ctx context.Context) {
	slog.Info("start daemon service")
	mgr := engine.NewManager()

	daemonConfig, err := config.ReadGlobalSettings()
	if err != nil {
		panic(err)
	}
	lastMod, err := config.GlobalSettingsModTime()
	if err != nil {
		panic(err)
	}
	lastSettings := daemonConfig

	reloadCh := make(chan struct{}, 1)
	ipcHandler := &daemonIPCHandler{
		mgr:      mgr,
		reloadCh: reloadCh,
	}
	ipcHandler.update(daemonConfig.Repos, daemonConfig.Envs)
	mgr.Reconcile(daemonConfig.Repos, daemonConfig.Envs)

	var ipcSrv *ipc.Server
	if addr, addrErr := ipc.DefaultAddress(); addrErr != nil {
		slog.Warn("resolve daemon IPC address failed", "error", addrErr)
	} else {
		srv := ipc.NewServer(ipcHandler)
		if startErr := srv.Start(addr); startErr != nil {
			slog.Warn("start daemon IPC server failed", "address", addr, "error", startErr)
		} else {
			ipcSrv = srv
			slog.Info("daemon IPC server listening", "address", addr)
		}
	}

	syncConfigIfChanged := func(force bool) {
		mod, mtimeErr := config.GlobalSettingsModTime()
		if mtimeErr != nil {
			slog.Error("read daemon config mtime failed", "error", mtimeErr)
			return
		}
		if force || !mod.Equal(lastMod) {
			lastMod = mod
			cur, readErr := config.ReadGlobalSettings()
			if readErr != nil {
				slog.Error("read daemon config failed", "error", readErr)
				return
			}
			settingsChanged := config.SyncSettingsFingerprint(lastSettings) != config.SyncSettingsFingerprint(cur)
			envsChanged := !envsEqual(lastSettings.Envs, cur.Envs)
			if settingsChanged || envsChanged {
				slog.Info("global settings changed, restarting watchers")
				mgr.RestartAll()
			}
			lastSettings = cur
			daemonConfig = cur
			ipcHandler.update(daemonConfig.Repos, daemonConfig.Envs)
		}
		mgr.Reconcile(daemonConfig.Repos, daemonConfig.Envs)
	}

	ticker := time.NewTicker(configPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			slog.Info("stopping daemon service")
			if ipcSrv != nil {
				shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				_ = ipcSrv.Close(shutCtx)
				cancel()
			}
			mgr.StopAll()
			return
		case <-reloadCh:
			syncConfigIfChanged(true)
			mgr.Heartbeat()
		case <-ticker.C:
			syncConfigIfChanged(false)
			mgr.Heartbeat()
		}
	}
}

// @description    Gracefully stops all running watchers on daemon shutdown.
//
// Stop cancels the daemon loop context and waits up to daemonStopTimeout for all active watchers to
// finish any in-flight Git work so the service manager does not terminate mid-commit or rebase.
//
// @param           s      "service instance requesting the daemon stop"
//
// @return          error  "always nil"
func (d *Daemon) Stop(s service.Service) error {
	d.mu.Lock()
	cancel := d.cancel
	done := d.done
	d.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		select {
		case <-done:
		case <-time.After(daemonStopTimeout):
			slog.Warn("timed out waiting for daemon watchers to stop")
		}
	}
	return nil
}

// @description    Compares two environment slices regardless of entry ordering.
//
// envsEqual returns true when a and b contain the same key=value entries, ignoring slice order so
// hot reload only triggers when environment variables actually change.
//
// @param           a     "first environment slice"
//
// @param           b     "second environment slice"
//
// @return          bool  "true when both slices hold identical entries"
func envsEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	sa := slices.Clone(a)
	sb := slices.Clone(b)
	slices.Sort(sa)
	slices.Sort(sb)
	return slices.Equal(sa, sb)
}
