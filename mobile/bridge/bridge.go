// Package bridge exposes a gomobile-compatible API over git-auto-sync's pure-Go engine so
// native mobile hosts (such as Android) can run watchers, trigger syncs, clone repositories, and
// manage credentials and configuration without spawning external git processes.
package bridge

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/northhalf/git-auto-sync/internal/config"
	"github.com/northhalf/git-auto-sync/internal/daemonstate"
	"github.com/northhalf/git-auto-sync/internal/engine"
	"github.com/northhalf/git-auto-sync/internal/logging"
	"github.com/northhalf/git-auto-sync/internal/notification"
	"github.com/northhalf/git-auto-sync/internal/syncer"
	"github.com/northhalf/git-auto-sync/internal/watcher"
	"golang.org/x/crypto/ssh"
)

// EventCallback receives pause/conflict notifications and state refresh hints from the Go engine.
type EventCallback interface {
	OnAlert(title string, body string)
	OnStateChanged()
}

// CredentialCallback returns JSON-encoded syncer.Credentials for remoteURL, or an empty string.
type CredentialCallback interface {
	GetCredential(remoteURL string) string
}

type bridgeCredProvider struct{}

// @description    Resolves remote credentials by invoking the registered mobile CredentialCallback.
//
// @param           remoteURL  "target remote URL requiring authentication"
//
// @return          syncer.Credentials  "decoded credentials from the mobile keystore, or empty when none match"
//
// @return          error               "nil on success, or an error decoding callback JSON"
func (bridgeCredProvider) GetCredentials(remoteURL string) (syncer.Credentials, error) {
	mu.RLock()
	cb := credCB
	mu.RUnlock()
	if cb == nil {
		return syncer.Credentials{}, nil
	}
	raw := strings.TrimSpace(cb.GetCredential(remoteURL))
	if raw == "" {
		return syncer.Credentials{}, nil
	}
	var creds syncer.Credentials
	if err := json.Unmarshal([]byte(raw), &creds); err != nil {
		return syncer.Credentials{}, fmt.Errorf("decode mobile credentials: %w", err)
	}
	return creds, nil
}

// DashboardRepo summarizes one tracked repository for the mobile UI.
type DashboardRepo struct {
	Path         string `json:"path"`
	Name         string `json:"name"`
	Status       string `json:"status"`
	Stage        string `json:"stage,omitempty"`
	LastSyncedAt string `json:"lastSyncedAt,omitempty"`
	Branch       string `json:"branch,omitempty"`
	Remote       string `json:"remote,omitempty"`
}

// DashboardPayload is returned as JSON by GetDashboardJSON.
type DashboardPayload struct {
	EngineRunning      bool            `json:"engineRunning"`
	Repos              []DashboardRepo `json:"repos"`
	GlobalSyncInterval int             `json:"globalSyncInterval"`
	GlobalDebounce     int             `json:"globalDebounce"`
	AuthorName         string          `json:"authorName"`
	AuthorEmail        string          `json:"authorEmail"`
}

// RepoLocalConfigPayload is returned as JSON by GetRepoLocalConfigJSON.
type RepoLocalConfigPayload struct {
	SyncInterval int `json:"syncInterval"`
	Debounce     int `json:"debounce"`
}

// GitAuthorPayload is returned as JSON by GetGitAuthorJSON.
type GitAuthorPayload struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

// SSHKeyPairPayload is returned as JSON by GenerateSSHKeyPair.
type SSHKeyPairPayload struct {
	PrivateKeyPEM string `json:"privateKeyPEM"`
	PublicKey     string `json:"publicKey"`
}

type engineRuntime struct {
	mgr      *engine.Manager
	cancel   context.CancelFunc
	done     chan struct{}
	reloadCh chan struct{}
}

var (
	mu          sync.RWMutex
	dataRoot    string
	knownHosts  string
	initialized bool
	eventCB     EventCallback
	credCB      CredentialCallback
	eng         *engineRuntime
)

