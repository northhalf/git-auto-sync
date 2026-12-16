package syncer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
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
