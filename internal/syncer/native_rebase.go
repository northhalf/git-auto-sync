package syncer

import (
	"bytes"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/index"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage"
	"github.com/northhalf/git-auto-sync/internal/config"
)

type treeFileEntry struct {
	Mode filemode.FileMode
	Hash plumbing.Hash
}

// @description    Performs a lightweight pure-Go rebase of the current branch onto its upstream.
//
// nativeRebase handles fast-forward updates cleanly and replays linear local commits on top of the
// upstream tip using line-based 3-way text merging. It rejects merge commits, binary or LFS
// conflicts, mode conflicts, delete/modify conflicts, and overlapping line conflicts with
// errRebaseFailed without mutating HEAD, refs, the index, or the working tree. After updating the
// branch ref, it updates the working tree and smudges any Git LFS pointers whose objects are cached
// locally.
//
// @param           logger      "repository-scoped logger"
//
// @param           repoConfig  "configuration for the repository to rebase"
//
// @return          error       "nil on success or no upstream, errRebaseFailed on conflict, or another repository error"
func nativeRebase(logger *slog.Logger, repoConfig config.RepoConfig) error {
	logger.Debug("starting native rebase")

	bi, err := readBranchInfo(repoConfig.RepoPath)
	if err != nil {
		logger.Error("rebase failed", "operation", "read branch information", "error", err)
		return err
	}
	if !bi.hasUpstream() {
		logger.Info("rebase skipped", "reason", "no upstream")
		return nil
	}

	repo, err := git.PlainOpenWithOptions(repoConfig.RepoPath, &git.PlainOpenOptions{DetectDotGit: true})
	if err != nil {
		return err
	}

	symHead, err := repo.Reference(plumbing.HEAD, false)
	if err != nil {
		return err
	}
	if symHead.Type() != plumbing.SymbolicReference {
		return errDetachedHead
	}
	branchRefName := symHead.Target()

	headRef, err := repo.Reference(branchRefName, true)
	if err != nil {
		return err
	}
	upstreamRef, err := repo.Reference(upstreamPlumbingRefName(bi), true)
	if err != nil {
		return err
	}

	if headRef.Hash() == upstreamRef.Hash() {
		logger.Info("rebase completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
		return nil
	}

	headCommit, err := repo.CommitObject(headRef.Hash())
	if err != nil {
		return err
	}
	upstreamCommit, err := repo.CommitObject(upstreamRef.Hash())
	if err != nil {
		return err
	}

	bases, err := headCommit.MergeBase(upstreamCommit)
	if err != nil {
		return err
	}
	if containsCommitHash(bases, upstreamCommit.Hash) {
		// Upstream is already an ancestor of HEAD (local-ahead); nothing to rebase.
		logger.Info("rebase completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
		return nil
	}

	oldHeadTree, err := headCommit.Tree()
	if err != nil {
		return err
	}

	var newHeadHash plumbing.Hash
	if containsCommitHash(bases, headCommit.Hash) {
		// Fast-forward cleanly to upstreamCommit.
		newHeadHash = upstreamCommit.Hash
	} else {
		if len(bases) == 0 {
			return errRebaseFailed
		}
		newHeadHash, err = replayCommits(repo, repoConfig, headCommit, upstreamCommit, bases[0].Hash)
		if err != nil {
			if errors.Is(err, errRebaseFailed) {
				logger.Error("rebase failed", "error", errRebaseFailed)
				return errRebaseFailed
			}
			logger.Error("rebase failed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch, "error", err)
			return err
		}
	}

	newHeadCommit, err := repo.CommitObject(newHeadHash)
	if err != nil {
		return err
	}
	newHeadTree, err := newHeadCommit.Tree()
	if err != nil {
		return err
	}

	oldMatcher, _ := loadLFSAttrMatcherFromTree(oldHeadTree)
	matcher, err := loadLFSAttrMatcherFromTree(newHeadTree)
	if err != nil {
		return err
	}

	if err := applyWorktreeDiff(repo, repoConfig.RepoPath, oldHeadTree, newHeadTree, matcher); err != nil {
		_ = applyWorktreeDiff(repo, repoConfig.RepoPath, newHeadTree, oldHeadTree, oldMatcher)
		return err
	}
	if err := writeIndexFromTree(repo, repoConfig.RepoPath, newHeadTree); err != nil {
		_ = applyWorktreeDiff(repo, repoConfig.RepoPath, newHeadTree, oldHeadTree, oldMatcher)
		_ = writeIndexFromTree(repo, repoConfig.RepoPath, oldHeadTree)
		return err
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(branchRefName, newHeadHash)); err != nil {
		_ = applyWorktreeDiff(repo, repoConfig.RepoPath, newHeadTree, oldHeadTree, oldMatcher)
		_ = writeIndexFromTree(repo, repoConfig.RepoPath, oldHeadTree)
		return err
	}

	logger.Info("rebase completed", "remote", bi.UpstreamRemote, "branch", bi.UpstreamBranch)
	return nil
}

// @description    Returns the go-git ReferenceName for bi's configured upstream.
//
// @param           bi  "branch tracking configuration"
//
// @return          plumbing.ReferenceName  "local branch ref for remote '.' or remote-tracking branch ref"
func upstreamPlumbingRefName(bi branchInfo) plumbing.ReferenceName {
	if bi.UpstreamRemote == "." {
		return plumbing.NewBranchReferenceName(bi.UpstreamBranch)
	}
	return plumbing.NewRemoteReferenceName(bi.UpstreamRemote, bi.UpstreamBranch)
}

// @description    Reports whether target appears in commits.
//
// @param           commits  "candidate commits"
//
// @param           target   "commit hash to locate"
//
// @return          bool     "true when target matches a commit in commits"
func containsCommitHash(commits []*object.Commit, target plumbing.Hash) bool {
	for _, c := range commits {
		if c.Hash == target {
			return true
		}
	}
	return false
}

// @description    Replays linear commits between baseHash and headCommit onto upstreamCommit in memory.
//
// replayCommits walks first parents from headCommit back to baseHash and replays each commit in
// chronological order using 3-way tree merges. No branch ref, index, or worktree file is touched;
// only orphan objects may be written before any conflict returns errRebaseFailed.
//
// @param           repo            "opened Git repository"
//
// @param           repoConfig      "repository configuration for committer fallback"
//
// @param           headCommit      "current local HEAD commit"
//
// @param           upstreamCommit  "target upstream commit to replay onto"
//
// @param           baseHash        "merge base commit hash"
//
// @return          plumbing.Hash   "hash of the final replayed commit"
//
// @return          error           "nil on success, errRebaseFailed on conflict or non-linear history, or an object error"
func replayCommits(
	repo *git.Repository,
	repoConfig config.RepoConfig,
	headCommit, upstreamCommit *object.Commit,
	baseHash plumbing.Hash,
) (plumbing.Hash, error) {
	var commits []*object.Commit
	cur := headCommit
	for cur.Hash != baseHash {
		if len(cur.ParentHashes) != 1 {
			// Merging history cannot be safely linearized automatically.
			return plumbing.ZeroHash, errRebaseFailed
		}
		commits = append(commits, cur)
		parent, err := repo.CommitObject(cur.ParentHashes[0])
		if err != nil {
			return plumbing.ZeroHash, err
		}
		cur = parent
	}
	slices.Reverse(commits)

	committerSig := readAuthorSignature(repo, repoConfig)
	newBaseCommit := upstreamCommit

	for _, c := range commits {
		parent, err := repo.CommitObject(c.ParentHashes[0])
		if err != nil {
			return plumbing.ZeroHash, err
		}

		parentTree, err := parent.Tree()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		oursTree, err := newBaseCommit.Tree()
		if err != nil {
			return plumbing.ZeroHash, err
		}
		theirsTree, err := c.Tree()
		if err != nil {
			return plumbing.ZeroHash, err
		}

		mergedEntries, conflict, err := mergeTrees3Way(repo, parentTree, oursTree, theirsTree)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if conflict {
			return plumbing.ZeroHash, errRebaseFailed
		}

		mergedTreeHash, err := buildTreeFromEntries(repo.Storer, mergedEntries)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if mergedTreeHash == newBaseCommit.TreeHash {
			// Skip commits whose changes are already present on upstream.
			continue
		}

		committerSig.When = time.Now()
		newCommit := &object.Commit{
			Author:       c.Author,
			Committer:    committerSig,
			Message:      c.Message,
			TreeHash:     mergedTreeHash,
			ParentHashes: []plumbing.Hash{newBaseCommit.Hash},
		}
		newCommitHash, err := storeCommitObject(repo.Storer, newCommit)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		newBaseCommit, err = repo.CommitObject(newCommitHash)
		if err != nil {
			return plumbing.ZeroHash, err
		}
	}

	return newBaseCommit.Hash, nil
}

// @description    Merges three flattened Git trees using base -> ours and base -> theirs semantics.
//
// @param           repo        "opened Git repository"
//
// @param           baseTree    "parent tree of the replayed commit"
//
// @param           oursTree    "tree of the target base commit"
//
// @param           theirsTree  "tree of the replayed commit"
//
// @return          map[string]treeFileEntry  "merged file entries keyed by slash-separated path"
//
// @return          bool                      "true when any file has an unresolvable conflict"
//
// @return          error                     "nil on success, or an object read/write error"
func mergeTrees3Way(repo *git.Repository, baseTree, oursTree, theirsTree *object.Tree) (map[string]treeFileEntry, bool, error) {
	baseMap, err := flattenTree(baseTree)
	if err != nil {
		return nil, false, err
	}
	oursMap, err := flattenTree(oursTree)
	if err != nil {
		return nil, false, err
	}
	theirsMap, err := flattenTree(theirsTree)
	if err != nil {
		return nil, false, err
	}

	allPaths := make(map[string]struct{}, len(baseMap)+len(oursMap)+len(theirsMap))
	for p := range baseMap {
		allPaths[p] = struct{}{}
	}
	for p := range oursMap {
		allPaths[p] = struct{}{}
	}
	for p := range theirsMap {
		allPaths[p] = struct{}{}
	}

	merged := make(map[string]treeFileEntry, len(allPaths))
	for p := range allPaths {
		bEntry, bOK := baseMap[p]
		oEntry, oOK := oursMap[p]
		tEntry, tOK := theirsMap[p]

		// Identical state in both ours and theirs.
		if oOK == tOK && (!oOK || oEntry == tEntry) {
			if oOK {
				merged[p] = oEntry
			}
			continue
		}

		// Only theirs changed from base.
		if bOK == oOK && (!bOK || bEntry == oEntry) {
			if tOK {
				merged[p] = tEntry
			}
			continue
		}

		// Only ours changed from base.
		if bOK == tOK && (!bOK || bEntry == tEntry) {
			if oOK {
				merged[p] = oEntry
			}
			continue
		}

		// Both sides changed p in different ways: require both present with matching non-symlink/submodule mode.
		if !oOK || !tOK || oEntry.Mode != tEntry.Mode ||
			(oEntry.Mode != filemode.Regular && oEntry.Mode != filemode.Executable) {
			return nil, true, nil
		}

		var baseData []byte
		if bOK {
			baseData, err = readBlobBytes(repo, bEntry.Hash)
			if err != nil {
				return nil, false, err
			}
		}
		oursData, err := readBlobBytes(repo, oEntry.Hash)
		if err != nil {
			return nil, false, err
		}
		theirsData, err := readBlobBytes(repo, tEntry.Hash)
		if err != nil {
			return nil, false, err
		}

		if _, isLFS := ParseLFSPointer(oursData); isLFS {
			return nil, true, nil
		}
		if _, isLFS := ParseLFSPointer(theirsData); isLFS {
			return nil, true, nil
		}

		mergedData, conflict := merge3Text(baseData, oursData, theirsData)
		if conflict {
			return nil, true, nil
		}

		blobHash, err := storeBlobBytes(repo.Storer, mergedData)
		if err != nil {
			return nil, false, err
		}
		merged[p] = treeFileEntry{
			Mode: oEntry.Mode,
			Hash: blobHash,
		}
	}

	return merged, false, nil
}

// @description    Flattens a Git tree recursively into path-keyed treeFileEntry values.
//
// @param           tree                      "Git tree to flatten"
//
// @return          map[string]treeFileEntry  "entries keyed by slash-separated path"
//
// @return          error                     "nil on success, or a tree traversal error"
func flattenTree(tree *object.Tree) (map[string]treeFileEntry, error) {
	out := make(map[string]treeFileEntry)
	if tree == nil {
		return out, nil
	}
	err := flattenTreeRecursive(tree, "", out)
	return out, err
}

// @description    Walks subtree recursively, collecting non-directory entries into out.
//
// @param           tree    "current subtree"
//
// @param           prefix  "slash-separated directory prefix"
//
// @param           out     "destination path map"
//
// @return          error   "nil on success, or a subtree lookup error"
func flattenTreeRecursive(tree *object.Tree, prefix string, out map[string]treeFileEntry) error {
	for _, e := range tree.Entries {
		full := e.Name
		if prefix != "" {
			full = prefix + "/" + e.Name
		}
		if e.Mode == filemode.Dir {
			sub, err := tree.Tree(e.Name)
			if err != nil {
				return err
			}
			if err := flattenTreeRecursive(sub, full, out); err != nil {
				return err
			}
			continue
		}
		out[full] = treeFileEntry{Mode: e.Mode, Hash: e.Hash}
	}
	return nil
}

// @description    Reads the raw content of a Git blob object by hash.
//
// @param           repo    "opened Git repository"
//
// @param           hash    "blob object hash"
//
// @return          []byte  "blob contents"
//
// @return          error   "nil on success, or an object read error"
func readBlobBytes(repo *git.Repository, hash plumbing.Hash) ([]byte, error) {
	blob, err := repo.BlobObject(hash)
	if err != nil {
		return nil, err
	}
	r, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }()
	return io.ReadAll(r)
}

// @description    Writes raw bytes as a Git blob object into storer.
//
// @param           storer         "Git object storer"
//
// @param           data           "blob payload"
//
// @return          plumbing.Hash  "stored blob SHA-1 hash"
//
// @return          error          "nil on success, or an encoding/storage error"
func storeBlobBytes(storer storage.Storer, data []byte) (plumbing.Hash, error) {
	obj := storer.NewEncodedObject()
	obj.SetType(plumbing.BlobObject)
	obj.SetSize(int64(len(data)))
	w, err := obj.Writer()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	if _, err := w.Write(data); err != nil {
		_ = w.Close()
		return plumbing.ZeroHash, err
	}
	if err := w.Close(); err != nil {
		return plumbing.ZeroHash, err
	}
	return storer.SetEncodedObject(obj)
}

// @description    Writes a Git commit object into storer.
//
// @param           storer         "Git object storer"
//
// @param           c              "commit object to encode"
//
// @return          plumbing.Hash  "stored commit SHA-1 hash"
//
// @return          error          "nil on success, or an encoding/storage error"
func storeCommitObject(storer storage.Storer, c *object.Commit) (plumbing.Hash, error) {
	obj := storer.NewEncodedObject()
	if err := c.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return storer.SetEncodedObject(obj)
}

type treeNode struct {
	files map[string]treeFileEntry
	dirs  map[string]*treeNode
}

// @description    Builds canonical nested Git tree objects from a flat path->entry map.
//
// @param           storer         "Git object storer"
//
// @param           files          "flat map of slash-separated path to treeFileEntry"
//
// @return          plumbing.Hash  "root tree SHA-1 hash"
//
// @return          error          "nil on success, or an encoding/storage error"
func buildTreeFromEntries(storer storage.Storer, files map[string]treeFileEntry) (plumbing.Hash, error) {
	root := &treeNode{
		files: make(map[string]treeFileEntry),
		dirs:  make(map[string]*treeNode),
	}

	for fullPath, entry := range files {
		parts := strings.Split(fullPath, "/")
		cur := root
		for _, dirName := range parts[:len(parts)-1] {
			sub, ok := cur.dirs[dirName]
			if !ok {
				sub = &treeNode{
					files: make(map[string]treeFileEntry),
					dirs:  make(map[string]*treeNode),
				}
				cur.dirs[dirName] = sub
			}
			cur = sub
		}
		cur.files[parts[len(parts)-1]] = entry
	}

	return writeTreeNode(storer, root)
}

// @description    Encodes and stores one treeNode and its subdirectories recursively in canonical Git sort order.
//
// @param           storer         "Git object storer"
//
// @param           node           "tree node to serialize"
//
// @return          plumbing.Hash  "stored tree SHA-1 hash"
//
// @return          error          "nil on success, or an encoding/storage error"
func writeTreeNode(storer storage.Storer, node *treeNode) (plumbing.Hash, error) {
	entries := make([]object.TreeEntry, 0, len(node.files)+len(node.dirs))
	for name, f := range node.files {
		entries = append(entries, object.TreeEntry{
			Name: name,
			Mode: f.Mode,
			Hash: f.Hash,
		})
	}
	for name, sub := range node.dirs {
		subHash, err := writeTreeNode(storer, sub)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		entries = append(entries, object.TreeEntry{
			Name: name,
			Mode: filemode.Dir,
			Hash: subHash,
		})
	}

	// Git compares tree entries as if directories end with '/'.
	sort.Slice(entries, func(i, j int) bool {
		ki := entries[i].Name
		if entries[i].Mode == filemode.Dir {
			ki += "/"
		}
		kj := entries[j].Name
		if entries[j].Mode == filemode.Dir {
			kj += "/"
		}
		return ki < kj
	})

	tree := &object.Tree{Entries: entries}
	obj := storer.NewEncodedObject()
	if err := tree.Encode(obj); err != nil {
		return plumbing.ZeroHash, err
	}
	return storer.SetEncodedObject(obj)
}

// @description    Applies tree changes between oldTree and newTree to repoPath, smudging cached LFS objects.
//
// @param           repo      "opened Git repository"
//
// @param           repoPath  "path to the repository root"
//
// @param           oldTree   "previous working tree snapshot, or nil for initial checkout"
//
// @param           newTree   "target tree to materialize"
//
// @param           matcher   "attribute matcher for filter=lfs paths"
//
// @return          error     "nil on success, or a filesystem/object read error"
func applyWorktreeDiff(
	repo *git.Repository,
	repoPath string,
	oldTree, newTree *object.Tree,
	matcher *lfsAttrMatcher,
) error {
	oldFiles, err := flattenTree(oldTree)
	if err != nil {
		return err
	}
	newFiles, err := flattenTree(newTree)
	if err != nil {
		return err
	}

	// Remove files present in oldFiles that are gone in newFiles.
	for rel := range oldFiles {
		if _, keep := newFiles[rel]; keep {
			continue
		}
		absPath := filepath.Join(repoPath, filepath.FromSlash(rel))
		if err := os.Remove(absPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		pruneEmptyParentDirs(repoPath, filepath.Dir(absPath))
	}

	// Write new or changed files in deterministic order.
	paths := make([]string, 0, len(newFiles))
	for rel := range newFiles {
		paths = append(paths, rel)
	}
	sort.Strings(paths)

	for _, rel := range paths {
		newEntry := newFiles[rel]
		oldEntry, hadOld := oldFiles[rel]
		absPath := filepath.Join(repoPath, filepath.FromSlash(rel))
		if hadOld && oldEntry == newEntry {
			if _, statErr := os.Lstat(absPath); statErr == nil {
				continue
			}
		}

		if err := os.MkdirAll(filepath.Dir(absPath), 0o755); err != nil {
			return err
		}

		data, err := readBlobBytes(repo, newEntry.Hash)
		if err != nil {
			return err
		}

		if newEntry.Mode == filemode.Symlink {
			_ = os.Remove(absPath)
			if err := os.Symlink(string(data), absPath); err != nil {
				// Fallback to writing link text if OS restricts symlinks.
				if writeErr := os.WriteFile(absPath, data, 0o644); writeErr != nil {
					return writeErr
				}
			}
			continue
		}
		if newEntry.Mode == filemode.Submodule {
			if err := os.MkdirAll(absPath, 0o755); err != nil {
				return err
			}
			continue
		}

		perm := os.FileMode(0o644)
		if newEntry.Mode == filemode.Executable {
			perm = 0o755
		}

		if matcher == nil || matcher.IsLFSTracked(rel) {
			if ptr, isLFS := ParseLFSPointer(data); isLFS && hasLFSObject(repoPath, ptr.OID) {
				if err := copyFileAtomic(lfsObjectPath(repoPath, ptr.OID), absPath); err != nil {
					return err
				}
				if perm == 0o755 {
					_ = os.Chmod(absPath, perm)
				}
				continue
			}
		}

		if err := writeFileWithPerm(absPath, data, perm); err != nil {
			return err
		}
	}

	return nil
}

// @description    Writes data to dst atomically with the requested permissions.
//
// @param           dst    "destination file path"
//
// @param           data   "file bytes"
//
// @param           perm   "POSIX permission mode"
//
// @return          error  "nil on success, or an I/O error"
func writeFileWithPerm(dst string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(dst), ".wt-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		if runtime.GOOS != "android" && !errors.Is(err, os.ErrPermission) {
			cleanup()
			return err
		}
	}
	if err := os.Rename(tmpName, dst); err != nil {
		cleanup()
		return err
	}
	return nil
}

// @description    Removes empty parent directories inside repoPath up to the repository root.
//
// @param           repoPath  "repository root path"
//
// @param           dir       "starting directory path"
func pruneEmptyParentDirs(repoPath, dir string) {
	cleanRoot := filepath.Clean(repoPath)
	for {
		cleanDir := filepath.Clean(dir)
		if cleanDir == cleanRoot || !strings.HasPrefix(cleanDir, cleanRoot+string(filepath.Separator)) {
			return
		}
		if err := os.Remove(cleanDir); err != nil {
			return
		}
		dir = filepath.Dir(cleanDir)
	}
}

// @description    Rebuilds .git/index from tree, matching on-disk stat metadata for clean working trees.
//
// @param           repo      "opened Git repository"
//
// @param           repoPath  "path to the repository root"
//
// @param           tree      "Git tree defining index entries"
//
// @return          error     "nil on success, or an index build/persist error"
func writeIndexFromTree(repo *git.Repository, repoPath string, tree *object.Tree) error {
	files, err := flattenTree(tree)
	if err != nil {
		return err
	}

	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	idx := &index.Index{Version: 2}
	for _, name := range names {
		f := files[name]
		entry := &index.Entry{
			Name: name,
			Mode: f.Mode,
			Hash: f.Hash,
		}
		absPath := filepath.Join(repoPath, filepath.FromSlash(name))
		if info, statErr := os.Lstat(absPath); statErr == nil && !info.IsDir() {
			entry.ModifiedAt = info.ModTime()
			entry.Size = uint32(info.Size())
		}
		idx.Entries = append(idx.Entries, entry)
	}

	return repo.Storer.SetIndex(idx)
}

// @description    Computes the SHA-1 hash a byte slice receives when stored as a Git blob without mutating storage.
//
// @param           data           "raw content bytes"
//
// @return          plumbing.Hash  "canonical Git blob hash"
func hashBlobContent(data []byte) plumbing.Hash {
	h := plumbing.NewHasher(plumbing.BlobObject, int64(len(data)))
	_, _ = bytes.NewReader(data).WriteTo(h)
	return h.Sum()
}