// @description    Initializes the mobile Go bridge environment, logger, pure-Go backend, and callbacks.
//
// Initialize points HOME, XDG directories, and GIT_CONFIG_GLOBAL inside dataDir so config.json,
// state.json, logs, .gitconfig, and known_hosts persist inside app-private storage, installs
// NativeBackend and the mobile alert handler, and initializes the daemon logger.
//
// @param           dataDir  "writable application private directory (for example, Android Context.filesDir)"
//
// @param           events   "optional callback for pause alerts and state updates"
//
// @param           creds    "optional callback returning JSON credentials for remote URLs"
//
// @return          error    "nil on success, or an error preparing directories or gitconfig"
func Initialize(dataDir string, events EventCallback, creds CredentialCallback) error {
	if strings.TrimSpace(dataDir) == "" {
		return errors.New("dataDir cannot be empty")
	}
	absDir, err := filepath.Abs(dataDir)
	if err != nil {
		return err
	}

	cfgDir := filepath.Join(absDir, "config")
	localDataDir := filepath.Join(absDir, "data")
	sshDir := filepath.Join(absDir, ".ssh")
	for _, dir := range []string{absDir, cfgDir, localDataDir, sshDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
	}

	globalGitConfig := filepath.Join(absDir, ".gitconfig")
	_ = os.Setenv("HOME", absDir)
	_ = os.Setenv("XDG_CONFIG_HOME", cfgDir)
	_ = os.Setenv("XDG_DATA_HOME", localDataDir)
	_ = os.Setenv("GIT_CONFIG_GLOBAL", globalGitConfig)
	_ = os.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	if runtime.GOOS == "windows" {
		_ = os.Setenv("USERPROFILE", absDir)
		_ = os.Setenv("APPDATA", cfgDir)
		_ = os.Setenv("LOCALAPPDATA", localDataDir)
	}

	mu.Lock()
	dataRoot = absDir
	knownHosts = filepath.Join(sshDir, "known_hosts")
	eventCB = events
	credCB = creds
	initialized = true
	mu.Unlock()

	logging.SetupDaemonLogger(false)

	backend := syncer.NewNativeBackend(bridgeCredProvider{})
	backend.KnownHostsPath = knownHosts
	syncer.SetDefaultBackend(backend)

	notification.SetHandler(func(title, body string) error {
		mu.RLock()
		cb := eventCB
		mu.RUnlock()
		if cb != nil {
			cb.OnAlert(title, body)
		}
		return nil
	})

	return nil
}

// @description    Starts the continuous repository watcher engine inside the mobile process.
//
// StartEngine is idempotent: calling it while the engine is already running returns nil.
//
// @return          error  "nil on success, or an error if Initialize was not called"
func StartEngine() error {
	mu.Lock()
	defer mu.Unlock()
	if !initialized {
		return errors.New("bridge not initialized")
	}
	if eng != nil {
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	mgr := engine.NewManager()
	mgr.SetOnStateChange(notifyStateChanged)
	rt := &engineRuntime{
		mgr:      mgr,
		cancel:   cancel,
		done:     make(chan struct{}),
		reloadCh: make(chan struct{}, 1),
	}
	eng = rt

	go runEngineLoop(ctx, rt)
	return nil
}

// @description    Stops the running repository watcher engine and waits for active watchers to exit.
//
// StopEngine is idempotent and safe to call when the engine is already stopped.
//
// @return          error  "always nil"
func StopEngine() error {
	mu.Lock()
	rt := eng
	eng = nil
	mu.Unlock()

	if rt != nil {
		rt.cancel()
		<-rt.done
		notifyStateChanged()
	}
	return nil
}

// @description    Reports whether the background watcher engine is currently active.
//
// @return          bool  "true when StartEngine is active"
func IsEngineRunning() bool {
	mu.RLock()
	running := eng != nil
	mu.RUnlock()
	return running
}

// @description    Broadcasts a wake or network-restored trigger to all active watchers.
func NotifyWake() {
	watcher.NotifyWake()
}

// @description    Runs a single synchronization pass across all configured repositories.
//
// SyncAllOnce triggers active engine watchers when the continuous engine is running to prevent
// concurrent .git/index and ref writes, and falls back to sequential one-shot AutoSync runs when
// the engine is stopped.
//
// @return          error  "nil when every configured repository succeeded, or joined synchronization errors"
func SyncAllOnce() error {
	if err := ensureInit(); err != nil {
		return err
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}

	mu.RLock()
	rt := eng
	mu.RUnlock()
	if rt != nil {
		rt.mgr.Reconcile(settings.Repos, settings.Envs)
		var errs []error
		for _, repoPath := range settings.Repos {
			if err := rt.mgr.TriggerSync(repoPath); err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(repoPath), err))
			}
		}
		notifyStateChanged()
		return errors.Join(errs...)
	}

	var errs []error
	for _, repoPath := range settings.Repos {
		if err := syncSingleRepo(repoPath, settings.Envs); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(repoPath), err))
		}
	}
	notifyStateChanged()
	return errors.Join(errs...)
}

