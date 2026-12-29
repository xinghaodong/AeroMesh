// 文件说明：更新链路安全加固回归测试。
// 核心职责：覆盖在线清单字段校验、URL 协议/重定向防护、下载/解压限额、
// 版本号白名单（含 Install/Delete/active.json）等本次加固点。

package updater

import (
	"aeromesh/internal/engine"
	"archive/zip"
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestValidateOnlineEngineManifest(t *testing.T) {
	base := EngineManifest{
		Version:  "3.8.7-aeromesh.5",
		Platform: runtime.GOOS,
		Arch:     runtime.GOARCH,
		Size:     1024,
		SHA256:   strings.Repeat("a", 64),
		URLs:     []string{"https://example.com/engine.zip"},
	}
	if err := ValidateOnlineEngineManifest(base); err != nil {
		t.Fatalf("expected valid manifest accepted, got %v", err)
	}

	badVersions := []string{"", ".", "..", "../evil", ".downloads", "a/b", `a\b`, "active.json"}
	for _, ver := range badVersions {
		m := base
		m.Version = ver
		if err := ValidateOnlineEngineManifest(m); err == nil {
			t.Fatalf("expected version %q rejected", ver)
		}
	}
	badCases := []struct {
		name   string
		mutate func(*EngineManifest)
	}{
		{"missing sha", func(m *EngineManifest) { m.SHA256 = "" }},
		{"short sha", func(m *EngineManifest) { m.SHA256 = "abcdef" }},
		{"non-hex sha", func(m *EngineManifest) { m.SHA256 = strings.Repeat("z", 64) }},
		{"platform mismatch", func(m *EngineManifest) { m.Platform = "plan9" }},
		{"missing arch", func(m *EngineManifest) { m.Arch = "" }},
		{"zero size", func(m *EngineManifest) { m.Size = 0 }},
		{"file url", func(m *EngineManifest) { m.URLs = []string{"file:///C:/evil.zip"} }},
		{"ftp url", func(m *EngineManifest) { m.URLs = []string{"ftp://example.com/e.zip"} }},
	}
	for _, tc := range badCases {
		m := base
		tc.mutate(&m)
		if err := ValidateOnlineEngineManifest(m); err == nil {
			t.Fatalf("%s: expected rejection", tc.name)
		}
	}
}

func TestRemoteURLAndRedirectGuard(t *testing.T) {
	if _, err := validateRemoteURL("https://github.com/x/y.zip"); err != nil {
		t.Fatalf("https should be allowed: %v", err)
	}
	if _, err := validateRemoteURL("http://127.0.0.1:8080/manifest.json"); err != nil {
		t.Fatalf("http loopback should be allowed: %v", err)
	}
	for _, raw := range []string{"file:///etc/passwd", "ftp://host/a.zip", "javascript:alert(1)", "https:///nohost"} {
		if _, err := validateRemoteURL(raw); err == nil {
			t.Fatalf("expected %q rejected", raw)
		}
	}

	client := newUpdaterHTTPClient(0)
	prev, _ := url.Parse("https://example.com/a")
	badNext, _ := url.Parse("http://example.com/a")
	if err := client.CheckRedirect(&http.Request{URL: badNext}, []*http.Request{{URL: prev}}); err == nil {
		t.Fatal("expected https->http downgrade redirect rejected")
	}
	okNext, _ := url.Parse("https://cdn.example.com/a")
	if err := client.CheckRedirect(&http.Request{URL: okNext}, []*http.Request{{URL: prev}}); err != nil {
		t.Fatalf("expected https->https redirect allowed, got %v", err)
	}
}

func TestDownloadRejectsOversizedBody(t *testing.T) {
	payload := bytes.Repeat([]byte("X"), 4096)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	tmp := t.TempDir()
	dest := filepath.Join(tmp, "engine.zip")
	err := DownloadWithResume(context.Background(), "3.8.7", []string{srv.URL + "/e.zip"}, dest, 1024, nil)
	if err == nil || !strings.Contains(err.Error(), "超出") {
		t.Fatalf("expected oversize download error, got %v", err)
	}
	if _, serr := os.Stat(dest + ".part"); !os.IsNotExist(serr) {
		t.Fatalf("expected polluted .part removed after oversize error")
	}

	if err := DownloadWithResume(context.Background(), "3.8.7", []string{"file:///tmp/e.zip"}, dest, 1024, nil); err == nil {
		t.Fatal("expected file:// download URL rejected")
	}
}

func TestInstallFromZipRejectsUnsafeVersionNames(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	validZip := filepath.Join(tmp, "v.zip")
	if err := os.WriteFile(validZip, buildStubEngineZipBytes(t, false, false), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{".", "..", ".downloads", "../outside", "a/b", `a\b`, "active.json"} {
		_, err := InstallFromZip(context.Background(), validZip, InstallOptions{
			EnginesDir:      enginesDir,
			Version:         ver,
			SkipHealthProbe: true,
		})
		if err == nil {
			t.Fatalf("expected unsafe version %q rejected", ver)
		}
	}
	if _, serr := os.Stat(filepath.Join(tmp, "outside")); serr == nil {
		t.Fatal("unsafe version must not create files outside enginesDir")
	}
}

func TestDeleteVersionRejectsDotAndReservedNames(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	versionDir := filepath.Join(enginesDir, "v3.8.7")
	if err := os.MkdirAll(versionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(versionDir, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	activePath := filepath.Join(enginesDir, "active.json")
	if err := os.WriteFile(activePath, []byte(`{"current":"v3.8.7"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, ver := range []string{".", "..", ".downloads", "active.json", "../x"} {
		if err := DeleteVersion(enginesDir, ver); err == nil {
			t.Fatalf("expected DeleteVersion(%q) rejected", ver)
		}
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("enginesDir content must be preserved: %v", err)
	}
	if _, err := os.Stat(activePath); err != nil {
		t.Fatalf("active.json must be preserved: %v", err)
	}
}

func TestExtractZipSafeEnforcesSizeAndEntryLimits(t *testing.T) {
	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "bomb.zip")
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(bytes.Repeat([]byte("A"), 32))
	}
	_ = zw.Close()
	if err := os.WriteFile(zipPath, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := extractZipSafeLimited(context.Background(), zipPath, filepath.Join(tmp, "out-size"), 16, 10); err == nil {
		t.Fatal("expected total uncompressed size limit error")
	}
	if err := extractZipSafeLimited(context.Background(), zipPath, filepath.Join(tmp, "out-count"), 1024, 1); err == nil {
		t.Fatal("expected entry count limit error")
	}
	if err := extractZipSafeLimited(context.Background(), zipPath, filepath.Join(tmp, "out-ok"), 1024, 10); err != nil {
		t.Fatalf("expected normal archive allowed, got %v", err)
	}
}

func TestFetchOnlineManifestsRejectMissingHashAndBadVersion(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/no-sha.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"3.8.7","platform":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","size":100,"sha256":"","urls":["https://example.com/e.zip"]}`))
	})
	mux.HandleFunc("/bad-ver.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":"../evil","platform":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","size":100,"sha256":"` + strings.Repeat("a", 64) + `","urls":["https://example.com/e.zip"]}`))
	})
	mux.HandleFunc("/splat-ok-only.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"version":".downloads","platform":"` + runtime.GOOS + `","arch":"` + runtime.GOARCH + `","size":100,"sha256":"` + strings.Repeat("a", 64) + `","urls":["https://example.com/s.zip"]}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	if _, err := FetchEngineManifest(context.Background(), srv.URL+"/no-sha.json"); err == nil {
		t.Fatal("expected online engine manifest without sha256 rejected")
	}
	if _, err := FetchEngineManifest(context.Background(), srv.URL+"/bad-ver.json"); err == nil {
		t.Fatal("expected online engine manifest with traversal version rejected")
	}
	if _, err := FetchSplatManifest(context.Background(), srv.URL+"/splat-ok-only.json"); err == nil {
		t.Fatal("expected online splat manifest with dot version rejected")
	}
}

func TestInstallSameVersionProbeFailureRollsBack(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	validZip := filepath.Join(tmp, "v1.zip")
	if err := os.WriteFile(validZip, buildStubEngineZipBytes(t, false, false), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := InstallFromZip(context.Background(), validZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "v1",
		SkipHealthProbe: true,
	})
	if err != nil {
		t.Fatalf("initial install failed: %v", err)
	}
	marker := filepath.Join(res.Path, "old-marker.txt")
	if err := os.WriteFile(marker, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 同版本重装：探活会因桩 exe 无法运行而失败，旧版本目录必须完整回滚
	_, err = InstallFromZip(context.Background(), validZip, InstallOptions{
		EnginesDir:      enginesDir,
		Version:         "v1",
		SkipHealthProbe: false,
	})
	if err == nil {
		t.Fatal("expected probe failure on stub engine")
	}
	if raw, serr := os.ReadFile(marker); serr != nil || string(raw) != "old" {
		t.Fatalf("expected old version dir restored after probe failure, read err=%v content=%q", serr, raw)
	}
	ptr, perr := engine.LoadActivePointer(enginesDir)
	if perr != nil || ptr.Current != "v1" {
		t.Fatalf("expected active pointer still v1, got %+v err=%v", ptr, perr)
	}
}
