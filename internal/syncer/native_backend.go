package syncer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	gitcfg "github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/northhalf/git-auto-sync/internal/config"
)

const nativeNetworkTimeout = 5 * time.Minute

// NativeBackend implements GitBackend purely in Go using go-git, pure-Go Git LFS Batch API v1,
// and lightweight in-process 3-way rebase. It requires no external git or git-lfs executables,
// making it suitable for mobile and sandboxed environments.
type NativeBackend struct {
	CredProvider   CredentialProvider
	KnownHostsPath string
}

// @description    Creates a pure-Go NativeBackend instance.
//
// @param           provider  "optional remote credential provider (may be nil)"
//
// @return          *NativeBackend  "configured pure-Go Git backend"
func NewNativeBackend(provider CredentialProvider) *NativeBackend {
	return &NativeBackend{CredProvider: provider}
}

// @description    Validates Git user.email and user.name in pure Go across local, global, and env scopes.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to inspect"
//
// @return          error       "nil when both user.email and user.name exist, or an author/config error"
func (b *NativeBackend) EnsureAuthor(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting native git author verification")

	email, err := readNativeGitConfigOption(repoConfig, "user", "email")
	if err != nil {
		logger.Error("git author verification failed", "operation", "read config", "field", "user.email", "error", err)
		return err
	}
	if email == "" {
		email = mergeRepoEnv(repoConfig)["GIT_AUTHOR_EMAIL"]
	}
	if email == "" {
		logger.Error("git author verification failed", "field", "user.email", "error", errNoGitAuthorEmail)
		return errNoGitAuthorEmail
	}

	name, err := readNativeGitConfigOption(repoConfig, "user", "name")
	if err != nil {
		logger.Error("git author verification failed", "operation", "read config", "field", "user.name", "error", err)
		return err
	}
	if name == "" {
		name = mergeRepoEnv(repoConfig)["GIT_AUTHOR_NAME"]
	}
	if name == "" {
		logger.Error("git author verification failed", "field", "user.name", "error", errNoGitAuthorName)
		return errNoGitAuthorName
	}

	logger.Info("git author verified")
	return nil
}