// @description    Returns the full dashboard state snapshot serialized as JSON.
//
// @return          string  "JSON-encoded DashboardPayload"
//
// @return          error   "nil on success, or an error reading configuration or state"
func GetDashboardJSON() (string, error) {
	if err := ensureInit(); err != nil {
		return "", err
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return "", err
	}
	state, err := daemonstate.ReadState()
	if err != nil {
		return "", err
	}

	statusByRepo := make(map[string]daemonstate.RepoStatus, len(state.Repos))
	for _, st := range state.Repos {
		statusByRepo[st.Repo] = st
	}

	running := IsEngineRunning()
	repos := make([]DashboardRepo, 0, len(settings.Repos))

	for _, repoPath := range settings.Repos {
		item := DashboardRepo{
			Path:   repoPath,
			Name:   filepath.Base(repoPath),
			Status: "stopped",
		}
		if st, ok := statusByRepo[repoPath]; ok {
			if !st.LastSyncedAt.IsZero() {
				item.LastSyncedAt = st.LastSyncedAt.Format(time.RFC3339)
			}
			if st.Status == daemonstate.StatusPaused {
				item.Status = string(daemonstate.StatusPaused)
				item.Stage = st.Stage
			} else if running {
				item.Status = string(st.Status)
				item.Stage = st.Stage
			}
		} else if running {
			item.Status = string(daemonstate.StatusRunning)
		}

		branch, remote := inspectRepoSummary(repoPath)
		item.Branch = branch
		item.Remote = remote
		repos = append(repos, item)
	}

	syncInt := int(config.DefaultSyncInterval / time.Minute)
	if settings.SyncInterval != nil {
		syncInt = *settings.SyncInterval
	}
	deb := int(config.DefaultDebounce / time.Minute)
	if settings.Debounce != nil {
		deb = *settings.Debounce
	}

	authorName, authorEmail := readGlobalAuthor()
	payload := DashboardPayload{
		EngineRunning:      running,
		Repos:              repos,
		GlobalSyncInterval: syncInt,
		GlobalDebounce:     deb,
		AuthorName:         authorName,
		AuthorEmail:        authorEmail,
	}

	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// @description    Validates and adds an existing Git repository directory to configuration.
//
// @param           repoPath  "filesystem path to the Git repository"
//
// @return          error     "nil on success, or a validation or persistence error"
func AddRepo(repoPath string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return err
	}
	abs = filepath.Clean(abs)
	root, err := config.ValidateGitRepo(abs)
	if err != nil {
		return err
	}
	abs = filepath.Clean(root)

	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	if !slices.Contains(settings.Repos, abs) {
		settings.Repos = append(settings.Repos, abs)
		if err := config.WriteGlobalSettings(settings); err != nil {
			return err
		}
	}
	triggerEngineReload()
	notifyStateChanged()
	return nil
}

