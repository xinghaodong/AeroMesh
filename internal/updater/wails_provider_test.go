package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
)

func TestManifestProviderCheckAndDownload(t *testing.T) {
	payload := []byte("fake-aeromesh-binary-0.1.1-content")
	sum := sha256.Sum256(payload)
	sumHex := hex.EncodeToString(sum[:])

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app-manifest.json":
			m := AppManifest{
				Version:          "0.1.1",
				MinEngineVersion: "3.8.7-aeromesh.4",
				Platform:         "windows",
				Arch:             "amd64",
				Size:             int64(len(payload)),
				SHA256:           sumHex,
				URLs: []string{
					srv.URL + "/missing.exe",
					srv.URL + "/aeromesh-windows-amd64-0.1.1.exe",
				},
				Notes: "test release",
			}
			_ = json.NewEncoder(w).Encode(m)
		case "/missing.exe":
			http.Error(w, "not found", http.StatusNotFound)
		case "/aeromesh-windows-amd64-0.1.1.exe":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	provider := NewManifestProvider(srv.URL + "/app-manifest.json")

	// Already up-to-date returns (nil, nil)
	none, err := provider.Check(context.Background(), wailsupdater.CheckRequest{
		CurrentVersion: "0.1.1",
		Platform:       "windows",
		Arch:           "amd64",
	})
	if err != nil || none != nil {
		t.Fatalf("expected up-to-date (nil, nil), got rel=%+v err=%v", none, err)
	}

	// Older version returns release with SHA-256 verification metadata
	rel, err := provider.Check(context.Background(), wailsupdater.CheckRequest{
		CurrentVersion: "0.1.0",
		Platform:       "windows",
		Arch:           "amd64",
	})
	if err != nil || rel == nil {
		t.Fatalf("expected update release, got rel=%+v err=%v", rel, err)
	}
	if rel.Version != "0.1.1" || rel.Verification == nil || hex.EncodeToString(rel.Verification.Digest) != sumHex {
		t.Fatalf("unexpected release metadata: %+v", rel)
	}

	// Download falls back from 404 primary URL to secondary URL and reports progress
	var dst bytes.Buffer
	var calls int
	var lastWritten int64
	if err := provider.Download(context.Background(), rel, &dst, func(written, _ int64) {
		calls++
		lastWritten = written
	}); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if !bytes.Equal(dst.Bytes(), payload) {
		t.Fatalf("downloaded payload mismatch")
	}
	if calls == 0 || lastWritten != int64(len(payload)) {
		t.Fatalf("unexpected progress callbacks: calls=%d lastWritten=%d", calls, lastWritten)
	}
}

func TestManifestProviderRejectsMissingSHA256AndWrongPlatform(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/no-sha.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(AppManifest{
			Version:  "0.2.0",
			Platform: "windows",
			Arch:     "amd64",
			URLs:     []string{"https://example.com/app.exe"},
		})
	})
	mux.HandleFunc("/linux.json", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(AppManifest{
			Version:  "0.2.0",
			Platform: "linux",
			Arch:     "amd64",
			SHA256:   strings.Repeat("a", 64),
			URLs:     []string{"https://example.com/app"},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := NewManifestProvider(srv.URL + "/no-sha.json")
	if _, err := p.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "0.1.0", Platform: "windows", Arch: "amd64"}); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected missing sha256 error, got %v", err)
	}

	p.SetManifestURL(srv.URL + "/linux.json")
	if _, err := p.Check(context.Background(), wailsupdater.CheckRequest{CurrentVersion: "0.1.0", Platform: "windows", Arch: "amd64"}); err == nil || !strings.Contains(err.Error(), "平台") {
		t.Fatalf("expected platform mismatch error, got %v", err)
	}
}