// @description    Commits eligible worktree changes purely in Go, cleaning LFS-tracked files into pointers.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to commit"
//
// @return          error       "nil on success or no eligible changes, or a repository/filesystem error"
func (b *NativeBackend) Commit(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting native commit")

	repoPath := repoConfig.RepoPath
	repo, err := git.PlainOpenWithOptions(repoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		logger.Error("commit failed", "operation", "open repository", "error", err)
		return err
	}

	idx, err := repo.Storer.Index()
	if err != nil {
		logger.Error("commit failed", "operation", "read index", "error", err)
		return err
	}

	checker, err := NewIgnoreChecker(repoPath)
	if err != nil {
		logger.Error("commit failed", "operation", "build ignore checker", "error", err)
		return err
	}

	matcher, err := loadLFSAttrMatcher(repoPath)
	if err != nil {
		logger.Error("commit failed", "operation", "load gitattributes", "error", err)
		return err
	}

	useFileMode := shouldCheckFileMode(repo)

	indexByName := make(map[string]*index.Entry, len(idx.Entries))
	for _, e := range idx.Entries {
		name := filepath.ToSlash(e.Name)
		copied := *e
		copied.Name = name
		indexByName[name] = &copied
	}

	worktreeFiles, err := walkEligibleWorktreeFiles(repoPath, checker)
	if err != nil {
		logger.Error("commit failed", "operation", "walk worktree", "error", err)
		return err
	}

	var statusLines []string

	// Check tracked index entries for modifications or deletions.
	for name, entry := range indexByName {
		if entry.Mode == filemode.Submodule {
			continue
		}
		absPath := filepath.Join(repoPath, filepath.FromSlash(name))
		info, present := worktreeFiles[name]
		if !present {
			lstatInfo, statErr := os.Lstat(absPath)
			if statErr != nil {
				if !os.IsNotExist(statErr) {
					return statErr
				}
				ignore, err := checker.ShouldIgnore(name)
				if err != nil {
					return err
				}
				if ignore {
					continue
				}
				delete(indexByName, name)
				statusLines = append(statusLines, " D "+name)
				continue
			}
			info = lstatInfo
		}

		// Handle symlinks.
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(absPath)
			if err != nil {
				return err
			}
			data := []byte(filepath.ToSlash(target))
			if hashBlobContent(data) != entry.Hash || entry.Mode != filemode.Symlink {
				blobHash, err := storeBlobBytes(repo.Storer, data)
				if err != nil {
					return err
				}
				entry.Hash = blobHash
				entry.Mode = filemode.Symlink
				entry.ModifiedAt = info.ModTime()
				entry.Size = uint32(len(data))
				statusLines = append(statusLines, " M "+name)
			}
			continue
		}

		if info.IsDir() {
			continue
		}

		if matcher.IsLFSTracked(name) {
			changed, newPtr, ptrBytes, err := checkLFSWorktreeChange(repo, absPath, entry.Hash)
			if err != nil {
				return err
			}
			if !changed {
				continue
			}
			// Store the full binary in .git/lfs/objects and write the canonical pointer blob.
			if newPtr.OID == "" {
				storedPtr, err := storeLFSObject(repoPath, absPath)
				if err != nil {
					return err
				}
				ptrBytes = FormatLFSPointer(storedPtr.OID, storedPtr.Size)
			}
			blobHash, err := storeBlobBytes(repo.Storer, ptrBytes)
			if err != nil {
				return err
			}
			entry.Hash = blobHash
			entry.Mode = worktreeFileMode(info, useFileMode, entry.Mode)
			entry.ModifiedAt = info.ModTime()
			entry.Size = uint32(info.Size())
			statusLines = append(statusLines, " M "+name)
			continue
		}

		desiredMode := worktreeFileMode(info, useFileMode, entry.Mode)
		data, err := os.ReadFile(absPath)
		if err != nil {
			return err
		}
		if hashBlobContent(data) != entry.Hash || desiredMode != entry.Mode {
			blobHash, err := storeBlobBytes(repo.Storer, data)
			if err != nil {
				return err
			}
			entry.Hash = blobHash
			entry.Mode = desiredMode
			entry.ModifiedAt = info.ModTime()
			entry.Size = uint32(info.Size())
			statusLines = append(statusLines, " M "+name)
		}
	}

	// Check untracked files for additions.
	for name, info := range worktreeFiles {
		if _, tracked := indexByName[name]; tracked {
			continue
		}
		ignore, err := checker.ShouldIgnore(name)
		if err != nil {
			logger.Error("commit failed", "operation", "check ignored file", "path", name, "error", err)
			return err
		}
		if ignore {
			continue
		}

		absPath := filepath.Join(repoPath, filepath.FromSlash(name))
		var blobData []byte
		var mode filemode.FileMode
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(absPath)
			if err != nil {
				return err
			}
			blobData = []byte(filepath.ToSlash(target))
			mode = filemode.Symlink
		} else if matcher.IsLFSTracked(name) {
			ptr, err := storeLFSObject(repoPath, absPath)
			if err != nil {
				return err
			}
			blobData = FormatLFSPointer(ptr.OID, ptr.Size)
			mode = worktreeFileMode(info, useFileMode, filemode.Regular)
		} else {
			blobData, err = os.ReadFile(absPath)
			if err != nil {
				return err
			}
			mode = worktreeFileMode(info, useFileMode, filemode.Regular)
		}

		blobHash, err := storeBlobBytes(repo.Storer, blobData)
		if err != nil {
			return err
		}
		indexByName[name] = &index.Entry{
			Name:       name,
			Mode:       mode,
			Hash:       blobHash,
			ModifiedAt: info.ModTime(),
			Size:       uint32(info.Size()),
		}
		statusLines = append(statusLines, "?? "+name)
	}

	if len(statusLines) == 0 {
		logger.Info("commit skipped", "reason", "no eligible changes")
		return nil
	}

	// Rebuild sorted index and tree from indexByName.
	names := make([]string, 0, len(indexByName))
	for name := range indexByName {
		names = append(names, name)
	}
	sort.Strings(names)

	newIdx := &index.Index{Version: idx.Version}
	if newIdx.Version < 2 {
		newIdx.Version = 2
	}
	treeMap := make(map[string]treeFileEntry, len(names))
	for _, name := range names {
		e := indexByName[name]
		newIdx.Entries = append(newIdx.Entries, e)
		treeMap[name] = treeFileEntry{Mode: e.Mode, Hash: e.Hash}
	}

	newTreeHash, err := buildTreeFromEntries(repo.Storer, treeMap)
	if err != nil {
		return err
	}

	var parents []plumbing.Hash
	var headBranchRef plumbing.ReferenceName
	symHead, err := repo.Reference(plumbing.HEAD, false)
	if err == nil {
		if symHead.Type() == plumbing.SymbolicReference {
			headBranchRef = symHead.Target()
			if tip, refErr := repo.Reference(headBranchRef, true); refErr == nil {
				parents = []plumbing.Hash{tip.Hash()}
				if headCommit, cErr := repo.CommitObject(tip.Hash()); cErr == nil && headCommit.TreeHash == newTreeHash {
					logger.Info("commit skipped", "reason", "no staged changes")
					return nil
				}
			}
		} else {
			parents = []plumbing.Hash{symHead.Hash()}
			if headCommit, cErr := repo.CommitObject(symHead.Hash()); cErr == nil && headCommit.TreeHash == newTreeHash {
				logger.Info("commit skipped", "reason", "no staged changes")
				return nil
			}
		}
	}

	if err := repo.Storer.SetIndex(newIdx); err != nil {
		return err
	}

	sort.Strings(statusLines)
	msg := strings.Join(statusLines, "\n") + "\n"

	sig := readAuthorSignature(repo, repoConfig)
	sig.When = time.Now()
	commitObj := &object.Commit{
		Author:       sig,
		Committer:    sig,
		Message:      msg,
		TreeHash:     newTreeHash,
		ParentHashes: parents,
	}
	commitHash, err := storeCommitObject(repo.Storer, commitObj)
	if err != nil {
		return err
	}

	if headBranchRef != "" {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(headBranchRef, commitHash)); err != nil {
			return err
		}
	} else {
		if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.HEAD, commitHash)); err != nil {
			return err
		}
	}

	logger.Info("commit completed", "msgs", strings.Join(statusLines, " "))
	return nil
}