// @description    Removes a repository from sync configuration without deleting its files on disk.
//
// @param           repoPath  "repository path to untrack"
//
// @return          error     "nil on success, or a persistence error"
func RemoveRepo(repoPath string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	abs, err := filepath.Abs(repoPath)
	if err == nil {
		repoPath = filepath.Clean(abs)
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	filtered := make([]string, 0, len(settings.Repos))
	for _, r := range settings.Repos {
		if r != repoPath {
			filtered = append(filtered, r)
		}
	}
	settings.Repos = filtered
	if err := config.WriteGlobalSettings(settings); err != nil {
		return err
	}
	triggerEngineReload()
	notifyStateChanged()
	return nil
}

// @description    Clones a remote repository purely in Go, smudges Git LFS assets, and tracks it.
//
// @param           remoteURL  "remote Git URL (HTTPS or SSH)"
//
// @param           targetDir  "destination directory path"
//
// @param           branch     "optional branch name, or empty for remote default"
//
// @return          error      "nil on success, or a clone or configuration error"
func CloneRepo(remoteURL, targetDir, branch string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	mu.RLock()
	kh := knownHosts
	mu.RUnlock()

	if err := syncer.CloneRepo(logging.WithRepo(targetDir), remoteURL, targetDir, branch, bridgeCredProvider{}, kh); err != nil {
		return err
	}
	return AddRepo(targetDir)
}

// @description    Requests an immediate synchronization for repoPath.
//
// TriggerSync signals the active watcher when the engine is running, or performs a direct
// one-shot AutoSync when the engine is stopped.
//
// @param           repoPath  "tracked repository path"
//
// @return          error     "nil on success, or a synchronization error"
func TriggerSync(repoPath string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	mu.RLock()
	rt := eng
	mu.RUnlock()

	if rt != nil {
		settings, err := config.ReadGlobalSettings()
		if err != nil {
			return err
		}
		rt.mgr.Reconcile(settings.Repos, settings.Envs)
		if err := rt.mgr.TriggerSync(repoPath); err == nil {
			return nil
		}
	}

	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	err = syncSingleRepo(repoPath, settings.Envs)
	notifyStateChanged()
	return err
}

// @description    Clears a paused repository state and restarts its watcher or runs an immediate sync.
//
// @param           repoPath  "repository path to resume"
//
// @return          error     "nil on success, or a resume/sync error"
func ResumeRepo(repoPath string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}

	mu.RLock()
	rt := eng
	mu.RUnlock()
	if rt != nil {
		if err := rt.mgr.ResumeRepo(repoPath, settings.Envs); err != nil {
			return err
		}
		notifyStateChanged()
		return nil
	}

	err = syncSingleRepo(repoPath, settings.Envs)
	notifyStateChanged()
	return err
}

