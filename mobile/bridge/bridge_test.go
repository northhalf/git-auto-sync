package bridge

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testEvents struct {
	mu           sync.Mutex
	alerts       []string
	stateChanges atomic.Int32
}

func (e *testEvents) OnAlert(title string, body string) {
	e.mu.Lock()
	e.alerts = append(e.alerts, title+": "+body)
	e.mu.Unlock()
}

func (e *testEvents) OnStateChanged() {
	e.stateChanges.Add(1)
}

type testCreds struct{}

func (testCreds) GetCredential(string) string { return "" }

// @description    Verifies end-to-end mobile bridge lifecycle: author config, SSH keygen, clone, engine sync, and logs.
//
// @param           t  "test handle used for setup and assertions"
func Test_BridgeLifecycleAndEngine(t *testing.T) {
	tmp := t.TempDir()
	// Keep Init's log-holding app-data outside t.TempDir() on Windows where lumberjack retains an
	// open file handle to git-auto-sync-daemon.log until process exit.
	dataDir, err := os.MkdirTemp("", "git-auto-sync-bridge-test-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataDir) })

	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM"} {
		t.Setenv(k, os.Getenv(k))
	}

	events := &testEvents{}

	// Restore process-global test state when finished.
	t.Cleanup(func() { _ = StopEngine() })

	if err := Initialize(dataDir, events, testCreds{}); err != nil {
		t.Fatalf("Initialize failed: %v", err)
	}

	// Verify SSH keypair generation.
	kpJSON, err := GenerateSSHKeyPair("phone@test")
	if err != nil {
		t.Fatalf("GenerateSSHKeyPair failed: %v", err)
	}
	var kp SSHKeyPairPayload
	if err := json.Unmarshal([]byte(kpJSON), &kp); err != nil {
		t.Fatalf("unmarshal keypair: %v", err)
	}
	if kp.PrivateKeyPEM == "" || kp.PublicKey == "" {
		t.Fatalf("expected non-empty SSH keypair, got %+v", kp)
	}

	// Save global author & settings (verify newline characters are stripped).
	if err := SaveGitAuthor("Mobile\nUser", "mobile@example.com\r\n"); err != nil {
		t.Fatalf("SaveGitAuthor failed: %v", err)
	}
	authorJSON, err := GetGitAuthorJSON()
	if err != nil {
		t.Fatalf("GetGitAuthorJSON failed: %v", err)
	}
	var author GitAuthorPayload
	if err := json.Unmarshal([]byte(authorJSON), &author); err != nil {
		t.Fatal(err)
	}
	if author.Name != "MobileUser" || author.Email != "mobile@example.com" {
		t.Fatalf("got author %+v", author)
	}

	if err := SaveGlobalConfig(30, 5); err != nil {
		t.Fatalf("SaveGlobalConfig failed: %v", err)
	}

	// Create bare remote + local seed + clone via Bridge.CloneRepo.
	remote := filepath.Join(tmp, "remote.git")
	seed := filepath.Join(tmp, "seed")
	mustGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("init bare failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, seed).CombinedOutput(); err != nil {
		t.Fatalf("clone seed failed: %v\n%s", err, out)
	}
	mustGit(seed, "config", "user.email", "seed@example.com")
	mustGit(seed, "config", "user.name", "Seed")
	mustGit(seed, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(seed, "add", "README.md")
	mustGit(seed, "commit", "-m", "init")
	mustGit(seed, "push", "-u", "origin", "main")

	localRepo := filepath.Join(tmp, "obsidian-vault")
	if err := CloneRepo(remote, localRepo, "main"); err != nil {
		t.Fatalf("CloneRepo failed: %v", err)
	}

	// Verify local config read/write.
	if err := SaveRepoLocalConfig(localRepo, 15, 2); err != nil {
		t.Fatalf("SaveRepoLocalConfig failed: %v", err)
	}
	localJSON, err := GetRepoLocalConfigJSON(localRepo)
	if err != nil {
		t.Fatalf("GetRepoLocalConfigJSON failed: %v", err)
	}
	var localCfg RepoLocalConfigPayload
	if err := json.Unmarshal([]byte(localJSON), &localCfg); err != nil {
		t.Fatal(err)
	}
	if localCfg.SyncInterval != 15 || localCfg.Debounce != 2 {
		t.Fatalf("got local config %+v", localCfg)
	}

	// Write a note and start engine -> watcher should sync it automatically and fire OnStateChanged.
	beforeChanges := events.stateChanges.Load()
	if err := os.WriteFile(filepath.Join(localRepo, "daily.md"), []byte("day 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := StartEngine(); err != nil {
		t.Fatalf("StartEngine failed: %v", err)
	}
	if !IsEngineRunning() {
		t.Fatal("IsEngineRunning = false after StartEngine")
	}

	deadline := time.Now().Add(10 * time.Second)
	synced := false
	for time.Now().Before(deadline) {
		dashJSON, err := GetDashboardJSON()
		if err != nil {
			t.Fatal(err)
		}
		var dash DashboardPayload
		if err := json.Unmarshal([]byte(dashJSON), &dash); err != nil {
			t.Fatal(err)
		}
		if len(dash.Repos) == 1 && dash.Repos[0].LastSyncedAt != "" {
			synced = true
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !synced {
		t.Fatal("repository did not complete initial sync in time")
	}
	if events.stateChanges.Load() <= beforeChanges {
		t.Fatalf("expected OnStateChanged callbacks during engine run, before=%d after=%d", beforeChanges, events.stateChanges.Load())
	}

	// Verify logs are readable.
	logsJSON, err := ReadLogsJSON(50)
	if err != nil {
		t.Fatalf("ReadLogsJSON failed: %v", err)
	}
	var logs []string
	if err := json.Unmarshal([]byte(logsJSON), &logs); err != nil {
		t.Fatal(err)
	}

	// Verify manual TriggerSync & SyncAllOnce (running and stopped) & RemoveRepo & StopEngine.
	if err := TriggerSync(localRepo); err != nil {
		t.Fatalf("TriggerSync failed: %v", err)
	}
	if err := SyncAllOnce(); err != nil {
		t.Fatalf("SyncAllOnce while engine running failed: %v", err)
	}
	if err := StopEngine(); err != nil {
		t.Fatalf("StopEngine failed: %v", err)
	}
	if IsEngineRunning() {
		t.Fatal("IsEngineRunning = true after StopEngine")
	}
	stoppedDashJSON, err := GetDashboardJSON()
	if err != nil {
		t.Fatalf("GetDashboardJSON after StopEngine failed: %v", err)
	}
	var stoppedDash DashboardPayload
	if err := json.Unmarshal([]byte(stoppedDashJSON), &stoppedDash); err != nil {
		t.Fatal(err)
	}
	if stoppedDash.EngineRunning || len(stoppedDash.Repos) != 1 || stoppedDash.Repos[0].Status != "stopped" {
		t.Fatalf("expected stopped dashboard state immediately after StopEngine, got %+v", stoppedDash)
	}
	if err := SyncAllOnce(); err != nil {
		t.Fatalf("SyncAllOnce failed: %v", err)
	}
	if err := RemoveRepo(localRepo); err != nil {
		t.Fatalf("RemoveRepo failed: %v", err)
	}
}