// @description    Fetches the configured upstream branch in pure Go and downloads missing LFS objects.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to fetch"
//
// @return          error       "nil on success or skip, or a fetch/LFS download error"
func (b *NativeBackend) Fetch(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting native fetch")

	bi, err := readBranchInfo(repoConfig.RepoPath)
	if err != nil {
		logger.Error("fetch failed", "operation", "read branch information", "error", err)
		return err
	}
	if !bi.hasUpstream() {
		logger.Info("fetch skipped", "reason", "no upstream")
		return nil
	}
	if bi.UpstreamRemote == "." {
		logger.Info("fetch skipped", "reason", "local upstream", "branch", bi.UpstreamBranch)
		return nil
	}

	repo, err := git.PlainOpenWithOptions(repoConfig.RepoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return err
	}

	remoteURL, err := resolveRemoteURL(repo, bi.UpstreamRemote)
	if err != nil {
		return err
	}
	auth, creds, err := resolveTransportAuth(remoteURL, repoConfig, b.CredProvider, b.effectiveKnownHostsPath(repoConfig))
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), nativeNetworkTimeout)
	defer cancel()

	refSpec := gitcfg.RefSpec(fmt.Sprintf("+refs/heads/%s:refs/remotes/%s/%s", bi.UpstreamBranch, bi.UpstreamRemote, bi.UpstreamBranch))
	err = repo.FetchContext(ctx, &git.FetchOptions{
		RemoteName: bi.UpstreamRemote,
		RefSpecs:   []gitcfg.RefSpec{refSpec},
		Auth:       auth,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		logger.Error("fetch failed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch, "error", err)
		return err
	}

	// Pre-fetch missing LFS objects referenced by the fetched upstream tip so offline/network
	// failures stay in SyncStageFetch (triggering retry backoff rather than pausing rebase).
	if upRef, refErr := repo.Reference(upstreamPlumbingRefName(bi), true); refErr == nil {
		if upCommit, cErr := repo.CommitObject(upRef.Hash()); cErr == nil {
			if upTree, tErr := upCommit.Tree(); tErr == nil {
				matcher, _ := loadLFSAttrMatcherFromTree(upTree)
				ptrs, ptrErr := collectTreeLFSPointers(upTree, matcher)
				if ptrErr != nil {
					return ptrErr
				}
				if len(ptrs) > 0 {
					strict := strings.EqualFold(mergeRepoEnv(repoConfig)["GIT_AUTO_SYNC_STRICT_HOST_KEY"], "true")
					if err := lfsDownloadObjects(ctx, logger, repoConfig.RepoPath, bi.UpstreamRemote, remoteURL, ptrs, creds, b.effectiveKnownHostsPath(repoConfig), strict); err != nil {
						logger.Error("fetch failed", "operation", "download LFS objects", "remote", bi.UpstreamRemote, "error", err)
						return err
					}
				}
			}
		}
	}

	logger.Info("fetch completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
	return nil
}

// @description    Resolves synchronization state between HEAD and its upstream purely in Go.
//
// @param           logger        "repository-scoped logger"
//
// @param           repoConfig    "configuration for the repository to inspect"
//
// @return          upstreamState "resolved synchronization state"
//
// @return          error         "nil on success, or an error inspecting Git refs or history"
func (b *NativeBackend) ResolveUpstreamState(logger *slog.Logger, repoConfig config.RepoConfig) (upstreamState, error) {
	bi, err := readBranchInfo(repoConfig.RepoPath)
	if err != nil {
		logger.Error("resolve upstream state failed", "operation", "read branch information", "error", err)
		return "", err
	}
	if !bi.hasUpstream() {
		return upstreamStateNone, nil
	}

	repo, err := git.PlainOpenWithOptions(repoConfig.RepoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return "", err
	}

	headRef, err := repo.Head()
	if err != nil {
		return "", err
	}
	upRef, err := repo.Reference(upstreamPlumbingRefName(bi), true)
	if err != nil {
		return "", err
	}

	if headRef.Hash() == upRef.Hash() {
		return upstreamStateEqual, nil
	}

	headCommit, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return "", err
	}
	upCommit, err := repo.CommitObject(upRef.Hash())
	if err != nil {
		return "", err
	}

	bases, err := headCommit.MergeBase(upCommit)
	if err != nil {
		return "", err
	}
	if containsCommitHash(bases, headCommit.Hash) {
		return upstreamStateUpstreamAhead, nil
	}
	if containsCommitHash(bases, upCommit.Hash) {
		return upstreamStateLocalAhead, nil
	}
	return upstreamStateDiverged, nil
}

// @description    Rebases local commits onto the configured upstream purely in Go.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to rebase"
//
// @return          error       "nil on success, errRebaseFailed on conflict, or another error"
func (b *NativeBackend) Rebase(logger *slog.Logger, repoConfig config.RepoConfig) error {
	return nativeRebase(logger, repoConfig)
}

// @description    Uploads pending LFS objects and pushes HEAD to the configured upstream branch purely in Go.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to push"
//
// @return          error       "nil on success or skip, or an LFS/push error"
func (b *NativeBackend) Push(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting native push")

	bi, err := readBranchInfo(repoConfig.RepoPath)
	if err != nil {
		logger.Error("push failed", "operation", "read branch information", "error", err)
		return err
	}
	if !bi.hasUpstream() {
		logger.Info("push skipped", "reason", "no upstream")
		return nil
	}
	if bi.UpstreamRemote == "." {
		logger.Info("push skipped", "reason", "local upstream", "branch", bi.UpstreamBranch)
		return nil
	}

	repo, err := git.PlainOpenWithOptions(repoConfig.RepoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return err
	}

	remoteURL, err := resolveRemoteURL(repo, bi.UpstreamRemote)
	if err != nil {
		return err
	}
	auth, creds, err := resolveTransportAuth(remoteURL, repoConfig, b.CredProvider, b.effectiveKnownHostsPath(repoConfig))
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), nativeNetworkTimeout)
	defer cancel()

	headRef, err := repo.Head()
	if err != nil {
		return err
	}
	var upstreamHash plumbing.Hash
	if upRef, upErr := repo.Reference(upstreamPlumbingRefName(bi), true); upErr == nil {
		upstreamHash = upRef.Hash()
	}

	pendingLFS, err := collectUnpushedLFSPointers(repo, headRef.Hash(), upstreamHash)
	if err != nil {
		return err
	}
	if len(pendingLFS) > 0 {
		strict := strings.EqualFold(mergeRepoEnv(repoConfig)["GIT_AUTO_SYNC_STRICT_HOST_KEY"], "true")
		if err := lfsUploadObjects(ctx, logger, repoConfig.RepoPath, bi.UpstreamRemote, remoteURL, pendingLFS, creds, b.effectiveKnownHostsPath(repoConfig), strict); err != nil {
			logger.Error("push failed", "operation", "upload LFS objects", "remote", bi.UpstreamRemote, "error", err)
			return err
		}
	}

	refSpec := gitcfg.RefSpec("refs/heads/" + bi.CurrentBranch + ":refs/heads/" + bi.UpstreamBranch)
	err = repo.PushContext(ctx, &git.PushOptions{
		RemoteName: bi.UpstreamRemote,
		RefSpecs:   []gitcfg.RefSpec{refSpec},
		Auth:       auth,
	})
	if err != nil && !errors.Is(err, git.NoErrAlreadyUpToDate) {
		logger.Error("push failed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch, "error", err)
		return err
	}

	// Keep the local remote-tracking ref aligned immediately after push.
	_ = repo.Storer.SetReference(plumbing.NewHashReference(upstreamPlumbingRefName(bi), headRef.Hash()))

	logger.Info("push completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
	return nil
}

// @description    Clones a remote Git repository purely in Go and smudges any Git LFS objects into the working tree.
//
// @param           logger          "logger receiving clone progress and outcomes"
//
// @param           remoteURL       "remote repository URL to clone"
//
// @param           targetDir       "destination local directory"
//
// @param           branch          "optional branch name to check out, or empty for remote default"
//
// @param           provider        "optional remote credential provider"
//
// @param           knownHostsPath  "optional SSH known_hosts path"
//
// @return          error           "nil on success, or a clone, LFS download, or checkout error"
func CloneRepo(
	logger *slog.Logger,
	remoteURL, targetDir, branch string,
	provider CredentialProvider,
	knownHostsPath string,
) error {
	if logger == nil {
		logger = slog.Default()
	}

	repoCfg := config.RepoConfig{RepoPath: targetDir}
	if knownHostsPath == "" {
		if home := resolveHomeDir(mergeRepoEnv(repoCfg)); home != "" {
			knownHostsPath = filepath.Join(home, ".ssh", "known_hosts")
		}
	}
	auth, creds, err := resolveTransportAuth(remoteURL, repoCfg, provider, knownHostsPath)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), nativeNetworkTimeout)
	defer cancel()

	opts := &git.CloneOptions{
		URL:  remoteURL,
		Auth: auth,
	}
	if branch != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(branch)
	}

	repo, err := git.PlainCloneContext(ctx, targetDir, false, opts)
	if err != nil {
		return err
	}

	headRef, err := repo.Head()
	if err != nil {
		return err
	}
	headCommit, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return err
	}
	headTree, err := headCommit.Tree()
	if err != nil {
		return err
	}

	matcher, err := loadLFSAttrMatcherFromTree(headTree)
	if err != nil {
		return err
	}
	ptrs, err := collectTreeLFSPointers(headTree, matcher)
	if err != nil {
		return err
	}
	if len(ptrs) > 0 {
		strict := strings.EqualFold(mergeRepoEnv(repoCfg)["GIT_AUTO_SYNC_STRICT_HOST_KEY"], "true")
		if err := lfsDownloadObjects(ctx, logger, targetDir, "origin", remoteURL, ptrs, creds, knownHostsPath, strict); err != nil {
			return err
		}
		if err := smudgeWorktreePointers(targetDir, headTree, matcher); err != nil {
			return err
		}
		if err := writeIndexFromTree(repo, targetDir, headTree); err != nil {
			return err
		}
	}

	logger.Info("clone completed", "target", targetDir)
	return nil
}

