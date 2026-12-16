package syncer

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Verifies push targets the configured upstream branch when local branch names differ.
//
// Test_PushDifferentUpstreamBranch creates a bare remote with branch "main", checks out a local
// branch "dev" tracking origin/main, commits a change, pushes via push(), and verifies origin/main
// advances to match HEAD.
//
// @param           t  "test handle used for repository setup and assertions"
func Test_PushDifferentUpstreamBranch(t *testing.T) {
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	local := filepath.Join(tmp, "local")

	mustGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	mustGit("init", "--bare", remote)
	mustGit("clone", remote, local)
	mustGit("-C", local, "config", "user.email", "test@example.com")
	mustGit("-C", local, "config", "user.name", "Test User")
	mustGit("-C", local, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(local, "init.txt"), []byte("init\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("-C", local, "add", "init.txt")
	mustGit("-C", local, "commit", "-m", "init")
	mustGit("-C", local, "push", "-u", "origin", "main")

	mustGit("-C", local, "checkout", "-b", "dev", "--track", "origin/main")
	if err := os.WriteFile(filepath.Join(local, "dev.txt"), []byte("dev\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("-C", local, "add", "dev.txt")
	mustGit("-C", local, "commit", "-m", "dev change")

	if err := push(slog.Default(), config.RepoConfig{RepoPath: local}); err != nil {
		t.Fatalf("push returned error: %v", err)
	}

	localHead := mustGit("-C", local, "rev-parse", "HEAD")
	remoteMain := mustGit("-C", remote, "rev-parse", "refs/heads/main")
	if localHead != remoteMain {
		t.Fatalf("remote refs/heads/main = %s, want %s", remoteMain, localHead)
	}
}

// @description    Verifies push skips branches tracking a local branch (remote ".").
//
// Test_PushSkipsLocalUpstream configures a branch whose upstream remote is "." and confirms push
// completes as a no-op without calling git push.
//
// @param           t  "test handle used for repository setup and assertions"
func Test_PushSkipsLocalUpstream(t *testing.T) {
	tmp := t.TempDir()
	local := filepath.Join(tmp, "local")

	mustGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	mustGit("init", local)
	mustGit("-C", local, "config", "user.email", "test@example.com")
	mustGit("-C", local, "config", "user.name", "Test User")
	mustGit("-C", local, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(local, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("-C", local, "add", "a.txt")
	mustGit("-C", local, "commit", "-m", "main")
	mustGit("-C", local, "checkout", "-b", "topic")
	mustGit("-C", local, "config", "branch.topic.remote", ".")
	mustGit("-C", local, "config", "branch.topic.merge", "refs/heads/main")

	if err := push(slog.Default(), config.RepoConfig{RepoPath: local}); err != nil {
		t.Fatalf("push returned error: %v", err)
	}
}
