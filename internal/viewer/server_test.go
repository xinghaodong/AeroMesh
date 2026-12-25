// 文件说明：viewer 包单元测试。
// 核心职责：测试无 Token 请求返回 403、目录穿越攻击（..）拦截，以及离线 Cesium 页面和 tileset.json 正常返回。

package viewer

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestViewerTokenAndTraversalProtection(t *testing.T) {
	tmp := t.TempDir()
	taskDir := filepath.Join(tmp, "task-1", "3d_tiles", "model")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "tileset.json"), []byte(`{"asset":{"version":"1.1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	splatDir := filepath.Join(tmp, "task-1", "splat_tiles")
	if err := os.MkdirAll(splatDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(splatDir, "tileset.json"), []byte(`{"asset":{"version":"1.1"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(filepath.Dir(tmp), "outside-secret.txt")
	_ = os.WriteFile(outside, []byte("secret"), 0o644)
	defer os.Remove(outside)

	embeddedDist := fstest.MapFS{
		"viewer.html":                 {Data: []byte(`<!doctype html><script type="module" src="./assets/viewer.js"></script>`)},
		"assets/viewer.js":            {Data: []byte(`console.log("viewer");`)},
		"cesium/Cesium.js":            {Data: []byte("window.Cesium={};")},
		"cesium/Widgets/widgets.css":  {Data: []byte(".cesium-widget{}")},
		"cesium/ThirdParty/test.wasm": {Data: []byte("wasm")},
	}

	srv := NewServer(tmp, "", embeddedDist)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()

	tilesURL, previewURL, ok := srv.TaskTilesURL("task-1")
	if !ok || tilesURL == "" || previewURL == "" {
		t.Fatalf("TaskTilesURL failed")
	}

	// 1. Valid tokenized tileset access
	resp, err := http.Get(tilesURL)
	if err != nil {
		t.Fatalf("GET tilesURL failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"1.1"`) {
		t.Fatalf("unexpected tiles response: status=%d body=%s", resp.StatusCode, string(body))
	}

	// 2. Preview HTML served from Vite MPA dist & /api/meta returns JSON
	respView, err := http.Get(previewURL)
	if err != nil {
		t.Fatalf("GET previewURL failed: %v", err)
	}
	viewBody, _ := io.ReadAll(respView.Body)
	_ = respView.Body.Close()
	if respView.StatusCode != http.StatusOK || !strings.Contains(string(viewBody), "./assets/viewer.js") {
		t.Fatalf("expected MPA viewer.html, got status=%d body=%s", respView.StatusCode, string(viewBody))
	}

	respMeta, err := http.Get(srv.addr + "/" + srv.token + "/api/meta?uuid=task-1")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.NewDecoder(respMeta.Body).Decode(&meta)
	_ = respMeta.Body.Close()
	if respMeta.StatusCode != http.StatusOK || meta["hasModel"] != true || meta["hasSplat"] != true || meta["cesiumReady"] != true {
		t.Fatalf("unexpected meta response: status=%d meta=%+v", respMeta.StatusCode, meta)
	}
	splatURL, _ := meta["splatUrl"].(string)
	if !strings.HasSuffix(splatURL, "/tasks/task-1/splat_tiles/tileset.json") {
		t.Fatalf("unexpected splatUrl: %q", splatURL)
	}
	respSplat, err := http.Get(srv.addr + splatURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = respSplat.Body.Close()
	if respSplat.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for splat tileset, got %d", respSplat.StatusCode)
	}

	// 3. Embedded Cesium wasm served with application/wasm MIME
	wasmResp, err := http.Get(srv.addr + "/" + srv.token + "/cesium/ThirdParty/test.wasm")
	if err != nil {
		t.Fatal(err)
	}
	_ = wasmResp.Body.Close()
	if wasmResp.StatusCode != http.StatusOK || !strings.Contains(wasmResp.Header.Get("Content-Type"), "application/wasm") {
		t.Fatalf("unexpected wasm response: status=%d ct=%s", wasmResp.StatusCode, wasmResp.Header.Get("Content-Type"))
	}

	// 4. Wrong token rejected
	badTokenURL := strings.Replace(tilesURL, srv.token, "wrongtoken", 1)
	respBad, err := http.Get(badTokenURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = respBad.Body.Close()
	if respBad.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad token, got %d", respBad.StatusCode)
	}

	// 5. Traversal rejected
	travURL := srv.addr + "/" + srv.token + "/tasks/../outside-secret.txt"
	respTrav, err := http.Get(travURL)
	if err != nil {
		t.Fatal(err)
	}
	_ = respTrav.Body.Close()
	if respTrav.StatusCode != http.StatusForbidden && respTrav.StatusCode != http.StatusNotFound {
		t.Fatalf("expected traversal rejection, got %d", respTrav.StatusCode)
	}
}