// @description    Returns the effective SSH known_hosts path for b and repoConfig.
//
// @param           repoConfig  "repository configuration carrying explicit environment overrides"
//
// @return          string      "filesystem path to known_hosts, or empty"
func (b *NativeBackend) effectiveKnownHostsPath(repoConfig config.RepoConfig) string {
	if b.KnownHostsPath != "" {
		return b.KnownHostsPath
	}
	if home := resolveHomeDir(mergeRepoEnv(repoConfig)); home != "" {
		return filepath.Join(home, ".ssh", "known_hosts")
	}
	return ""
}

// @description    Smudges pointer files in targetDir from .git/lfs/objects after a pure-Go clone.
//
// @param           repoPath  "repository root path"
//
// @param           tree      "checked-out HEAD tree"
//
// @param           matcher   "attribute matcher for filter=lfs paths"
//
// @return          error     "nil on success, or an object read/copy error"
func smudgeWorktreePointers(repoPath string, tree *object.Tree, matcher *lfsAttrMatcher) error {
	return tree.Files().ForEach(func(f *object.File) error {
		if f.Size <= 0 || f.Size > lfsMaxPointerBytes {
			return nil
		}
		if matcher != nil && !matcher.IsLFSTracked(f.Name) {
			return nil
		}
		r, err := f.Reader()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(r, lfsMaxPointerBytes+1))
		_ = r.Close()
		if readErr != nil {
			return readErr
		}
		ptr, ok := ParseLFSPointer(data)
		if !ok || !hasLFSObject(repoPath, ptr.OID) {
			return nil
		}
		absPath := filepath.Join(repoPath, filepath.FromSlash(f.Name))
		return copyFileAtomic(lfsObjectPath(repoPath, ptr.OID), absPath)
	})
}

