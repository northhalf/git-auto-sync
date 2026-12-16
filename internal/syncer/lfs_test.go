package syncer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
	"github.com/northhalf/git-auto-sync/internal/config"
)

// @description    Verifies .gitattributes filter=lfs rule parsing and last-match-wins precedence.
//
// @param           t  "test handle used for setup and assertions"
func Test_LFSAttrMatcher(t *testing.T) {
	dir := t.TempDir()
	rootAttrs := "*.bin filter=lfs diff=lfs merge=lfs -text\nassets/** filter=lfs\nassets/keep.bin -filter\n"
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte(rootAttrs), 0o644); err != nil {
		t.Fatal(err)
	}
	subDir := filepath.Join(dir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subDir, ".gitattributes"), []byte("*.dat filter=lfs\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	matcher, err := loadLFSAttrMatcher(dir)
	if err != nil {
		t.Fatalf("loadLFSAttrMatcher failed: %v", err)
	}

	cases := []struct {
		path string
		want bool
	}{
		{"image.bin", true},
		{"nested/image.bin", true},
		{"assets/photo.png", true},
		{"assets/sub/model.obj", true},
		{"assets/keep.bin", false},
		{"sub/weights.dat", true},
		{"other/weights.dat", false},
		{"README.md", false},
	}

	for _, tc := range cases {
		if got := matcher.IsLFSTracked(tc.path); got != tc.want {
			t.Errorf("IsLFSTracked(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// @description    Verifies Git LFS v1 pointer formatting, parsing, and clean/store round-trip.
//
// @param           t  "test handle used for setup and assertions"
func Test_LFSPointerAndStoreRoundTrip(t *testing.T) {
	repoDir := t.TempDir()
	payload := bytes.Repeat([]byte("binary-lfs-payload-"), 100)
	srcFile := filepath.Join(repoDir, "sample.bin")
	if err := os.WriteFile(srcFile, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	ptr, err := storeLFSObject(repoDir, srcFile)
	if err != nil {
		t.Fatalf("storeLFSObject failed: %v", err)
	}

	sum := sha256.Sum256(payload)
	wantOID := hex.EncodeToString(sum[:])
	if ptr.OID != wantOID || ptr.Size != int64(len(payload)) {
		t.Fatalf("got pointer %+v, want OID=%s Size=%d", ptr, wantOID, len(payload))
	}
	if !hasLFSObject(repoDir, ptr.OID) {
		t.Fatal("stored LFS object missing from .git/lfs/objects")
	}

	rawPtr := FormatLFSPointer(ptr.OID, ptr.Size)
	parsed, ok := ParseLFSPointer(rawPtr)
	if !ok || parsed != ptr {
		t.Fatalf("ParseLFSPointer(%q) = (%+v, %v), want (%+v, true)", rawPtr, parsed, ok, ptr)
	}

	// Re-storing a pointer file must preserve its OID instead of overwriting the binary object.
	ptrFile := filepath.Join(repoDir, "pointer.bin")
	if err := os.WriteFile(ptrFile, rawPtr, 0o644); err != nil {
		t.Fatal(err)
	}
	again, err := storeLFSObject(repoDir, ptrFile)
	if err != nil {
		t.Fatalf("storeLFSObject on pointer failed: %v", err)
	}
	if again != ptr {
		t.Fatalf("pointer round-trip changed pointer: got %+v, want %+v", again, ptr)
	}
}

// @description    Verifies Git LFS Batch API v1 upload, verify callback, and verified download against an HTTP mock server.
//
// @param           t  "test handle used for HTTP server and transfer assertions"
func Test_LFSBatchAPIUploadAndDownload(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)
	verified := make(map[string]bool)

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "alice" || pass != "secret-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}

		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/info/lfs/objects/batch"):
			var req lfsBatchRequestBody
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			resp := lfsBatchResponse{Transfer: "basic"}
			for _, obj := range req.Objects {
				item := lfsBatchObject{OID: obj.OID, Size: obj.Size, Actions: map[string]lfsBatchAction{}}
				switch req.Operation {
				case "upload":
					mu.Lock()
					_, exists := objects[obj.OID]
					mu.Unlock()
					if !exists {
						item.Actions["upload"] = lfsBatchAction{
							Href:   srv.URL + "/storage/" + obj.OID,
							Header: map[string]string{"X-Upload-Token": "up-1"},
						}
						item.Actions["verify"] = lfsBatchAction{
							Href:   srv.URL + "/verify",
							Header: map[string]string{"X-Verify-Token": "ver-1"},
						}
					}
				case "download":
					mu.Lock()
					_, exists := objects[obj.OID]
					mu.Unlock()
					if !exists {
						item.Error = &lfsBatchObjectError{Code: 404, Message: "not found"}
					} else {
						item.Actions["download"] = lfsBatchAction{
							Href:   srv.URL + "/storage/" + obj.OID,
							Header: map[string]string{"X-Download-Token": "dl-1"},
						}
					}
				}
				resp.Objects = append(resp.Objects, item)
			}
			w.Header().Set("Content-Type", lfsMediaType)
			_ = json.NewEncoder(w).Encode(resp)

		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/storage/"):
			if r.Header.Get("X-Upload-Token") != "up-1" {
				http.Error(w, "missing upload token", http.StatusForbidden)
				return
			}
			oid := strings.TrimPrefix(r.URL.Path, "/storage/")
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			objects[oid] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/verify":
			if r.Header.Get("X-Verify-Token") != "ver-1" {
				http.Error(w, "missing verify token", http.StatusForbidden)
				return
			}
			var ptr LFSPointer
			if err := json.NewDecoder(r.Body).Decode(&ptr); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			verified[ptr.OID] = true
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/storage/"):
			if r.Header.Get("X-Download-Token") != "dl-1" {
				http.Error(w, "missing download token", http.StatusForbidden)
				return
			}
			oid := strings.TrimPrefix(r.URL.Path, "/storage/")
			mu.Lock()
			data, ok := objects[oid]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// Upload from repo A.
	repoA := t.TempDir()
	raw := []byte("hello-git-lfs-batch-content-1234567890")
	srcPath := filepath.Join(repoA, "asset.bin")
	if err := os.WriteFile(srcPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ptr, err := storeLFSObject(repoA, srcPath)
	if err != nil {
		t.Fatalf("storeLFSObject failed: %v", err)
	}

	creds := &Credentials{Type: "https", Username: "alice", Password: "secret-token"}
	remoteURL := srv.URL + "/owner/repo.git"
	if err := lfsUploadObjects(context.Background(), slog.Default(), repoA, "origin", remoteURL, []LFSPointer{ptr}, creds, "", false); err != nil {
		t.Fatalf("lfsUploadObjects failed: %v", err)
	}

	mu.Lock()
	gotVerified := verified[ptr.OID]
	storedLen := len(objects[ptr.OID])
	mu.Unlock()
	if !gotVerified || storedLen != len(raw) {
		t.Fatalf("upload state unexpected: verified=%v len=%d", gotVerified, storedLen)
	}

	// Download into fresh repo B.
	repoB := t.TempDir()
	if err := lfsDownloadObjects(context.Background(), slog.Default(), repoB, "origin", remoteURL, []LFSPointer{ptr}, creds, "", false); err != nil {
		t.Fatalf("lfsDownloadObjects failed: %v", err)
	}
	downloaded, err := os.ReadFile(lfsObjectPath(repoB, ptr.OID))
	if err != nil {
		t.Fatalf("read downloaded LFS object failed: %v", err)
	}
	if !bytes.Equal(downloaded, raw) {
		t.Fatalf("downloaded bytes mismatch: got %q, want %q", downloaded, raw)
	}
}

// @description    Verifies pre-signed cross-origin storage URLs do not receive BasicAuth credentials from the Batch server.
//
// @param           t  "test handle used for multi-server HTTP assertions"
func Test_LFSBatchCrossOriginPresignedDoesNotLeakBasicAuth(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)

	storageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "presigned URL must not receive Authorization header", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("X-Amz-Signature") != "presigned" {
			http.Error(w, "missing presigned query", http.StatusForbidden)
			return
		}
		oid := strings.TrimPrefix(r.URL.Path, "/bucket/")
		switch r.Method {
		case http.MethodPut:
			data, _ := io.ReadAll(r.Body)
			mu.Lock()
			objects[oid] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case http.MethodGet:
			mu.Lock()
			data, ok := objects[oid]
			mu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer storageSrv.Close()

	batchSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "alice" || pass != "secret-pat" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req lfsBatchRequestBody
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		resp := lfsBatchResponse{Transfer: "basic"}
		for _, obj := range req.Objects {
			item := lfsBatchObject{OID: obj.OID, Size: obj.Size, Actions: map[string]lfsBatchAction{}}
			presignedHref := storageSrv.URL + "/bucket/" + obj.OID + "?X-Amz-Signature=presigned"
			if req.Operation == "upload" {
				item.Actions["upload"] = lfsBatchAction{Href: presignedHref}
			} else {
				item.Actions["download"] = lfsBatchAction{Href: presignedHref}
			}
			resp.Objects = append(resp.Objects, item)
		}
		w.Header().Set("Content-Type", lfsMediaType)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer batchSrv.Close()

	repoA := t.TempDir()
	raw := []byte("cross-origin-presigned-payload")
	srcPath := filepath.Join(repoA, "clip.bin")
	if err := os.WriteFile(srcPath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ptr, err := storeLFSObject(repoA, srcPath)
	if err != nil {
		t.Fatal(err)
	}

	creds := &Credentials{Type: "https", Username: "alice", Password: "secret-pat"}
	remoteURL := batchSrv.URL + "/owner/repo.git"
	if err := lfsUploadObjects(context.Background(), slog.Default(), repoA, "origin", remoteURL, []LFSPointer{ptr}, creds, "", false); err != nil {
		t.Fatalf("cross-origin upload failed: %v", err)
	}

	repoB := t.TempDir()
	if err := lfsDownloadObjects(context.Background(), slog.Default(), repoB, "origin", remoteURL, []LFSPointer{ptr}, creds, "", false); err != nil {
		t.Fatalf("cross-origin download failed: %v", err)
	}
	got, err := os.ReadFile(lfsObjectPath(repoB, ptr.OID))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("downloaded bytes = %q, want %q", got, raw)
	}
}

// @description    Verifies collectUnpushedLFSPointers returns LFS pointers from intermediate commits as well as HEAD.
//
// @param           t  "test handle used for repository setup and assertions"
func Test_CollectUnpushedLFSPointersIncludesIntermediateCommits(t *testing.T) {
	tmp := t.TempDir()
	remote := filepath.Join(tmp, "remote.git")
	local := filepath.Join(tmp, "local")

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
	if out, err := exec.Command("git", "clone", remote, local).CombinedOutput(); err != nil {
		t.Fatalf("clone failed: %v\n%s", err, out)
	}
	mustGit(local, "config", "user.email", "test@example.com")
	mustGit(local, "config", "user.name", "Test")
	mustGit(local, "checkout", "-b", "main")
	if err := os.WriteFile(filepath.Join(local, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mustGit(local, "add", ".gitattributes")
	mustGit(local, "commit", "-m", "base")
	mustGit(local, "push", "-u", "origin", "main")

	nb := NewNativeBackend(nil)
	cfg := config.RepoConfig{RepoPath: local}

	// Commit 1 offline: asset.bin v1
	if err := os.WriteFile(filepath.Join(local, "asset.bin"), []byte("version-one-binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := nb.Commit(slog.Default(), cfg); err != nil {
		t.Fatal(err)
	}
	v1Ptr, err := storeLFSObject(local, filepath.Join(local, "asset.bin"))
	if err != nil {
		t.Fatal(err)
	}

	// Commit 2 offline: overwrite asset.bin with v2
	if err := os.WriteFile(filepath.Join(local, "asset.bin"), []byte("version-two-binary"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := nb.Commit(slog.Default(), cfg); err != nil {
		t.Fatal(err)
	}
	v2Ptr, err := storeLFSObject(local, filepath.Join(local, "asset.bin"))
	if err != nil {
		t.Fatal(err)
	}

	repo, err := git.PlainOpen(local)
	if err != nil {
		t.Fatal(err)
	}
	headRef, err := repo.Head()
	if err != nil {
		t.Fatal(err)
	}
	upRef, err := repo.Reference("refs/remotes/origin/main", true)
	if err != nil {
		t.Fatal(err)
	}

	ptrs, err := collectUnpushedLFSPointers(repo, headRef.Hash(), upRef.Hash())
	if err != nil {
		t.Fatalf("collectUnpushedLFSPointers failed: %v", err)
	}
	found := make(map[string]bool, len(ptrs))
	for _, p := range ptrs {
		found[p.OID] = true
	}
	if !found[v1Ptr.OID] || !found[v2Ptr.OID] {
		t.Fatalf("expected both v1 (%s) and v2 (%s) OIDs, got %+v", v1Ptr.OID, v2Ptr.OID, ptrs)
	}
}

// @description    Verifies LFS batch upload and download split >100 objects into 100-object chunks.
//
// @param           t  "test handle used for HTTP batch chunk assertions"
func Test_LFSBatchChunksOver100Objects(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string][]byte)
	var batchCounts []int

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/objects/batch"):
			var req lfsBatchRequestBody
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			batchCounts = append(batchCounts, len(req.Objects))
			mu.Unlock()
			resp := lfsBatchResponse{Transfer: "basic"}
			for _, obj := range req.Objects {
				item := lfsBatchObject{OID: obj.OID, Size: obj.Size, Actions: map[string]lfsBatchAction{}}
				if req.Operation == "upload" {
					item.Actions["upload"] = lfsBatchAction{Href: srv.URL + "/obj/" + obj.OID}
				} else {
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
			objects[oid] = data
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/obj/"):
			oid := strings.TrimPrefix(r.URL.Path, "/obj/")
			mu.Lock()
			data := objects[oid]
			mu.Unlock()
			_, _ = w.Write(data)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	repoA := t.TempDir()
	ptrs := make([]LFSPointer, 0, 105)
	for i := 0; i < 105; i++ {
		p := filepath.Join(repoA, fmt.Sprintf("f-%03d.bin", i))
		if err := os.WriteFile(p, []byte(fmt.Sprintf("payload-%03d", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		ptr, err := storeLFSObject(repoA, p)
		if err != nil {
			t.Fatal(err)
		}
		ptrs = append(ptrs, ptr)
	}

	remoteURL := srv.URL + "/owner/repo.git"
	if err := lfsUploadObjects(context.Background(), slog.Default(), repoA, "origin", remoteURL, ptrs, nil, "", false); err != nil {
		t.Fatalf("chunked upload failed: %v", err)
	}
	repoB := t.TempDir()
	if err := lfsDownloadObjects(context.Background(), slog.Default(), repoB, "origin", remoteURL, ptrs, nil, "", false); err != nil {
		t.Fatalf("chunked download failed: %v", err)
	}

	mu.Lock()
	gotCounts := append([]int(nil), batchCounts...)
	mu.Unlock()
	wantCounts := []int{100, 5, 100, 5}
	if len(gotCounts) != len(wantCounts) {
		t.Fatalf("batch counts = %v, want %v", gotCounts, wantCounts)
	}
	for i := range wantCounts {
		if gotCounts[i] != wantCounts[i] {
			t.Fatalf("batch count[%d] = %d, want %d (all=%v)", i, gotCounts[i], wantCounts[i], gotCounts)
		}
	}
}