// @description    Returns per-repository [auto-sync] timing overrides serialized as JSON.
//
// @param           repoPath  "repository path to inspect"
//
// @return          string    "JSON-encoded RepoLocalConfigPayload (0 means inherit global/default)"
//
// @return          error     "nil on success, or a config read error"
func GetRepoLocalConfigJSON(repoPath string) (string, error) {
	if err := ensureInit(); err != nil {
		return "", err
	}
	local, err := config.ReadLocalSettings(repoPath)
	if err != nil {
		return "", err
	}
	payload := RepoLocalConfigPayload{}
	if local.SyncInterval != nil {
		payload.SyncInterval = *local.SyncInterval
	}
	if local.Debounce != nil {
		payload.Debounce = *local.Debounce
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// @description    Updates or clears per-repository [auto-sync] timing overrides and reloads its watcher.
//
// Values <= 0 clear the local override so global or default timings apply.
//
// @param           repoPath      "repository path to configure"
//
// @param           syncInterval  "periodic interval in minutes, or <= 0 to inherit"
//
// @param           debounce      "debounce delay in minutes, or <= 0 to inherit"
//
// @return          error         "nil on success, or a config persistence error"
func SaveRepoLocalConfig(repoPath string, syncInterval int32, debounce int32) error {
	if err := ensureInit(); err != nil {
		return err
	}
	if syncInterval > 0 {
		if err := config.SetLocalSetting(repoPath, "syncInterval", strconv.Itoa(int(syncInterval))); err != nil {
			return err
		}
	} else {
		if err := config.UnsetLocalSetting(repoPath, "syncInterval"); err != nil {
			return err
		}
	}

	if debounce > 0 {
		if err := config.SetLocalSetting(repoPath, "debounce", strconv.Itoa(int(debounce))); err != nil {
			return err
		}
	} else {
		if err := config.UnsetLocalSetting(repoPath, "debounce"); err != nil {
			return err
		}
	}

	mu.RLock()
	rt := eng
	mu.RUnlock()
	if rt != nil {
		if settings, err := config.ReadGlobalSettings(); err == nil {
			_ = rt.mgr.ResumeRepo(repoPath, settings.Envs)
		}
	}
	notifyStateChanged()
	return nil
}

// @description    Updates global syncInterval and debounce settings in config.json and reloads watchers.
//
// Values <= 0 reset the corresponding setting to the built-in default.
//
// @param           syncInterval  "global periodic sync interval in minutes, or <= 0 for default"
//
// @param           debounce      "global debounce delay in minutes, or <= 0 for default"
//
// @return          error         "nil on success, or a config persistence error"
func SaveGlobalConfig(syncInterval int32, debounce int32) error {
	if err := ensureInit(); err != nil {
		return err
	}
	settings, err := config.ReadGlobalSettings()
	if err != nil {
		return err
	}
	if syncInterval > 0 {
		v := int(syncInterval)
		settings.SyncInterval = &v
	} else {
		settings.SyncInterval = nil
	}
	if debounce > 0 {
		v := int(debounce)
		settings.Debounce = &v
	} else {
		settings.Debounce = nil
	}
	if err := config.WriteGlobalSettings(settings); err != nil {
		return err
	}
	triggerEngineReload()
	notifyStateChanged()
	return nil
}

// @description    Returns the global Git author name and email configured inside app storage as JSON.
//
// @return          string  "JSON-encoded GitAuthorPayload"
//
// @return          error   "nil on success, or a JSON encoding error"
func GetGitAuthorJSON() (string, error) {
	if err := ensureInit(); err != nil {
		return "", err
	}
	name, email := readGlobalAuthor()
	data, err := json.Marshal(GitAuthorPayload{Name: name, Email: email})
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// @description    Strips CR/LF characters so single-line Git config values cannot inject extra directives.
//
// @param           s       "raw user input"
//
// @return          string  "trimmed single-line string"
func sanitizeGitConfigLineValue(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	s = strings.ReplaceAll(s, "\n", "")
	return strings.TrimSpace(s)
}

// @description    Persists the global Git author name and email to the mobile .gitconfig file.
//
// @param           name   "Git commit author/committer display name"
//
// @param           email  "Git commit author/committer email address"
//
// @return          error  "nil on success, or an error writing .gitconfig"
func SaveGitAuthor(name, email string) error {
	if err := ensureInit(); err != nil {
		return err
	}
	mu.RLock()
	root := dataRoot
	mu.RUnlock()

	content := fmt.Sprintf("[user]\n\tname = %s\n\temail = %s\n", sanitizeGitConfigLineValue(name), sanitizeGitConfigLineValue(email))
	if err := os.WriteFile(filepath.Join(root, ".gitconfig"), []byte(content), 0o600); err != nil {
		return err
	}
	notifyStateChanged()
	return nil
}

// @description    Generates a new Ed25519 SSH keypair formatted as OpenSSH PEM and authorized_keys text.
//
// @param           comment  "optional key comment appended to the public key"
//
// @return          string   "JSON-encoded SSHKeyPairPayload containing privateKeyPEM and publicKey"
//
// @return          error    "nil on success, or a key generation or encoding error"
func GenerateSSHKeyPair(comment string) (string, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	pemBlock, err := ssh.MarshalPrivateKey(priv, comment)
	if err != nil {
		return "", err
	}
	sshPub, err := ssh.NewPublicKey(pub)
	if err != nil {
		return "", err
	}
	pubText := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPub)))
	if strings.TrimSpace(comment) != "" {
		pubText += " " + strings.TrimSpace(comment)
	}

	payload := SSHKeyPairPayload{
		PrivateKeyPEM: string(pem.EncodeToMemory(pemBlock)),
		PublicKey:     pubText,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// @description    Reads trailing lines from the daemon rotating log file as a JSON string array.
//
// @param           maxLines  "maximum trailing lines to return"
//
// @return          string    "JSON array of log lines"
//
// @return          error     "nil on success, or an error reading or encoding logs"
func ReadLogsJSON(maxLines int32) (string, error) {
	if err := ensureInit(); err != nil {
		return "", err
	}
	lines, err := logging.ReadRecentLogs(logging.DaemonLogPath(), int(maxLines))
	if err != nil {
		return "", err
	}
	data, err := json.Marshal(lines)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// @description    Runs the continuous engine loop, polling config changes and refreshing heartbeats.
//
// @param           ctx  "engine lifecycle context"
//
// @param           rt   "runtime handles for manager, done signaling, and reload triggers"
func runEngineLoop(ctx context.Context, rt *engineRuntime) {
	defer close(rt.done)
	defer rt.mgr.StopAll()

	logger := slog.Default()
	var lastFingerprint string
	var lastEnvs []string
	var lastMod time.Time

	applyConfig := func(forceRestart bool) {
		settings, err := config.ReadGlobalSettings()
		if err != nil {
			logger.Error("mobile engine read config failed", "error", err)
			return
		}
		if mod, modErr := config.GlobalSettingsModTime(); modErr == nil {
			lastMod = mod
		}
		fp := config.SyncSettingsFingerprint(settings)
		if forceRestart || (lastFingerprint != "" && (fp != lastFingerprint || !slices.Equal(lastEnvs, settings.Envs))) {
			rt.mgr.RestartAll()
		}
		lastFingerprint = fp
		lastEnvs = append([]string(nil), settings.Envs...)
		rt.mgr.Reconcile(settings.Repos, settings.Envs)
		rt.mgr.Heartbeat()
		notifyStateChanged()
	}

	applyConfig(false)

	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-rt.reloadCh:
			applyConfig(false)
		case <-ticker.C:
			rt.mgr.Heartbeat()
			mod, err := config.GlobalSettingsModTime()
			if err == nil && !mod.Equal(lastMod) {
				applyConfig(false)
			}
		}
	}
}

// @description    Signals the active watcher engine to reload configuration immediately.
func triggerEngineReload() {
	mu.RLock()
	rt := eng
	mu.RUnlock()
	if rt == nil {
		return
	}
	select {
	case rt.reloadCh <- struct{}{}:
	default:
	}
}

// @description    Notifies the registered mobile EventCallback that repository or engine state changed.
func notifyStateChanged() {
	mu.RLock()
	cb := eventCB
	mu.RUnlock()
	if cb != nil {
		cb.OnStateChanged()
	}
}

// @description    Verifies Initialize has been called prior to invoking bridge operations.
//
// @return          error  "nil when initialized, or an initialization error"
func ensureInit() error {
	mu.RLock()
	ok := initialized
	mu.RUnlock()
	if !ok {
		return errors.New("bridge.Initialize must be called first")
	}
	return nil
}

// @description    Synchronizes a single repository once and updates its LastSyncedAt timestamp on success.
//
// @param           repoPath  "repository root path"
//
// @param           envs      "global environment entries"
//
// @return          error     "nil on success, or a configuration/sync error"
func syncSingleRepo(repoPath string, envs []string) error {
	cfg, err := config.NewRepoConfig(repoPath)
	if err != nil {
		return err
	}
	cfg.Env = append(cfg.Env, envs...)
	logger := logging.WithRepo(repoPath)
	if err := syncer.AutoSync(logger, cfg); err != nil {
		return err
	}
	_ = daemonstate.RecordSyncSuccess(repoPath)
	return nil
}

// @description    Reads the current branch and remote name for UI display without shelling out to git.
//
// @param           repoPath  "repository root path"
//
// @return          branch    string  "checked-out branch name, or empty on failure"
//
// @return          remote    string  "tracking remote name or primary origin URL"
func inspectRepoSummary(repoPath string) (branch string, remote string) {
	repo, err := git.PlainOpenWithOptions(repoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return "", ""
	}
	head, err := repo.Reference(plumbing.HEAD, false)
	if err == nil && head.Type() == plumbing.SymbolicReference {
		branch = head.Target().Short()
		if cfg, err := repo.Config(); err == nil {
			if bCfg := cfg.Branches[branch]; bCfg != nil {
				remote = bCfg.Remote
			}
		}
	}
	return branch, remote
}

// @description    Reads user.name and user.email from the bridge's .gitconfig file.
//
// @return          name   string  "configured author name"
//
// @return          email  string  "configured author email"
func readGlobalAuthor() (name string, email string) {
	mu.RLock()
	root := dataRoot
	mu.RUnlock()
	if root == "" {
		return "", ""
	}
	raw, err := os.ReadFile(filepath.Join(root, ".gitconfig"))
	if err != nil {
		return "", ""
	}
	inUser := false
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inUser = strings.EqualFold(trimmed, "[user]")
			continue
		}
		if !inUser {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "name":
			name = strings.TrimSpace(v)
		case "email":
			email = strings.TrimSpace(v)
		}
	}
	return name, email
}