// @description    Walks repoPath collecting regular files and symlinks while skipping .git, nested Git repos, and ignored directories.
//
// @param           repoPath  "repository root path"
//
// @param           checker   "optional cached ignore checker used to prune ignored directories without tracked files"
//
// @return          map[string]os.FileInfo  "file metadata keyed by slash-separated repo-relative path"
//
// @return          error                   "nil on success, or a directory walk error"
func walkEligibleWorktreeFiles(repoPath string, checker *IgnoreChecker) (map[string]os.FileInfo, error) {
	files := make(map[string]os.FileInfo)
	err := filepath.WalkDir(repoPath, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == repoPath {
			return nil
		}
		rel, err := filepath.Rel(repoPath, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)

		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			if _, nestedErr := os.Stat(filepath.Join(p, ".git")); nestedErr == nil {
				return filepath.SkipDir
			}
			if checker != nil && checker.ShouldIgnoreDir(rel) {
				return filepath.SkipDir
			}
			return nil
		}

		info, err := os.Lstat(p)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		files[rel] = info
		return nil
	})
	return files, err
}

// @description    Compares a worktree LFS file against its index pointer blob without storing unchanged binaries.
//
// checkLFSWorktreeChange reads the index pointer blob and determines whether absPath still
// corresponds to the exact same pointer (either as pointer text left by a pointer-only checkout, or
// as the smudged binary file matching the pointer's SHA-256 and size).
//
// @param           repo       "opened Git repository"
//
// @param           absPath    "absolute worktree file path"
//
// @param           indexHash  "blob hash stored in .git/index"
//
// @return          changed    bool        "true when the file differs from the indexed pointer"
//
// @return          existing   LFSPointer  "parsed worktree pointer when absPath itself holds a changed pointer"
//
// @return          ptrBytes   []byte      "pointer text when absPath holds a changed pointer"
//
// @return          err        error       "nil on success, or a file/blob read error"
func checkLFSWorktreeChange(
	repo *git.Repository,
	absPath string,
	indexHash plumbing.Hash,
) (changed bool, existing LFSPointer, ptrBytes []byte, err error) {
	indexData, err := readBlobBytes(repo, indexHash)
	if err != nil {
		return false, LFSPointer{}, nil, err
	}
	indexPtr, isIndexPtr := ParseLFSPointer(indexData)

	info, err := os.Stat(absPath)
	if err != nil {
		return false, LFSPointer{}, nil, err
	}
	if info.Size() <= lfsMaxPointerBytes {
		data, err := os.ReadFile(absPath)
		if err != nil {
			return false, LFSPointer{}, nil, err
		}
		if wtPtr, ok := ParseLFSPointer(data); ok {
			if isIndexPtr && strings.EqualFold(wtPtr.OID, indexPtr.OID) && wtPtr.Size == indexPtr.Size {
				return false, LFSPointer{}, nil, nil
			}
			return true, wtPtr, FormatLFSPointer(wtPtr.OID, wtPtr.Size), nil
		}
	}

	if isIndexPtr {
		oid, size, err := hashFileSHA256(absPath)
		if err != nil {
			return false, LFSPointer{}, nil, err
		}
		if strings.EqualFold(oid, indexPtr.OID) && size == indexPtr.Size {
			return false, LFSPointer{}, nil, nil
		}
	}

	return true, LFSPointer{}, nil, nil
}

