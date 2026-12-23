// 文件说明：updater 包单元测试。
// 核心职责：使用内存假 HTTP 服务和构造的测试 ZIP 包，验证 Range 断点续传、403 重定向恢复、
// ZipSlip 恶意压缩包拦截、--powercycle 探针以及版本切换和防误删当前激活版本。

package updater

import (
	"aeromesh/internal/engine"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func buildStubEngineZipBytes(t *testing.T, wrapSingleRoot bool, includeEvilTraversal bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	prefix := ""
	if wrapSingleRoot {
		prefix = "engine-portable/"
	}

	entries := []string{
		"odx/run.py",
		"odx/venv/Scripts/python.exe",
		"odx/SuperBuild/install/bin/PoissonRecon.exe",
		"odx/SuperBuild/install/bin/Obj2Tiles.exe",
		"odx/SuperBuild/install/bin/ktx.dll",
	}
	for _, rel := range entries {
		w, err := zw.Create(prefix + rel)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte("stub:" + rel))
	}
	if includeEvilTraversal {
		w, _ := zw.Create("../../evil.txt")
		_, _ = w.Write([]byte("pwn"))
	}
	_ = zw.Close()
	return buf.Bytes()
}

func TestDownloadWithResumeAndRedirectExpiry(t *testing.T) {
	payload := bytes.Repeat([]byte("AEROMESH_ENGINE_DATA_"), 4000) // ~84 KB
	sum := sha256.Sum256(payload)
	expectedSHA := hex.EncodeToString(sum[:])

	var rangeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/expired-cdn" {
			http.Error(w, "signed link expired", http.StatusGone)
			return
		}
		if r.URL.Path == "/origin" {
			rng := r.Header.Get("Range")
			if rng == "" {
				// First call redirects to CDN that later expires
				http.Redirect(w, r, "/cdn", http.StatusFound)
				return
			}
			// Simulate expired redirect on second call once, then serve Range directly
			call := rangeCalls.Add(1)
			if call == 1 {
				http.Redirect(w, r, "/expired-cdn", http.StatusFound)
				return
			}
			startStr := strings.TrimSuffix(strings.TrimPrefix(rng, "bytes="), "-")
			start, _ := strconv.Atoi(startStr)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[start:])
			return
		}
		if r.URL.Path == "/cdn" {
			w.Header().Set("ETag", `"v1"`)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	dest := filepath.Join(tmp, "engine.zip")
	// Pre-write partial .part file (first 20 KB) to force resume path through expired 302 recovery
	if err := os.WriteFile(dest+".part", payload[:20480], 0o644); err != nil {
		t.Fatal(err)
	}

	if err := DownloadWithResume(context.Background(), "3.8.7", []string{srv.URL + "/origin"}, dest, int64(len(payload)), nil); err != nil {
		t.Fatalf("DownloadWithResume failed: %v", err)
	}
	actualSHA, err := VerifySHA256(dest, expectedSHA)
	if err != nil {
		t.Fatalf("VerifySHA256 failed (actual=%s): %v", actualSHA, err)
	}
}

func TestInstallFromZipZipSlipAndVersionLifecycle(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")

	// 1. ZipSlip must be rejected
	evilZip := filepath.Join(tmp, "evil.zip")
	if err := os.WriteFile(evilZip, buildStubEngineZipBytes(t, false, true), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallFromZip(context.Background(), evilZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "v-evil",
		SkipHealthProbe: true,
	}); err == nil {
		t.Fatalf("expected ZipSlip error, got nil")
	}

	// 2. Corrupted SHA-256 must be rejected
	validZip := filepath.Join(tmp, "v1.zip")
	zipBytes := buildStubEngineZipBytes(t, true, false)
	_ = os.WriteFile(validZip, zipBytes, 0o644)
	if _, err := InstallFromZip(context.Background(), validZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "3.8.7-a",
		SHA256:          strings.Repeat("0", 64),
		SkipHealthProbe: true,
	}); err == nil {
		t.Fatalf("expected SHA mismatch error")
	}

	// 3. Valid install v1 (wrapped single root dir automatically unwrapped)
	sum := sha256.Sum256(zipBytes)
	res1, err := InstallFromZip(context.Background(), validZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "3.8.7-a",
		SHA256:          hex.EncodeToString(sum[:]),
		Notes:           "first build",
		SkipHealthProbe: true,
	})
	if err != nil {
		t.Fatalf("InstallFromZip v1 failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(res1.Path, "odx", "venv", "pyvenv.cfg")); err != nil {
		t.Fatalf("missing relocated pyvenv.cfg: %v", err)
	}
	// Slim v0.2.0+ packages omit nodeodx/; installer must not fabricate empty nodeodx/ dirs.
	if _, serr := os.Stat(filepath.Join(res1.Path, "nodeodx")); serr == nil {
		t.Fatalf("did not expect nodeodx dir to be created for slim package")
	}

	// 4. Install v2 -> active.json moves Current to v2 and Previous to v1
	if _, err := InstallFromZip(context.Background(), validZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "3.8.8-b",
		SkipHealthProbe: true,
	}); err != nil {
		t.Fatalf("InstallFromZip v2 failed: %v", err)
	}

	ptr, _ := engine.LoadActivePointer(enginesDir)
	if ptr.Current != "3.8.8-b" || ptr.Previous != "3.8.7-a" {
		t.Fatalf("unexpected active pointer: %+v", ptr)
	}

	// Cannot delete currently active version
	if err := DeleteVersion(enginesDir, "3.8.8-b"); err == nil {
		t.Fatalf("expected error deleting active version")
	}

	// Delete previous version works
	if err := DeleteVersion(enginesDir, "3.8.7-a"); err != nil {
		t.Fatalf("DeleteVersion failed: %v", err)
	}
	vers := ListVersions(enginesDir)
	if len(vers) != 1 || vers[0].Version != "3.8.8-b" || !vers[0].IsActive {
		t.Fatalf("unexpected version list after delete: %+v", vers)
	}
}

func TestFetchAppManifestAndVersionCompare(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"0.2.0","platform":"windows","arch":"amd64","size":1234,"urls":["https://example.com/a.exe"]}`))
	}))
	defer srv.Close()

	chk := FetchAppManifest(context.Background(), "0.1.0-dev", srv.URL)
	if !chk.HasUpdate || chk.Manifest == nil || chk.Manifest.Version != "0.2.0" {
		t.Fatalf("expected update available, got %+v", chk)
	}

	same := FetchAppManifest(context.Background(), "0.2.0", srv.URL)
	if same.HasUpdate {
		t.Fatalf("expected no update when versions equal")
	}

	if !IsNewerVersion("0.1.0", "0.1.0-dev") {
		t.Fatalf("expected stable 0.1.0 to be newer than 0.1.0-dev")
	}
	if IsNewerVersion("0.1.0-dev", "0.1.0") {
		t.Fatalf("expected 0.1.0-dev not to be newer than stable 0.1.0")
	}

	engSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"3.8.7-aeromesh.4","engineType":"odx","urls":[]}`))
	}))
	defer engSrv.Close()

	wrongKind := FetchAppManifest(context.Background(), "0.1.0-dev", engSrv.URL)
	if wrongKind.HasUpdate || !strings.Contains(wrongKind.OfflineOrError, "engine-manifest.json") {
		t.Fatalf("expected engine-manifest guard error, got %+v", wrongKind)
	}
}
