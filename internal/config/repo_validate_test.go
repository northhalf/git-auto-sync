package config

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5"
)

// @description    Verifies repository validation across valid, nested, non-repo, and linked worktrees.
//
// @param           t  "test handle used for temporary repositories and assertions"
func Test_ValidateGitRepo(t *testing.T) {
	repoPath := t.TempDir()
	if _, err := git.PlainInit(repoPath, false); err != nil {
		t.Fatalf("PlainInit failed: %v", err)
	}

	// Root directory returns itself.
	resolvedRepoPath, err := filepath.EvalSymlinks(repoPath)
	if err != nil {
		t.Fatal(err)
	}
	root, err := ValidateGitRepo(repoPath)
	if err != nil {
		t.Fatalf("ValidateGitRepo(root) returned error: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(root), filepath.Clean(resolvedRepoPath)) {
		t.Fatalf("ValidateGitRepo(root) = %q, want %q", root, resolvedRepoPath)
	}

	// Subdirectory resolves upward to the repository root.
	subDir := filepath.Join(repoPath, "notes", "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	root, err = ValidateGitRepo(subDir)
	if err != nil {
		t.Fatalf("ValidateGitRepo(subDir) returned error: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(root), filepath.Clean(resolvedRepoPath)) {
		t.Fatalf("ValidateGitRepo(subDir) = %q, want %q", root, resolvedRepoPath)
	}

	// Non-repository directory is rejected.
	notRepo := t.TempDir()
	if _, err := ValidateGitRepo(notRepo); !errors.Is(err, ErrRepoPathInvalid) {
		t.Fatalf("ValidateGitRepo(non-repo) error = %v, want %v", err, ErrRepoPathInvalid)
	}

	// Linked worktree (.git file rather than directory) is rejected.
	if out, err := exec.Command("git", "-C", repoPath, "commit", "--allow-empty", "-m", "init").CombinedOutput(); err != nil {
		t.Fatalf("git commit failed: %v\n%s", err, out)
	}
	linked := filepath.Join(t.TempDir(), "linked")
	if out, err := exec.Command("git", "-C", repoPath, "worktree", "add", "--detach", linked).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add failed: %v\n%s", err, out)
	}
	if _, err := ValidateGitRepo(linked); !errors.Is(err, ErrRepoPathInvalid) {
		t.Fatalf("ValidateGitRepo(linked) error = %v, want %v", err, ErrRepoPathInvalid)
	}
}