// @description    Reads a Git config option from repo-local .git/config and global Git configs purely in Go.
//
// @param           repoConfig  "repository configuration carrying path and environment overrides"
//
// @param           section     "Git config section name (for example, user)"
//
// @param           option      "Git config option name (for example, email)"
//
// @return          string      "trimmed config value, or empty string when unset"
//
// @return          error       "nil on success, or an error inspecting repository config"
func readNativeGitConfigOption(repoConfig config.RepoConfig, section, option string) (string, error) {
	repo, err := git.PlainOpenWithOptions(repoConfig.RepoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return "", err
	}
	cfg, err := repo.Config()
	if err != nil {
		return "", err
	}
	if v := strings.TrimSpace(cfg.Raw.Section(section).Option(option)); v != "" {
		return v, nil
	}

	envMap := mergeRepoEnv(repoConfig)
	if v, ok := envMap["GIT_CONFIG_GLOBAL"]; ok {
		if v == "" {
			return "", nil
		}
		return strings.TrimSpace(readINIOption(v, section, option)), nil
	}

	var candidates []string
	if xdg := envMap["XDG_CONFIG_HOME"]; xdg != "" {
		candidates = append(candidates, filepath.Join(xdg, "git", "config"))
	}
	if home := resolveHomeDir(envMap); home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".config", "git", "config"),
			filepath.Join(home, ".gitconfig"),
		)
	}
	for _, p := range candidates {
		if v := strings.TrimSpace(readINIOption(p, section, option)); v != "" {
			return v, nil
		}
	}
	return "", nil
}

