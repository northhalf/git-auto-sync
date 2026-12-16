package syncer

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

const (
	lfsVersionLine     = "version https://git-lfs.github.com/spec/v1"
	lfsMaxPointerBytes = 1024
	lfsHTTPTimeout     = 2 * time.Minute
	lfsMediaType       = "application/vnd.git-lfs+json"
	lfsBatchMaxObjects = 100
)

// LFSPointer represents a parsed Git LFS v1 pointer file referencing a SHA-256 content object.
type LFSPointer struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

type lfsAttrRule struct {
	dir     string
	pattern string
	isLFS   bool
}

// lfsAttrMatcher evaluates repository .gitattributes filter=lfs rules in Git order.
type lfsAttrMatcher struct {
	rules []lfsAttrRule
}

// @description    Loads Git LFS .gitattributes rules for a repository worktree.
//
// loadLFSAttrMatcher reads .git/info/attributes and all .gitattributes files under repoPath,
// returning a matcher whose IsLFSTracked method mirrors Git's last-match-wins filter=lfs check.
//
// @param           repoPath         "path to the repository root"
//
// @return          *lfsAttrMatcher  "compiled attribute matcher"
//
// @return          error            "nil on success, or a filesystem walk error"
func loadLFSAttrMatcher(repoPath string) (*lfsAttrMatcher, error) {
	m := &lfsAttrMatcher{}

	var attrFiles []string
	err := filepath.WalkDir(repoPath, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == ".gitattributes" {
			attrFiles = append(attrFiles, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, attrFile := range attrFiles {
		relDir, relErr := filepath.Rel(repoPath, filepath.Dir(attrFile))
		if relErr != nil {
			continue
		}
		relDir = filepath.ToSlash(relDir)
		if relDir == "." {
			relDir = ""
		}
		if err := m.appendRulesFromFile(attrFile, relDir); err != nil {
			return nil, err
		}
	}

	// Repository-private info/attributes overrides tracked .gitattributes files.
	infoAttrs := filepath.Join(repoPath, ".git", "info", "attributes")
	if err := m.appendRulesFromFile(infoAttrs, ""); err != nil && !os.IsNotExist(err) {
		return nil, err
	}

	return m, nil
}

// @description    Loads .gitattributes rules embedded in a committed Git tree.
//
// @param           tree             "Git tree to inspect for .gitattributes entries"
//
// @return          *lfsAttrMatcher  "compiled attribute matcher"
//
// @return          error            "nil on success, or a Git tree read error"
func loadLFSAttrMatcherFromTree(tree *object.Tree) (*lfsAttrMatcher, error) {
	m := &lfsAttrMatcher{}
	if tree == nil {
		return m, nil
	}
	err := tree.Files().ForEach(func(f *object.File) error {
		if path.Base(f.Name) != ".gitattributes" {
			return nil
		}
		content, err := f.Contents()
		if err != nil {
			return err
		}
		dir := path.Dir(f.Name)
		if dir == "." {
			dir = ""
		}
		m.appendRulesFromReader(strings.NewReader(content), dir)
		return nil
	})
	return m, err
}

// @description    Reads attribute lines from one .gitattributes file.
//
// @param           attrPath  "filesystem path to the attributes file"
//
// @param           relDir    "slash-separated directory relative to the repository root"
//
// @return          error     "nil on success, or the open/read error"
func (m *lfsAttrMatcher) appendRulesFromFile(attrPath, relDir string) error {
	f, err := os.Open(attrPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	m.appendRulesFromReader(f, relDir)
	return nil
}

// @description    Parses .gitattributes rules from r and appends LFS filter rules.
//
// @param           r       "reader supplying .gitattributes lines"
//
// @param           relDir  "slash-separated directory scope relative to the repository root"
func (m *lfsAttrMatcher) appendRulesFromReader(r io.Reader, relDir string) {
	scanner := bufio.NewScanner(r)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pattern, rest, ok := splitAttrPatternAndAttrs(line)
		if !ok || strings.HasPrefix(pattern, "!") {
			continue
		}
		for _, tok := range strings.Fields(rest) {
			switch {
			case tok == "filter=lfs":
				m.rules = append(m.rules, lfsAttrRule{dir: relDir, pattern: pattern, isLFS: true})
			case tok == "-filter", tok == "!filter", strings.HasPrefix(tok, "filter="):
				m.rules = append(m.rules, lfsAttrRule{dir: relDir, pattern: pattern, isLFS: false})
			}
		}
	}
}

// @description    Splits a .gitattributes line into its pattern and attribute list.
//
// @param           line    "trimmed attributes line"
//
// @return          string  "unquoted pattern"
//
// @return          string  "remaining attribute tokens"
//
// @return          bool    "true when both a pattern and attributes are present"
func splitAttrPatternAndAttrs(line string) (string, string, bool) {
	if strings.HasPrefix(line, `"`) {
		for i := 1; i < len(line); i++ {
			if line[i] == '"' && line[i-1] != '\\' {
				pat := line[1:i]
				rest := strings.TrimSpace(line[i+1:])
				if rest == "" {
					return "", "", false
				}
				return pat, rest, true
			}
		}
		return "", "", false
	}
	idx := strings.IndexAny(line, " \t")
	if idx < 0 {
		return "", "", false
	}
	pat := line[:idx]
	rest := strings.TrimSpace(line[idx+1:])
	if rest == "" {
		return "", "", false
	}
	return pat, rest, true
}

// @description    Reports whether relPath is configured with filter=lfs.
//
// @param           relPath  "slash-separated repository-relative file path"
//
// @return          bool     "true when the final matching .gitattributes rule sets filter=lfs"
func (m *lfsAttrMatcher) IsLFSTracked(relPath string) bool {
	if m == nil || len(m.rules) == 0 {
		return false
	}
	relPath = strings.TrimPrefix(filepath.ToSlash(relPath), "/")
	tracked := false
	for _, rule := range m.rules {
		target := relPath
		if rule.dir != "" {
			prefix := rule.dir + "/"
			if !strings.HasPrefix(relPath, prefix) {
				continue
			}
			target = strings.TrimPrefix(relPath, prefix)
		}
		if matchGitAttrPattern(rule.pattern, target) {
			tracked = rule.isLFS
		}
	}
	return tracked
}

// @description    Matches a .gitattributes glob pattern against a scoped relative path.
//
// @param           pattern  "attribute glob pattern"
//
// @param           target   "slash-separated path relative to the attributes file's directory"
//
// @return          bool     "true when target matches pattern"
func matchGitAttrPattern(pattern, target string) bool {
	anchored := strings.HasPrefix(pattern, "/")
	pat := strings.TrimPrefix(pattern, "/")
	if !anchored && !strings.Contains(pat, "/") {
		matched, err := path.Match(pat, path.Base(target))
		return err == nil && matched
	}
	return matchPathSegments(strings.Split(pat, "/"), strings.Split(target, "/"))
}

// @description    Matches slash-split pattern segments with ** support against path segments.
//
// @param           patSegs   "pattern path segments"
//
// @param           pathSegs  "target path segments"
//
// @return          bool      "true when patSegs matches pathSegs"
func matchPathSegments(patSegs, pathSegs []string) bool {
	if len(patSegs) == 0 {
		return len(pathSegs) == 0
	}
	if patSegs[0] == "**" {
		for i := 0; i <= len(pathSegs); i++ {
			if matchPathSegments(patSegs[1:], pathSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(pathSegs) == 0 {
		return false
	}
	ok, err := path.Match(patSegs[0], pathSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchPathSegments(patSegs[1:], pathSegs[1:])
}

// @description    Parses a Git LFS v1 pointer payload.
//
// ParseLFSPointer validates that data does not exceed 1024 bytes, starts with the Git LFS v1
// version line, specifies a 64-hex sha256 oid, and includes a non-negative integer size.
//
// @param           data        "raw blob or file bytes"
//
// @return          LFSPointer  "parsed OID and size"
//
// @return          bool        "true when data is a valid Git LFS v1 pointer"
func ParseLFSPointer(data []byte) (LFSPointer, bool) {
	if len(data) == 0 || len(data) > lfsMaxPointerBytes {
		return LFSPointer{}, false
	}
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) < 3 || lines[0] != lfsVersionLine {
		return LFSPointer{}, false
	}

	var oid string
	var size int64 = -1
	for _, line := range lines[1:] {
		k, v, ok := strings.Cut(line, " ")
		if !ok {
			return LFSPointer{}, false
		}
		switch k {
		case "oid":
			rawOID, ok := strings.CutPrefix(v, "sha256:")
			if !ok || len(rawOID) != 64 || !isHexLowerOrMixed(rawOID) {
				return LFSPointer{}, false
			}
			oid = strings.ToLower(rawOID)
		case "size":
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil || n < 0 {
				return LFSPointer{}, false
			}
			size = n
		}
	}
	if oid == "" || size < 0 {
		return LFSPointer{}, false
	}
	return LFSPointer{OID: oid, Size: size}, true
}

// @description    Reports whether s contains only hexadecimal characters.
//
// @param           s     "string to inspect"
//
// @return          bool  "true when every byte is 0-9, a-f, or A-F"
func isHexLowerOrMixed(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// @description    Formats a canonical Git LFS v1 pointer document.
//
// @param           oid     "64-character lowercase SHA-256 hex digest"
//
// @param           size    "object byte size"
//
// @return          []byte  "canonical LF-terminated LFS pointer text"
func FormatLFSPointer(oid string, size int64) []byte {
	return []byte(fmt.Sprintf("%s\noid sha256:%s\nsize %d\n", lfsVersionLine, strings.ToLower(oid), size))
}

// @description    Returns the storage path for a local Git LFS object under repoPath.
//
// @param           repoPath  "path to the repository root"
//
// @param           oid       "64-character SHA-256 hex object ID"
//
// @return          string    "full path inside .git/lfs/objects"
func lfsObjectPath(repoPath, oid string) string {
	return filepath.Join(repoPath, ".git", "lfs", "objects", oid[0:2], oid[2:4], oid)
}

// @description    Computes the SHA-256 digest and byte size of srcPath without loading it into memory.
//
// @param           srcPath  "filesystem path to hash"
//
// @return          string   "lowercase SHA-256 hex digest"
//
// @return          int64    "file size in bytes"
//
// @return          error    "nil on success, or a file open/read error"
func hashFileSHA256(srcPath string) (string, int64, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// @description    Stores a worktree file into .git/lfs/objects and returns its LFS pointer.
//
// If srcPath already holds a valid LFS v1 pointer (for example under skipped smudge),
// storeLFSObject returns that pointer as-is without overwriting the LFS cache with pointer text.
//
// @param           repoPath    "path to the repository root"
//
// @param           srcPath     "path to the working-tree file"
//
// @return          LFSPointer  "pointer identifying the stored or existing object"
//
// @return          error       "nil on success, or an I/O error"
func storeLFSObject(repoPath, srcPath string) (LFSPointer, error) {
	info, err := os.Stat(srcPath)
	if err != nil {
		return LFSPointer{}, err
	}
	if info.Size() <= lfsMaxPointerBytes {
		headBytes, readErr := os.ReadFile(srcPath)
		if readErr == nil {
			if ptr, ok := ParseLFSPointer(headBytes); ok {
				return ptr, nil
			}
		}
	}

	tmpDir := filepath.Join(repoPath, ".git", "lfs", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return LFSPointer{}, err
	}

	src, err := os.Open(srcPath)
	if err != nil {
		return LFSPointer{}, err
	}
	defer func() { _ = src.Close() }()

	tmp, err := os.CreateTemp(tmpDir, "obj-*")
	if err != nil {
		return LFSPointer{}, err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), src)
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		cleanup()
		return LFSPointer{}, err
	}

	oid := hex.EncodeToString(h.Sum(nil))
	dest := lfsObjectPath(repoPath, oid)
	if _, statErr := os.Stat(dest); statErr == nil {
		cleanup()
		return LFSPointer{OID: oid, Size: size}, nil
	}

	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		cleanup()
		return LFSPointer{}, err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		cleanup()
		return LFSPointer{}, err
	}
	return LFSPointer{OID: oid, Size: size}, nil
}

// @description    Reads an LFS object bytes from .git/lfs/objects if present.
//
// @param           repoPath  "path to the repository root"
//
// @param           oid       "64-character SHA-256 hex object ID"
//
// @return          bool      "true when the object exists locally"
func hasLFSObject(repoPath, oid string) bool {
	if len(oid) < 4 {
		return false
	}
	_, err := os.Stat(lfsObjectPath(repoPath, oid))
	return err == nil
}

// @description    Resolves an explicit Git LFS URL configured in .git/config or .lfsconfig.
//
// @param           repoPath    "path to the repository root"
//
// @param           remoteName  "configured remote name"
//
// @return          string      "explicitly configured LFS endpoint URL"
//
// @return          bool        "true when an explicit LFS URL was configured"
func resolveExplicitLFSEndpoint(repoPath, remoteName string) (string, bool) {
	for _, cfgFile := range []string{
		filepath.Join(repoPath, ".git", "config"),
		filepath.Join(repoPath, ".lfsconfig"),
	} {
		if endpoint := readINIOption(cfgFile, `remote "`+remoteName+`"`, "lfsurl"); endpoint != "" {
			return strings.TrimRight(endpoint, "/"), true
		}
		if endpoint := readINIOption(cfgFile, "lfs", "url"); endpoint != "" {
			return strings.TrimRight(endpoint, "/"), true
		}
	}
	return "", false
}

// @description    Resolves the configured or derived Git LFS HTTP endpoint for a repository remote.
//
// @param           repoPath    "path to the repository root"
//
// @param           remoteName  "configured remote name"
//
// @param           remoteURL   "configured remote URL"
//
// @return          string      "resolved LFS endpoint URL"
//
// @return          bool        "true when an HTTP/HTTPS endpoint could be determined"
func resolveLFSEndpoint(repoPath, remoteName, remoteURL string) (string, bool) {
	if endpoint, ok := resolveExplicitLFSEndpoint(repoPath, remoteName); ok {
		return endpoint, true
	}

	if isHTTPURL(remoteURL) {
		u := strings.TrimRight(remoteURL, "/")
		if !strings.HasSuffix(u, ".git") {
			u += ".git"
		}
		return u + "/info/lfs", true
	}

	return "", false
}

// @description    Reads a simple INI section option from path, returning empty string when absent.
//
// @param           iniPath  "INI configuration file path"
//
// @param           section  "section header name without brackets"
//
// @param           option   "option key name"
//
// @return          string   "option value or empty string"
func readINIOption(iniPath, section, option string) string {
	f, err := os.Open(iniPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	inSection := false
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			hdr := strings.TrimSpace(line[1 : len(line)-1])
			inSection = hdr == section
			continue
		}
		if !inSection {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(k), option) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// @description    Resolves the local LFS object directory when remoteURL points to a local repository.
//
// @param           remoteURL  "local filesystem or file:// remote URL"
//
// @return          string     "path to the remote's lfs/objects directory"
//
// @return          bool       "true when remoteURL is a local directory"
func localRemoteLFSObjectsDir(remoteURL string) (string, bool) {
	if isHTTPURL(remoteURL) {
		return "", false
	}
	if _, _, _, isSSH := parseSSHRemote(remoteURL); isSSH {
		return "", false
	}
	dir := remoteURL
	if strings.HasPrefix(strings.ToLower(dir), "file:///") {
		dir = strings.TrimPrefix(dir, "file://")
		if len(dir) >= 3 && dir[0] == '/' && dir[2] == ':' {
			dir = dir[1:]
		}
		dir = filepath.FromSlash(dir)
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return "", false
	}
	if dotGitInfo, err := os.Stat(filepath.Join(dir, ".git")); err == nil && dotGitInfo.IsDir() {
		return filepath.Join(dir, ".git", "lfs", "objects"), true
	}
	return filepath.Join(dir, "lfs", "objects"), true
}

// @description    Collects LFS pointer entries introduced by commits reachable from headHash and not upstreamHash.
//
// @param           repo          "opened Git repository"
//
// @param           headHash      "local HEAD commit hash"
//
// @param           upstreamHash  "upstream commit hash, or zero hash if none"
//
// @return          []LFSPointer  "unique LFS pointers across unpushed commits"
//
// @return          error         "nil on success, or a Git object lookup error"
func collectUnpushedLFSPointers(repo *git.Repository, headHash, upstreamHash plumbing.Hash) ([]LFSPointer, error) {
	existing := make(map[string]struct{})
	if !upstreamHash.IsZero() {
		if upCommit, err := repo.CommitObject(upstreamHash); err == nil {
			if upTree, err := upCommit.Tree(); err == nil {
				ptrs, _ := collectTreeLFSPointers(upTree, nil)
				for _, p := range ptrs {
					existing[p.OID] = struct{}{}
				}
			}
		}
	}

	seenOID := make(map[string]struct{})
	var pending []LFSPointer

	// Walk unpushed commits (breadth-first from HEAD stopping at upstreamHash) so intermediate
	// commits' LFS objects are uploaded alongside HEAD's objects.
	const maxUnpushedCommitScan = 512
	visited := map[plumbing.Hash]struct{}{upstreamHash: {}}
	queue := []plumbing.Hash{headHash}

	for len(queue) > 0 && len(visited) <= maxUnpushedCommitScan {
		curHash := queue[0]
		queue = queue[1:]
		if curHash.IsZero() {
			continue
		}
		if _, seen := visited[curHash]; seen {
			continue
		}
		visited[curHash] = struct{}{}

		c, err := repo.CommitObject(curHash)
		if err != nil {
			return nil, err
		}
		t, err := c.Tree()
		if err != nil {
			return nil, err
		}
		ptrs, err := collectTreeLFSPointers(t, nil)
		if err != nil {
			return nil, err
		}
		for _, p := range ptrs {
			if _, ok := existing[p.OID]; ok {
				continue
			}
			if _, dup := seenOID[p.OID]; dup {
				continue
			}
			seenOID[p.OID] = struct{}{}
			pending = append(pending, p)
		}

		for _, parentHash := range c.ParentHashes {
			if _, seen := visited[parentHash]; !seen {
				queue = append(queue, parentHash)
			}
		}
	}
	return pending, nil
}

// @description    Scans tree and returns unique LFS pointers found in small blobs.
//
// @param           tree          "Git tree to scan"
//
// @param           matcher       "optional attribute matcher; when non-nil only tracked paths match"
//
// @return          []LFSPointer  "unique LFS pointers in tree"
//
// @return          error         "nil on success, or a tree traversal error"
func collectTreeLFSPointers(tree *object.Tree, matcher *lfsAttrMatcher) ([]LFSPointer, error) {
	if tree == nil {
		return nil, nil
	}
	seen := make(map[string]struct{})
	var out []LFSPointer

	err := tree.Files().ForEach(func(f *object.File) error {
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
		if !ok {
			return nil
		}
		if _, dup := seen[ptr.OID]; dup {
			return nil
		}
		seen[ptr.OID] = struct{}{}
		out = append(out, ptr)
		return nil
	})
	return out, err
}

type lfsBatchRequestBody struct {
	Operation string       `json:"operation"`
	Transfers []string     `json:"transfers,omitempty"`
	Objects   []LFSPointer `json:"objects"`
}

type lfsBatchAction struct {
	Href   string            `json:"href"`
	Header map[string]string `json:"header,omitempty"`
}

type lfsBatchObjectError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type lfsBatchObject struct {
	OID     string                    `json:"oid"`
	Size    int64                     `json:"size"`
	Actions map[string]lfsBatchAction `json:"actions,omitempty"`
	Error   *lfsBatchObjectError      `json:"error,omitempty"`
}

type lfsBatchResponse struct {
	Transfer string           `json:"transfer,omitempty"`
	Objects  []lfsBatchObject `json:"objects"`
	Message  string           `json:"message,omitempty"`
}

// @description    Uploads local Git LFS objects referenced by pending commits to the remote store.
//
// @param           ctx             "context limiting network operations"
//
// @param           logger          "repository-scoped logger"
//
// @param           repoPath        "path to the repository root"
//
// @param           remoteName      "configured remote name"
//
// @param           remoteURL       "configured remote URL"
//
// @param           objects         "LFS pointer objects to ensure exist on the remote"
//
// @param           creds           "resolved HTTP/SSH credentials"
//
// @param           knownHostsPath  "SSH known_hosts path"
//
// @param           strictHostKey   "when true, reject unknown SSH host keys"
//
// @return          error           "nil on success, or an LFS API or transfer error"
func lfsUploadObjects(
	ctx context.Context,
	logger *slog.Logger,
	repoPath, remoteName, remoteURL string,
	objects []LFSPointer,
	creds *Credentials,
	knownHostsPath string,
	strictHostKey bool,
) error {
	if len(objects) == 0 {
		return nil
	}

	var localMissing []LFSPointer
	for _, obj := range objects {
		if hasLFSObject(repoPath, obj.OID) {
			localMissing = append(localMissing, obj)
		}
	}
	if len(localMissing) == 0 {
		return nil
	}

	if _, hasExplicit := resolveExplicitLFSEndpoint(repoPath, remoteName); !hasExplicit {
		if localDir, ok := localRemoteLFSObjectsDir(remoteURL); ok {
			for _, obj := range localMissing {
				src := lfsObjectPath(repoPath, obj.OID)
				dest := filepath.Join(localDir, obj.OID[0:2], obj.OID[2:4], obj.OID)
				if _, err := os.Stat(dest); err == nil {
					continue
				}
				if err := copyFileAtomic(src, dest); err != nil {
					return fmt.Errorf("copy LFS object %s to local remote: %w", obj.OID, err)
				}
			}
			return nil
		}
	}

	endpoint, headers, basicUser, basicPass, err := resolveLFSBatchAuth(
		ctx, repoPath, remoteName, remoteURL, "upload", creds, knownHostsPath, strictHostKey,
	)
	if err != nil {
		return err
	}

	client := &http.Client{Timeout: lfsHTTPTimeout}
	for start := 0; start < len(localMissing); start += lfsBatchMaxObjects {
		end := min(start+lfsBatchMaxObjects, len(localMissing))
		chunk := localMissing[start:end]
		resp, err := lfsCallBatchAPI(ctx, endpoint, "upload", chunk, headers, basicUser, basicPass)
		if err != nil {
			return err
		}
		for _, obj := range resp.Objects {
			if obj.Error != nil {
				return fmt.Errorf("LFS upload object %s rejected (%d): %s", obj.OID, obj.Error.Code, obj.Error.Message)
			}
			uploadAction, needsUpload := obj.Actions["upload"]
			if !needsUpload {
				continue
			}
			if err := lfsPutObjectFile(ctx, client, endpoint, uploadAction, lfsObjectPath(repoPath, obj.OID), obj.Size, basicUser, basicPass); err != nil {
				return err
			}
			if verifyAction, hasVerify := obj.Actions["verify"]; hasVerify {
				if err := lfsPostVerify(ctx, client, endpoint, verifyAction, LFSPointer{OID: obj.OID, Size: obj.Size}, basicUser, basicPass); err != nil {
					return err
				}
			}
		}
	}

	logger.Info("LFS upload completed", "count", len(localMissing))
	return nil
}

// @description    Downloads missing Git LFS objects referenced by a fetched tree into .git/lfs/objects.
//
// @param           ctx             "context limiting network operations"
//
// @param           logger          "repository-scoped logger"
//
// @param           repoPath        "path to the repository root"
//
// @param           remoteName      "configured remote name"
//
// @param           remoteURL       "configured remote URL"
//
// @param           objects         "LFS pointer objects required locally"
//
// @param           creds           "resolved HTTP/SSH credentials"
//
// @param           knownHostsPath  "SSH known_hosts path"
//
// @param           strictHostKey   "when true, reject unknown SSH host keys"
//
// @return          error           "nil on success, or an LFS API, transfer, or digest error"
func lfsDownloadObjects(
	ctx context.Context,
	logger *slog.Logger,
	repoPath, remoteName, remoteURL string,
	objects []LFSPointer,
	creds *Credentials,
	knownHostsPath string,
	strictHostKey bool,
) error {
	var missing []LFSPointer
	for _, obj := range objects {
		if !hasLFSObject(repoPath, obj.OID) {
			missing = append(missing, obj)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	if _, hasExplicit := resolveExplicitLFSEndpoint(repoPath, remoteName); !hasExplicit {
		if localDir, ok := localRemoteLFSObjectsDir(remoteURL); ok {
			for _, obj := range missing {
				src := filepath.Join(localDir, obj.OID[0:2], obj.OID[2:4], obj.OID)
				if _, err := os.Stat(src); err != nil {
					if errors.Is(err, os.ErrNotExist) {
						continue
					}
					return err
				}
				if err := copyFileAtomic(src, lfsObjectPath(repoPath, obj.OID)); err != nil {
					return fmt.Errorf("copy LFS object %s from local remote: %w", obj.OID, err)
				}
			}
			return nil
		}
	}

	endpoint, headers, basicUser, basicPass, err := resolveLFSBatchAuth(
		ctx, repoPath, remoteName, remoteURL, "download", creds, knownHostsPath, strictHostKey,
	)
	if err != nil {
		return err
	}

	client := &http.Client{Timeout: lfsHTTPTimeout}
	for start := 0; start < len(missing); start += lfsBatchMaxObjects {
		end := min(start+lfsBatchMaxObjects, len(missing))
		chunk := missing[start:end]
		resp, err := lfsCallBatchAPI(ctx, endpoint, "download", chunk, headers, basicUser, basicPass)
		if err != nil {
			return err
		}
		for _, obj := range resp.Objects {
			if obj.Error != nil {
				return fmt.Errorf("LFS download object %s error (%d): %s", obj.OID, obj.Error.Code, obj.Error.Message)
			}
			dlAction, ok := obj.Actions["download"]
			if !ok {
				continue
			}
			if err := lfsFetchAndVerifyObject(ctx, client, endpoint, dlAction, repoPath, LFSPointer{OID: obj.OID, Size: obj.Size}, basicUser, basicPass); err != nil {
				return err
			}
		}
	}

	logger.Info("LFS download completed", "count", len(missing))
	return nil
}

// @description    Resolves the LFS HTTPS endpoint, headers, and basic credentials for Batch API requests.
//
// @param           ctx             "context limiting SSH LFS authentication operations"
//
// @param           repoPath        "path to the repository root"
//
// @param           remoteName      "configured remote name"
//
// @param           remoteURL       "configured remote URL"
//
// @param           operation       "LFS operation: upload or download"
//
// @param           creds           "resolved repository credentials"
//
// @param           knownHostsPath  "SSH known_hosts path"
//
// @param           strictHostKey   "when true, reject unknown SSH host keys"
//
// @return          endpoint   string             "LFS API base URL"
//
// @return          headers    map[string]string  "extra HTTP headers"
//
// @return          basicUser  string             "optional HTTP BasicAuth username"
//
// @return          basicPass  string             "optional HTTP BasicAuth password"
//
// @return          err        error              "nil on success, or an endpoint/authentication error"
func resolveLFSBatchAuth(
	ctx context.Context,
	repoPath, remoteName, remoteURL, operation string,
	creds *Credentials,
	knownHostsPath string,
	strictHostKey bool,
) (endpoint string, headers map[string]string, basicUser, basicPass string, err error) {
	if ep, ok := resolveLFSEndpoint(repoPath, remoteName, remoteURL); ok {
		if creds != nil && (creds.Username != "" || creds.Password != "") {
			u := creds.Username
			if u == "" {
				u = "x-access-token"
			}
			return ep, nil, u, creds.Password, nil
		}
		return ep, nil, "", "", nil
	}

	if _, _, _, isSSH := parseSSHRemote(remoteURL); isSSH {
		ep, hdrs, err := lfsAuthenticateSSH(ctx, remoteURL, creds, knownHostsPath, strictHostKey, operation)
		if err != nil {
			return "", nil, "", "", err
		}
		return ep, hdrs, "", "", nil
	}

	return "", nil, "", "", fmt.Errorf("cannot resolve Git LFS endpoint for remote %q", remoteName)
}

// @description    Sends a Git LFS Batch API v1 POST request to <endpoint>/objects/batch.
//
// @param           ctx        "context limiting HTTP request lifetime"
//
// @param           endpoint   "LFS server base URL"
//
// @param           operation  "upload or download"
//
// @param           objects    "objects to query"
//
// @param           headers    "extra HTTP headers"
//
// @param           basicUser  "optional HTTP BasicAuth username"
//
// @param           basicPass  "optional HTTP BasicAuth password"
//
// @return          *lfsBatchResponse  "decoded Batch API response"
//
// @return          error              "nil on success, or an HTTP or JSON decode error"
func lfsCallBatchAPI(
	ctx context.Context,
	endpoint, operation string,
	objects []LFSPointer,
	headers map[string]string,
	basicUser, basicPass string,
) (*lfsBatchResponse, error) {
	payload, err := json.Marshal(lfsBatchRequestBody{
		Operation: operation,
		Transfers: []string{"basic"},
		Objects:   objects,
	})
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(endpoint, "/")+"/objects/batch", bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", lfsMediaType)
	req.Header.Set("Content-Type", lfsMediaType)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if basicUser != "" || basicPass != "" {
		req.SetBasicAuth(basicUser, basicPass)
	}

	client := &http.Client{Timeout: lfsHTTPTimeout}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("LFS batch %s request: %w", operation, err)
	}
	defer func() { _ = resp.Body.Close() }()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read LFS batch response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("LFS batch %s failed with HTTP %d: %s", operation, resp.StatusCode, strings.TrimSpace(string(bodyBytes)))
	}

	var decoded lfsBatchResponse
	if err := json.Unmarshal(bodyBytes, &decoded); err != nil {
		return nil, fmt.Errorf("decode LFS batch response: %w", err)
	}
	return &decoded, nil
}

// @description    Reports whether two URLs share the same scheme and host origin.
//
// @param           a     "first HTTP or HTTPS URL"
//
// @param           b     "second HTTP or HTTPS URL"
//
// @return          bool  "true when both URLs parse cleanly and share scheme and host"
func isSameOrigin(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

// @description    Uploads one local LFS object via HTTP PUT to the Batch API action href.
//
// @param           ctx        "context limiting upload request"
//
// @param           client     "HTTP client"
//
// @param           endpoint   "originating LFS Batch API endpoint URL"
//
// @param           action     "upload action href and headers"
//
// @param           objPath    "local LFS object file path"
//
// @param           size       "expected object size in bytes"
//
// @param           basicUser  "optional HTTP BasicAuth username"
//
// @param           basicPass  "optional HTTP BasicAuth password"
//
// @return          error      "nil on success, or an upload or HTTP status error"
func lfsPutObjectFile(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	action lfsBatchAction,
	objPath string,
	size int64,
	basicUser, basicPass string,
) error {
	f, err := os.Open(objPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, action.Href, f)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	for k, v := range action.Header {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Authorization") == "" && (basicUser != "" || basicPass != "") && isSameOrigin(endpoint, action.Href) {
		req.SetBasicAuth(basicUser, basicPass)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("LFS upload PUT: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("LFS upload failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// @description    Notifies a Git LFS server to verify a newly uploaded object.
//
// @param           ctx        "context limiting verification request"
//
// @param           client     "HTTP client"
//
// @param           endpoint   "originating LFS Batch API endpoint URL"
//
// @param           action     "verify action href and headers"
//
// @param           ptr        "LFS pointer payload"
//
// @param           basicUser  "optional HTTP BasicAuth username"
//
// @param           basicPass  "optional HTTP BasicAuth password"
//
// @return          error      "nil on success, or an HTTP verification error"
func lfsPostVerify(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	action lfsBatchAction,
	ptr LFSPointer,
	basicUser, basicPass string,
) error {
	payload, err := json.Marshal(ptr)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, action.Href, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Accept", lfsMediaType)
	req.Header.Set("Content-Type", lfsMediaType)
	for k, v := range action.Header {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Authorization") == "" && (basicUser != "" || basicPass != "") && isSameOrigin(endpoint, action.Href) {
		req.SetBasicAuth(basicUser, basicPass)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("LFS verify POST: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("LFS verify failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return nil
}

// @description    Downloads one LFS object, verifies its SHA-256 and byte length, and moves it atomically into .git/lfs/objects.
//
// @param           ctx        "context limiting HTTP download"
//
// @param           client     "HTTP client"
//
// @param           endpoint   "originating LFS Batch API endpoint URL"
//
// @param           action     "download action href and headers"
//
// @param           repoPath   "path to the repository root"
//
// @param           ptr        "expected LFS object OID and size"
//
// @param           basicUser  "optional HTTP BasicAuth username"
//
// @param           basicPass  "optional HTTP BasicAuth password"
//
// @return          error      "nil on success, or a download, size, or SHA-256 verification error"
func lfsFetchAndVerifyObject(
	ctx context.Context,
	client *http.Client,
	endpoint string,
	action lfsBatchAction,
	repoPath string,
	ptr LFSPointer,
	basicUser, basicPass string,
) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, action.Href, nil)
	if err != nil {
		return err
	}
	for k, v := range action.Header {
		req.Header.Set(k, v)
	}
	if req.Header.Get("Authorization") == "" && (basicUser != "" || basicPass != "") && isSameOrigin(endpoint, action.Href) {
		req.SetBasicAuth(basicUser, basicPass)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("LFS download GET: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("LFS download failed with HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	tmpDir := filepath.Join(repoPath, ".git", "lfs", "tmp")
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(tmpDir, "dl-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(tmp, h), resp.Body)
	if closeErr := tmp.Close(); err == nil && closeErr != nil {
		err = closeErr
	}
	if err != nil {
		cleanup()
		return err
	}

	gotOID := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(gotOID, ptr.OID) || written != ptr.Size {
		cleanup()
		return fmt.Errorf("LFS object integrity check failed: got sha256:%s (%d bytes), want sha256:%s (%d bytes)", gotOID, written, ptr.OID, ptr.Size)
	}

	dest := lfsObjectPath(repoPath, ptr.OID)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		cleanup()
		return err
	}
	return nil
}

// @description    Copies src to dst atomically via a temporary file in dst's directory.
//
// @param           src    "source file path"
//
// @param           dst    "destination file path"
//
// @return          error  "nil on success, or an I/O error"
func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()

	tmp, err := os.CreateTemp(filepath.Dir(dst), ".lfs-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		cleanup()
		return err
	}
	return nil
}
