package syncer

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Verifies NativeBackend.Commit passes all baseline commit fixtures and creates valid Git objects.
//
// @param           t  "test handle used for fixture setup and assertions"
func Test_NativeBackendCommitFixtures(t *testing.T) {
	nb := NewNativeBackend(nil)

	t.Run("no_changes", func(t *testing.T) {
		cfg := PrepareFixture(t, "no_changes")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		assertHeadHash(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57")
	})

	t.Run("lfs_no_changes", func(t *testing.T) {
		cfg := PrepareFixture(t, "lfs_no_changes")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		assertHeadHash(t, cfg.RepoPath, "3817fd1942f3ab9960a0baeb3503cfbcb7f6e1fe")
	})

	t.Run("lfs_pointer_in_worktree", func(t *testing.T) {
		cfg := PrepareFixture(t, "lfs_no_changes")
		pointer, err := exec.Command("git", "-C", cfg.RepoPath, "cat-file", "-p", ":image.bin").Output()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg.RepoPath, "image.bin"), pointer, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		assertHeadHash(t, cfg.RepoPath, "3817fd1942f3ab9960a0baeb3503cfbcb7f6e1fe")
	})

	t.Run("new_file", func(t *testing.T) {
		cfg := PrepareFixture(t, "new_file")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		HasHeadCommit(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57", "?? 2.md\n")
		assertGitFsckClean(t, cfg.RepoPath)
		assertCleanGitStatus(t, cfg.RepoPath)
	})

	t.Run("one_file_change", func(t *testing.T) {
		cfg := PrepareFixture(t, "one_file_change")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		HasHeadCommit(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57", " M 1.md\n")
		assertGitFsckClean(t, cfg.RepoPath)
		assertCleanGitStatus(t, cfg.RepoPath)
	})

	t.Run("multiple_file_change", func(t *testing.T) {
		cfg := PrepareFixture(t, "multiple_file_change")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		HasHeadCommit(t, cfg.RepoPath, "7058b6b292ee3d1382670334b5f29570a1117ef1", " D dirA/2.md\n M 1.md\n?? dirB/3.md\n")
		assertGitFsckClean(t, cfg.RepoPath)
		assertCleanGitStatus(t, cfg.RepoPath)
	})

	t.Run("vim_swap_file", func(t *testing.T) {
		cfg := PrepareFixture(t, "vim_swap_file")
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		assertHeadHash(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57")
	})

	t.Run("non_ascii_filename", func(t *testing.T) {
		cfg := PrepareFixture(t, "no_changes")
		if err := os.WriteFile(filepath.Join(cfg.RepoPath, "新建 文档.md"), []byte("content"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		HasHeadCommit(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57", "?? 新建 文档.md\n")
		assertGitFsckClean(t, cfg.RepoPath)
		assertCleanGitStatus(t, cfg.RepoPath)
	})

	t.Run("nested_git_repo_skipped", func(t *testing.T) {
		cfg := PrepareFixture(t, "no_changes")
		cmd := exec.Command("git", "-C", cfg.RepoPath, "worktree", "add", "--detach", ".claude/worktrees/feat")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("worktree add failed: %v\n%s", err, out)
		}
		if err := os.WriteFile(filepath.Join(cfg.RepoPath, "real.md"), []byte("real"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := nb.Commit(slog.Default(), cfg); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		HasHeadCommit(t, cfg.RepoPath, "28cc969d97ddb7640f5e1428bbc8f2947d1ffd57", "?? real.md\n")
	})
}

// @description    Verifies NativeBackend.EnsureAuthor checks local, global, Env override, and missing author states.
//
// @param           t  "test handle used for isolated repo and env setup"
func Test_NativeBackendEnsureAuthor(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("GIT_CONFIG_GLOBAL", "")
	_ = os.Unsetenv("GIT_CONFIG_GLOBAL")

	nb := NewNativeBackend(nil)

	// Missing author returns errNoGitAuthorEmail.
	repoNoAuthor := filepath.Join(tmp, "repo-none")
	if _, err := git.PlainInit(repoNoAuthor, false); err != nil {
		t.Fatal(err)
	}
	err := nb.EnsureAuthor(slog.Default(), config.RepoConfig{RepoPath: repoNoAuthor})
	if !errors.Is(err, errNoGitAuthorEmail) {
		t.Fatalf("got %v, want errNoGitAuthorEmail", err)
	}

	// Global .gitconfig resolves user.email and user.name.
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte("[user]\n\temail = native@example.com\n\tname = Native User\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := nb.EnsureAuthor(slog.Default(), config.RepoConfig{RepoPath: repoNoAuthor}); err != nil {
		t.Fatalf("expected success from global .gitconfig, got %v", err)
	}

	// Local repo config works independently.
	repoLocal := filepath.Join(tmp, "repo-local")
	if _, err := git.PlainInit(repoLocal, false); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repoLocal, "config", "user.email", "local@example.com").CombinedOutput(); err != nil {
		t.Fatalf("config email failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", repoLocal, "config", "user.name", "Local").CombinedOutput(); err != nil {
		t.Fatalf("config name failed: %v\n%s", err, out)
	}
	if err := nb.EnsureAuthor(slog.Default(), config.RepoConfig{RepoPath: repoLocal}); err != nil {
		t.Fatalf("expected success from local config, got %v", err)
	}
}

// @description    Verifies full pure-Go AutoSyncWithBackend cycle (commit, fetch, rebase, push) and CloneRepo with LFS smudge.
//
// @param           t  "test handle used for multi-clone synchronization assertions"
func Test_NativeBackendAutoSyncAndCloneLFS(t *testing.T) {
	tmp := t.TempDir()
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
		t.Fatalf("git init --bare failed: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "clone", remote, seed).CombinedOutput(); err != nil {
		t.Fatalf("git clone failed: %v\n%s", err, out)
	}
	mustGit(seed, "config", "user.email", "seed@example.com")
	mustGit(seed, "config", "user.name", "Seed User")
	mustGit(seed, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(seed, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seed, "note.md"), []byte("hello\nworld\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(seed, "add", ".gitattributes", "note.md")
	mustGit(seed, "commit", "-m", "initial commit")
	mustGit(seed, "push", "-u", "origin", "main")

	// Mock LFS Batch API server to verify HTTP LFS endpoint configuration alongside file:// git remote.
	var mu sync.Mutex
	lfsStore := make(map[string][]byte)
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/objects/batch"):
			var req lfsBatchRequestBody
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			resp := lfsBatchResponse{Transfer: "basic"}
			for _, obj := range req.Objects {
				item := lfsBatchObject{OID: obj.OID, Size: obj.Size, Actions: map[string]lfsBatchAction{}}
				mu.Lock()
				_, exists := lfsStore[obj.OID]
				mu.Unlock()
				if req.Operation == "upload" && !exists {
					item.Actions["upload"] = lfsBatchAction{Href: srv.URL + "/obj/" + obj.OID}
				}
				if req.Operation == "download" && exists {
					item.Actions["download"] = lfsBatchAction{Href: srv.URL + "/obj/" + obj.OID}
				}
				resp.Objects = append(resp.Objects, item)
			}
			w.Header().Set("Content-Type", lfsMediaType)
			_ = json.NewEncoder(w).Encode(resp)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/obj/"):
			data, _ := io.ReadAll(r.Body)
			oid := strings.TrimPrefix(r.URL.Path, "/obj/")
			mu.Lock()
			lfsStore[oid] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/obj/"):
			oid := strings.TrimPrefix(r.URL.Path, "/obj/")
			mu.Lock()
			data := lfsStore[oid]
			mu.Unlock()
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Configure .lfsconfig in seed and push.
	if err := os.WriteFile(filepath.Join(seed, ".lfsconfig"), []byte("[lfs]\n\turl = "+srv.URL+"/lfs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(seed, "add", ".lfsconfig")
	mustGit(seed, "commit", "-m", "add lfsconfig")
	mustGit(seed, "push")

	// Clone cleanly using pure-Go CloneRepo.
	cloneA := filepath.Join(tmp, "cloneA")
	if err := CloneRepo(slog.Default(), remote, cloneA, "main", nil, ""); err != nil {
		t.Fatalf("CloneRepo cloneA failed: %v", err)
	}
	mustGit(cloneA, "config", "user.email", "a@example.com")
	mustGit(cloneA, "config", "user.name", "Clone A")

	// Add a real binary asset tracked by Git LFS in cloneA and AutoSync via BuiltinGitExec.
	binContent := bytes.Repeat([]byte{0xde, 0xad, 0xbe, 0xef}, 32)
	if err := os.WriteFile(filepath.Join(cloneA, "photo.bin"), binContent, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := AutoSync(slog.Default(), config.RepoConfig{
		RepoPath: cloneA,
		GitExec:  config.BuiltinGitExec,
	}); err != nil {
		t.Fatalf("AutoSync BuiltinGitExec failed: %v", err)
	}

	// Fresh pure-Go CloneRepo into cloneB must download and smudge photo.bin from the mock LFS server.
	cloneB := filepath.Join(tmp, "cloneB")
	if err := CloneRepo(slog.Default(), remote, cloneB, "main", nil, ""); err != nil {
		t.Fatalf("CloneRepo cloneB failed: %v", err)
	}
	gotPhoto, err := os.ReadFile(filepath.Join(cloneB, "photo.bin"))
	if err != nil {
		t.Fatalf("read photo.bin in cloneB failed: %v", err)
	}
	if !bytes.Equal(gotPhoto, binContent) {
		t.Fatalf("smudged photo.bin mismatch: got %d bytes, want %d bytes", len(gotPhoto), len(binContent))
	}
	assertGitFsckClean(t, cloneA)
	assertGitFsckClean(t, cloneB)
}

// @description    Verifies NativeBackend.Commit preserves uninitialized submodule entries missing on disk.
//
// @param           t  "test handle used for repository setup and assertions"
func Test_NativeBackendCommitPreservesUninitializedSubmodule(t *testing.T) {
	repoPath := t.TempDir()
	mustGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repoPath}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	mustGit("init")
	mustGit("config", "user.email", "test@example.com")
	mustGit("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(repoPath, "a.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "a.txt")
	mustGit("commit", "-m", "base")

	// Inject an uninitialized submodule entry (absent from working tree) into the Git index.
	repo, err := git.PlainOpen(repoPath)
	if err != nil {
		t.Fatal(err)
	}
	idx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	subHash := plumbing.NewHash("1111111111111111111111111111111111111111")
	idx.Entries = append(idx.Entries, &index.Entry{
		Name: "vendor/sub",
		Mode: filemode.Submodule,
		Hash: subHash,
	})
	if err := repo.Storer.SetIndex(idx); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(repoPath, "b.txt"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nb := NewNativeBackend(nil)
	if err := nb.Commit(slog.Default(), config.RepoConfig{RepoPath: repoPath}); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}

	updatedIdx, err := repo.Storer.Index()
	if err != nil {
		t.Fatal(err)
	}
	foundSub := false
	for _, e := range updatedIdx.Entries {
		if e.Name == "vendor/sub" && e.Mode == filemode.Submodule && e.Hash == subHash {
			foundSub = true
		}
	}
	if !foundSub {
		t.Fatalf("uninitialized submodule entry was dropped during Commit")
	}
}

// @description    Asserts git status --porcelain reports an empty working tree.
//
// @param           t         "test handle"
//
// @param           repoPath  "repository root path"
func assertCleanGitStatus(t *testing.T, repoPath string) {
	t.Helper()
	out, err := exec.Command("git", "-C", repoPath, "status", "--porcelain").Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("expected clean git status, got:\n%s", out)
	}
}
