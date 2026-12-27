// 文件说明：viewer 包单元测试。
// 核心职责：测试无 Token 请求返回 403、目录穿越攻击（..）拦截，以及离线 Cesium 页面和 tileset.json 正常返回。

package viewer

import (
	"bytes"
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

func TestViewerClipAPI(t *testing.T) {
	tmp := t.TempDir()
	tilesDir := filepath.Join(tmp, "task-clip", "3d_tiles", "model")
	if err := os.MkdirAll(tilesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	origTileset := []byte(`{"asset":{"version":"1.1"},"unchanged":true}`)
	tilesetPath := filepath.Join(tilesDir, "tileset.json")
	if err := os.WriteFile(tilesetPath, origTileset, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(tmp, "", nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	defer srv.Stop()

	clipURL := srv.addr + "/" + srv.token + "/api/clip?uuid=task-clip"

	// 1. 无 token 返回 403
	noTokResp, err := http.Get(srv.addr + "/wrong/api/clip?uuid=task-clip")
	if err != nil {
		t.Fatal(err)
	}
	_ = noTokResp.Body.Close()
	if noTokResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad token, got %d", noTokResp.StatusCode)
	}

	// 2. 初始 GET 不存在
	respGet0, err := http.Get(clipURL)
	if err != nil {
		t.Fatal(err)
	}
	var get0 map[string]any
	_ = json.NewDecoder(respGet0.Body).Decode(&get0)
	_ = respGet0.Body.Close()
	if respGet0.StatusCode != http.StatusOK || get0["exists"] != false || get0["clip"] != nil {
		t.Fatalf("unexpected initial GET /api/clip: status=%d body=%+v", respGet0.StatusCode, get0)
	}

	// 3. 非法 JSON 与非对象被拒绝
	for _, bad := range []string{"", "{bad", `["arr"]`, `null`} {
		r, err := http.Post(clipURL, "application/json", strings.NewReader(bad))
		if err != nil {
			t.Fatal(err)
		}
		_ = r.Body.Close()
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("expected 400 for body %q, got %d", bad, r.StatusCode)
		}
	}

	// 4. 超过 512 KB 返回 413
	huge := `{"pad":"` + strings.Repeat("a", maxClipJSONBytes+10) + `"}`
	respHuge, err := http.Post(clipURL, "application/json", strings.NewReader(huge))
	if err != nil {
		t.Fatal(err)
	}
	_ = respHuge.Body.Close()
	if respHuge.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized clip, got %d", respHuge.StatusCode)
	}

	// 5. 不支持的方法返回 405
	reqPut, _ := http.NewRequest(http.MethodPut, clipURL, strings.NewReader(`{}`))
	respPut, err := http.DefaultClient.Do(reqPut)
	if err != nil {
		t.Fatal(err)
	}
	_ = respPut.Body.Close()
	if respPut.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for PUT, got %d", respPut.StatusCode)
	}

	// 6. 目录穿越与不存在任务拦截
	respBadUUID, err := http.Get(srv.addr + "/" + srv.token + "/api/clip?uuid=../outside")
	if err != nil {
		t.Fatal(err)
	}
	_ = respBadUUID.Body.Close()
	if respBadUUID.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for traversal uuid, got %d", respBadUUID.StatusCode)
	}

	respMissing, err := http.Get(srv.addr + "/" + srv.token + "/api/clip?uuid=no-such-task")
	if err != nil {
		t.Fatal(err)
	}
	_ = respMissing.Body.Close()
	if respMissing.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for missing task, got %d", respMissing.StatusCode)
	}

	// 7. POST 保存合法 JSON 并通过 GET 读回
	payload := `{"version":1,"regions":[{"id":"r1","mode":"keep_inside"}]}`
	respPost, err := http.Post(clipURL, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	var postRes map[string]any
	_ = json.NewDecoder(respPost.Body).Decode(&postRes)
	_ = respPost.Body.Close()
	if respPost.StatusCode != http.StatusOK || postRes["ok"] != true || postRes["exists"] != true {
		t.Fatalf("unexpected POST /api/clip: status=%d body=%+v", respPost.StatusCode, postRes)
	}

	respGet1, err := http.Get(clipURL)
	if err != nil {
		t.Fatal(err)
	}
	var get1 struct {
		Exists bool           `json:"exists"`
		Clip   map[string]any `json:"clip"`
	}
	_ = json.NewDecoder(respGet1.Body).Decode(&get1)
	_ = respGet1.Body.Close()
	if respGet1.StatusCode != http.StatusOK || !get1.Exists || get1.Clip["version"] != float64(1) {
		t.Fatalf("unexpected GET after POST: status=%d body=%+v", respGet1.StatusCode, get1)
	}

	// /api/meta 中 hasClip 应为 true
	respMeta, err := http.Get(srv.addr + "/" + srv.token + "/api/meta?uuid=task-clip")
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	_ = json.NewDecoder(respMeta.Body).Decode(&meta)
	_ = respMeta.Body.Close()
	if meta["hasClip"] != true {
		t.Fatalf("expected hasClip=true, got %+v", meta["hasClip"])
	}

	// 8. DELETE 删除及幂等 DELETE
	reqDel, _ := http.NewRequest(http.MethodDelete, clipURL, nil)
	respDel, err := http.DefaultClient.Do(reqDel)
	if err != nil {
		t.Fatal(err)
	}
	var delRes map[string]any
	_ = json.NewDecoder(respDel.Body).Decode(&delRes)
	_ = respDel.Body.Close()
	if respDel.StatusCode != http.StatusOK || delRes["ok"] != true || delRes["deleted"] != true {
		t.Fatalf("unexpected DELETE /api/clip: status=%d body=%+v", respDel.StatusCode, delRes)
	}

	reqDel2, _ := http.NewRequest(http.MethodDelete, clipURL, nil)
	respDel2, err := http.DefaultClient.Do(reqDel2)
	if err != nil {
		t.Fatal(err)
	}
	var delRes2 map[string]any
	_ = json.NewDecoder(respDel2.Body).Decode(&delRes2)
	_ = respDel2.Body.Close()
	if respDel2.StatusCode != http.StatusOK || delRes2["ok"] != true || delRes2["deleted"] != false {
		t.Fatalf("unexpected idempotent DELETE /api/clip: status=%d body=%+v", respDel2.StatusCode, delRes2)
	}

	// 9. 确认原成果文件一字节未改
	afterTileset, err := os.ReadFile(tilesetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(origTileset, afterTileset) {
		t.Fatalf("original tileset.json was modified!")
	}

	// 10. 真裁剪副本目录禁止 POST/DELETE 写入或删除 clip.json
	croppedDir := filepath.Join(tmp, "task-clip-cropped-2")
	if err := os.MkdirAll(croppedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	croppedClipURL := srv.addr + "/" + srv.token + "/api/clip?uuid=task-clip-cropped-2"
	respCropPost, err := http.Post(croppedClipURL, "application/json", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	_ = respCropPost.Body.Close()
	if respCropPost.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for POST /api/clip on cropped copy, got %d", respCropPost.StatusCode)
	}
	reqCropDel, _ := http.NewRequest(http.MethodDelete, croppedClipURL, nil)
	respCropDel, err := http.DefaultClient.Do(reqCropDel)
	if err != nil {
		t.Fatal(err)
	}
	_ = respCropDel.Body.Close()
	if respCropDel.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for DELETE /api/clip on cropped copy, got %d", respCropDel.StatusCode)
	}
}
