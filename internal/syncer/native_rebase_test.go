package syncer

import (
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Verifies nativeRebase succeeds across all baseline rebase fixture scenarios and passes git fsck.
//
// @param           t  "test handle used for fixture setup and Git assertions"
func Test_NativeRebaseFixtures(t *testing.T) {
	t.Run("nothing", func(t *testing.T) {
		repoConfig := PrepareMultiFixtures(t, "rebase_nothing", []string{"rebase_parent"})
		if err := nativeRebase(slog.Default(), repoConfig); err != nil {
			t.Fatalf("nativeRebase failed: %v", err)
		}
		assertGitFsckClean(t, repoConfig.RepoPath)
		assertHeadHash(t, repoConfig.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57")
	})

	t.Run("local_commits", func(t *testing.T) {
		repoConfig := PrepareMultiFixtures(t, "rebase_local_commits", []string{"rebase_parent"})
		if err := nativeRebase(slog.Default(), repoConfig); err != nil {
			t.Fatalf("nativeRebase failed: %v", err)
		}
		assertGitFsckClean(t, repoConfig.RepoPath)
		assertHeadHash(t, repoConfig.RepoPath, "7fc438e0c9cc4f58178a1efe8521e52f0f8ee688")
	})

	t.Run("remote_commits_fast_forward", func(t *testing.T) {
		repoConfig := PrepareMultiFixtures(t, "rebase_remote_commits", []string{"rebase_parent"})
		if err := nativeRebase(slog.Default(), repoConfig); err != nil {
			t.Fatalf("nativeRebase failed: %v", err)
		}
		assertGitFsckClean(t, repoConfig.RepoPath)
		assertHeadHash(t, repoConfig.RepoPath, "ccda8f2e691aa416791a10afc74ccdbd1cb419fe")
	})

	t.Run("both_commits_diverged_no_conflict", func(t *testing.T) {
		repoConfig := PrepareMultiFixtures(t, "rebase_both_commits", []string{"rebase_parent"})
		if err := nativeRebase(slog.Default(), repoConfig); err != nil {
			t.Fatalf("nativeRebase failed: %v", err)
		}
		assertGitFsckClean(t, repoConfig.RepoPath)

		r, err := git.PlainOpen(repoConfig.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		head, err := r.Head()
		if err != nil {
			t.Fatal(err)
		}
		for _, old := range []string{
			"ccda8f2e691aa416791a10afc74ccdbd1cb419fe",
			"5779561afa9d074ae8d20974861c54757429aca9",
			"7fc438e0c9cc4f58178a1efe8521e52f0f8ee688",
		} {
			if head.Hash() == plumbing.NewHash(old) {
				t.Fatalf("HEAD stayed at pre-rebase commit %s", old)
			}
		}

		// Worktree status should be completely clean against the new HEAD and index.
		statusOut, err := exec.Command("git", "-C", repoConfig.RepoPath, "status", "--porcelain").Output()
		if err != nil {
			t.Fatal(err)
		}
		if strings.TrimSpace(string(statusOut)) != "" {
			t.Fatalf("worktree dirty after nativeRebase:\n%s", statusOut)
		}
	})

	t.Run("both_commits_conflict_aborts_cleanly", func(t *testing.T) {
		repoConfig := PrepareMultiFixtures(t, "rebase_both_commits_conflict", []string{"rebase_parent"})
		r, err := git.PlainOpen(repoConfig.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		origHead, err := r.Head()
		if err != nil {
			t.Fatal(err)
		}

		err = nativeRebase(slog.Default(), repoConfig)
		if err != errRebaseFailed {
			t.Fatalf("got %v, want errRebaseFailed", err)
		}
		newHead, err := r.Head()
		if err != nil {
			t.Fatal(err)
		}
		if newHead.Hash() != origHead.Hash() {
			t.Fatalf("HEAD mutated on conflict: got %s, want %s", newHead.Hash(), origHead.Hash())
		}
		assertGitFsckClean(t, repoConfig.RepoPath)
	})
}

// @description    Verifies 3-way same-file non-overlapping hunk merges succeed and overlapping edits abort without mutating HEAD.
//
// @param           t  "test handle used for repository setup and assertions"
func Test_NativeRebaseThreeWaySameFile(t *testing.T) {
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	repoA := filepath.Join(tmp, "repoA")
	repoB := filepath.Join(tmp, "repoB")

	mustGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, repoA).CombinedOutput(); err != nil {
		t.Fatalf("git clone failed: %v\n%s", err, out)
	}
	mustGit(repoA, "config", "user.email", "test@example.com")
	mustGit(repoA, "config", "user.name", "Test User")
	mustGit(repoA, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoA, "notes.txt"), []byte("line 1\nline 2\nline 3\nline 4\nline 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(repoA, "add", "notes.txt")
	mustGit(repoA, "commit", "-m", "base")
	mustGit(repoA, "push", "-u", "origin", "main")

	if out, err := exec.Command("git", "clone", "-b", "main", remote, repoB).CombinedOutput(); err != nil {
		t.Fatalf("git clone repoB failed: %v\n%s", err, out)
	}
	mustGit(repoB, "config", "user.email", "test@example.com")
	mustGit(repoB, "config", "user.name", "Test User")

	// repoA edits top line and pushes.
	if err := os.WriteFile(filepath.Join(repoA, "notes.txt"), []byte("line 1 - remote\nline 2\nline 3\nline 4\nline 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(repoA, "add", "notes.txt")
	mustGit(repoA, "commit", "-m", "edit line 1")
	mustGit(repoA, "push")

	// repoB edits bottom line locally, fetches origin/main, and rebases purely in Go.
	if err := os.WriteFile(filepath.Join(repoB, "notes.txt"), []byte("line 1\nline 2\nline 3\nline 4\nline 5 - local\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(repoB, "add", "notes.txt")
	mustGit(repoB, "commit", "-m", "edit line 5")
	mustGit(repoB, "fetch", "origin", "main")

	if err := nativeRebase(slog.Default(), config.RepoConfig{RepoPath: repoB}); err != nil {
		t.Fatalf("nativeRebase on non-overlapping edits failed: %v", err)
	}

	gotBytes, err := os.ReadFile(filepath.Join(repoB, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	want := "line 1 - remote\nline 2\nline 3\nline 4\nline 5 - local\n"
	if string(gotBytes) != want {
		t.Fatalf("merged notes.txt = %q, want %q", string(gotBytes), want)
	}
	assertGitFsckClean(t, repoB)

	// Now push an edit to line 5 on repoA too -> repoB rebase should detect overlap conflict and preserve HEAD.
	if err := os.WriteFile(filepath.Join(repoA, "notes.txt"), []byte("line 1 - remote\nline 2\nline 3\nline 4\nline 5 - remote override\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(repoA, "add", "notes.txt")
	mustGit(repoA, "commit", "-m", "edit line 5 remote")
	mustGit(repoA, "push")

	mustGit(repoB, "fetch", "origin", "main")
	if err := nativeRebase(slog.Default(), config.RepoConfig{RepoPath: repoB}); err != errRebaseFailed {
		t.Fatalf("expected errRebaseFailed on conflicting edit, got %v", err)
	}
	// repoB's working tree must stay intact at its pre-rebase local content.
	afterAbort, err := os.ReadFile(filepath.Join(repoB, "notes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(afterAbort) != want {
		t.Fatalf("notes.txt mutated on failed rebase: got %q, want %q", string(afterAbort), want)
	}
}

// @description    Verifies nativeRebase smudges locally cached LFS objects on fast-forward updates.
//
// @param           t  "test handle used for setup and assertions"
func Test_NativeRebaseFastForwardSmudgesLFS(t *testing.T) {
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	repo := filepath.Join(tmp, "repo")
	upstreamClone := filepath.Join(tmp, "upstream")

	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, upstreamClone).CombinedOutput(); err != nil {
		t.Fatalf("git clone failed: %v\n%s", err, out)
	}
	mustGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	mustGit(upstreamClone, "config", "user.email", "test@example.com")
	mustGit(upstreamClone, "config", "user.name", "Test User")
	mustGit(upstreamClone, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(upstreamClone, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(upstreamClone, "add", ".gitattributes")
	mustGit(upstreamClone, "commit", "-m", "init lfs")
	mustGit(upstreamClone, "push", "-u", "origin", "main")

	if out, err := exec.Command("git", "clone", "-b", "main", remote, repo).CombinedOutput(); err != nil {
		t.Fatalf("git clone repo failed: %v\n%s", err, out)
	}

	// Upstream commits an LFS binary and pushes it using NativeBackend (with local LFS storage).
	binaryData := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3, 4}
	if err := os.WriteFile(filepath.Join(upstreamClone, "pic.bin"), binaryData, 0o644); err != nil {
		t.Fatal(err)
	}
	upCfg := config.RepoConfig{RepoPath: upstreamClone}
	nb := NewNativeBackend(nil)
	mustGit(upstreamClone, "config", "user.email", "test@example.com")
	mustGit(upstreamClone, "config", "user.name", "Test User")
	if err := nb.Commit(slog.Default(), upCfg); err != nil {
		t.Fatalf("upstream Commit failed: %v", err)
	}
	if err := nb.Push(slog.Default(), upCfg); err != nil {
		t.Fatalf("upstream Push failed: %v", err)
	}

	// Repo fetches and rebases purely in Go -> pic.bin should be smudged in worktree.
	cfg := config.RepoConfig{RepoPath: repo}
	if err := nb.Fetch(slog.Default(), cfg); err != nil {
		t.Fatalf("repo Fetch failed: %v", err)
	}
	if err := nb.Rebase(slog.Default(), cfg); err != nil {
		t.Fatalf("repo Rebase failed: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(repo, "pic.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(binaryData) {
		t.Fatalf("smudged pic.bin mismatch: got %x, want %x", got, binaryData)
	}
}

// @description    Asserts HEAD equals the expected commit hash.
//
// @param           t         "test handle"
//
// @param           repoPath  "repository root path"
//
// @param           want      "expected SHA-1 hex string"
func assertHeadHash(t *testing.T, repoPath, want string) {
	t.Helper()
	r, err := git.PlainOpen(repoPath)
	if err != nil {
		t.Fatal(err)
	}
	head, err := r.Head()
	if err != nil {
		t.Fatal(err)
	}
	if head.Hash() != plumbing.NewHash(want) {
		t.Fatalf("HEAD = %s, want %s", head.Hash(), want)
	}
}

// @description    Runs git fsck --strict on repoPath to confirm object and tree integrity.
//
// @param           t         "test handle"
//
// @param           repoPath  "repository root path"
func assertGitFsckClean(t *testing.T, repoPath string) {
	t.Helper()
	// Remove placeholder .gitignore files inside fixture refs/ directories before strict fsck.
	_ = os.Remove(filepath.Join(repoPath, ".git", "refs", "heads", ".gitignore"))
	_ = os.Remove(filepath.Join(repoPath, ".git", "refs", "tags", ".gitignore"))
	cmd := exec.Command("git", "-C", repoPath, "fsck", "--strict")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git fsck failed: %v\n%s", err, out)
	}
}

// @description    Verifies merge3Text safely flags conflict when edit distance exceeds maxDiffEditDistance.
//
// @param           t  "test handle used for assertions"
func Test_Merge3TextCapsLargeEditDistance(t *testing.T) {
	var baseBuf, oursBuf, theirsBuf strings.Builder
	for i := 0; i < 2500; i++ {
		fmt.Fprintf(&baseBuf, "base-%d\n", i)
		fmt.Fprintf(&oursBuf, "ours-%d\n", i)
		fmt.Fprintf(&theirsBuf, "theirs-%d\n", i)
	}
	merged, conflict := merge3Text([]byte(baseBuf.String()), []byte(oursBuf.String()), []byte(theirsBuf.String()))
	if !conflict {
		t.Fatalf("expected conflict=true for >maxDiffEditDistance input, got merged len=%d", len(merged))
	}
}

// @description    Verifies nativeRebase leaves HEAD and index intact when applying worktree changes fails.
//
// @param           t  "test handle used to create a blocked worktree target and assert rollback"
func Test_NativeRebase_PreservesHeadOnWorktreeApplyFailure(t *testing.T) {
	base := t.TempDir()
	remote := filepath.Join(base, "remote.git")
	upstreamClone := filepath.Join(base, "upstream")
	repo := filepath.Join(base, "repo")

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}

	if out, err := exec.Command("git", "init", "--bare", remote).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, upstreamClone).CombinedOutput(); err != nil {
		t.Fatalf("git clone upstream failed: %v\n%s", err, out)
	}
	runGit(upstreamClone, "config", "user.email", "test@example.com")
	runGit(upstreamClone, "config", "user.name", "Test User")
	runGit(upstreamClone, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(upstreamClone, "init.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(upstreamClone, "add", "init.txt")
	runGit(upstreamClone, "commit", "-m", "initial")
	runGit(upstreamClone, "push", "-u", "origin", "main")

	if out, err := exec.Command("git", "clone", "-b", "main", remote, repo).CombinedOutput(); err != nil {
		t.Fatalf("git clone repo failed: %v\n%s", err, out)
	}

	r, err := git.PlainOpen(repo)
	if err != nil {
		t.Fatal(err)
	}
	oldHead, err := r.Head()
	if err != nil {
		t.Fatal(err)
	}
	oldHeadHash := oldHead.Hash()

	// Advance upstream with a new file at blocked/file.txt.
	if err := os.MkdirAll(filepath.Join(upstreamClone, "blocked"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(upstreamClone, "blocked", "file.txt"), []byte("remote\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(upstreamClone, "add", "blocked/file.txt")
	runGit(upstreamClone, "commit", "-m", "add blocked/file.txt")
	runGit(upstreamClone, "push", "origin", "main")

	// Obstruct blocked/file.txt with a non-empty directory in the local worktree.
	obstructingDir := filepath.Join(repo, "blocked", "file.txt")
	if err := os.MkdirAll(obstructingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(obstructingDir, "keep"), []byte("stay"), 0o644); err != nil {
		t.Fatal(err)
	}

	nb := NewNativeBackend(nil)
	cfg := config.RepoConfig{RepoPath: repo}
	if err := nb.Fetch(slog.Default(), cfg); err != nil {
		t.Fatalf("Fetch failed: %v", err)
	}
	if err := nb.Rebase(slog.Default(), cfg); err == nil {
		t.Fatal("expected nativeRebase to fail when blocked/file.txt is a non-empty directory")
	}

	rAfter, err := git.PlainOpen(repo)
	if err != nil {
		t.Fatal(err)
	}
	headAfter, err := rAfter.Head()
	if err != nil {
		t.Fatal(err)
	}
	if headAfter.Hash() != oldHeadHash {
		t.Fatalf("HEAD advanced despite worktree failure: got %s, want %s", headAfter.Hash(), oldHeadHash)
	}

	idxAfter, err := rAfter.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range idxAfter.Entries {
		if entry.Name == "blocked/file.txt" {
			t.Fatal("expected blocked/file.txt not to be written to index on failure")
		}
	}
}