// @description    Builds an object.Signature for author/committer from repo and global Git config.
//
// @param           repo        "opened Git repository"
//
// @param           repoConfig  "repository configuration carrying path and environment overrides"
//
// @return          object.Signature  "resolved Git author signature"
func readAuthorSignature(repo *git.Repository, repoConfig config.RepoConfig) object.Signature {
	name, _ := readNativeGitConfigOption(repoConfig, "user", "name")
	email, _ := readNativeGitConfigOption(repoConfig, "user", "email")
	envMap := mergeRepoEnv(repoConfig)
	if name == "" {
		name = firstNonEmpty(envMap["GIT_AUTHOR_NAME"], "git-auto-sync")
	}
	if email == "" {
		email = firstNonEmpty(envMap["GIT_AUTHOR_EMAIL"], "git-auto-sync@localhost")
	}
	return object.Signature{
		Name:  name,
		Email: email,
		When:  time.Now(),
	}
}

// @description    Reports whether core.filemode tracking should be honored for repo on the current OS.
//
// @param           repo  "opened Git repository"
//
// @return          bool  "true when executable permission bits should be tracked"
func shouldCheckFileMode(repo *git.Repository) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "android" {
		return false
	}
	cfg, err := repo.Config()
	if err != nil {
		return true
	}
	val := strings.TrimSpace(cfg.Raw.Section("core").Option("filemode"))
	return !strings.EqualFold(val, "false")
}

// @description    Determines the index/tree file mode for a regular worktree file.
//
// @param           info         "file stat metadata"
//
// @param           useFileMode  "whether POSIX executable bits are tracked"
//
// @param           existing     "prior index mode when fileMode is ignored"
//
// @return          filemode.FileMode  "Regular or Executable"
func worktreeFileMode(info os.FileInfo, useFileMode bool, existing filemode.FileMode) filemode.FileMode {
	if !useFileMode {
		if existing == filemode.Executable {
			return filemode.Executable
		}
		return filemode.Regular
	}
	if info.Mode()&0o111 != 0 {
		return filemode.Executable
	}
	return filemode.Regular
}
