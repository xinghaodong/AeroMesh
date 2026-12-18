// 文件说明：nodeodx 包单元测试。
// 核心职责：使用 Go 标准库 net/http/httptest 启动内存 Mock HTTP 服务，完整验证 8 个接口的请求格式与鉴权 token 传递。

package nodeodx

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestClientAllEightEndpoints(t *testing.T) {
	var sawCancelBody, sawRemoveBody bool
	var uploadedCount int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "secret123" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/options":
			_ = json.NewEncoder(w).Encode([]OptionSpec{{Name: "3d-tiles", Type: "bool", Value: false}})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/init":
			if err := r.ParseMultipartForm(1 << 20); err != nil {
				t.Fatalf("parse init form: %v", err)
			}
			if r.FormValue("name") != "demo" {
				t.Fatalf("unexpected task name: %s", r.FormValue("name"))
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "u-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/upload/u-1":
			mr, err := r.MultipartReader()
			if err != nil {
				t.Fatalf("multipart reader: %v", err)
			}
			for {
				p, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatalf("next part: %v", err)
				}
				_, _ = io.Copy(io.Discard, p)
				uploadedCount++
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/commit/u-1":
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "u-1"})
		case r.Method == http.MethodGet && r.URL.Path == "/task/u-1/info":
			_ = json.NewEncoder(w).Encode(TaskInfo{UUID: "u-1", Progress: 100, Status: TaskStatus{Code: 40}})
		case r.Method == http.MethodGet && r.URL.Path == "/task/u-1/output":
			if r.URL.Query().Get("line") != "5" {
				t.Fatalf("expected line=5, got %s", r.URL.Query().Get("line"))
			}
			_ = json.NewEncoder(w).Encode([]string{"[INFO] ok"})
		case r.Method == http.MethodPost && r.URL.Path == "/task/cancel":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			sawCancelBody = body["uuid"] == "u-1"
			_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
		case r.Method == http.MethodPost && r.URL.Path == "/task/remove":
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			sawRemoveBody = body["uuid"] == "u-1"
			_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(srv.URL, "secret123")
	ctx := context.Background()

	opts, err := c.GetOptions(ctx)
	if err != nil || len(opts) != 1 {
		t.Fatalf("GetOptions failed: %v", err)
	}
	uuid, err := c.InitTask(ctx, "demo", []TaskOption{{Name: "3d-tiles", Value: true}})
	if err != nil || uuid != "u-1" {
		t.Fatalf("InitTask failed: %v %s", err, uuid)
	}

	tmp := t.TempDir()
	img1 := filepath.Join(tmp, "a.jpg")
	img2 := filepath.Join(tmp, "b.jpg")
	_ = os.WriteFile(img1, []byte("jpg1"), 0o644)
	_ = os.WriteFile(img2, []byte("jpg2"), 0o644)

	var lastUp int
	if err := c.UploadImages(ctx, uuid, []string{img1, img2}, func(up, tot int) { lastUp = up }); err != nil {
		t.Fatalf("UploadImages failed: %v", err)
	}
	if uploadedCount != 2 || lastUp != 2 {
		t.Fatalf("unexpected upload count=%d lastUp=%d", uploadedCount, lastUp)
	}
	if err := c.CommitTask(ctx, uuid); err != nil {
		t.Fatalf("CommitTask failed: %v", err)
	}
	info, err := c.GetTaskInfo(ctx, uuid)
	if err != nil || info.Status.Code != 40 {
		t.Fatalf("GetTaskInfo failed: %v", err)
	}
	lines, err := c.GetTaskOutput(ctx, uuid, 5)
	if err != nil || len(lines) != 1 {
		t.Fatalf("GetTaskOutput failed: %v", err)
	}
	if err := c.CancelTask(ctx, uuid); err != nil || !sawCancelBody {
		t.Fatalf("CancelTask failed: err=%v body=%v", err, sawCancelBody)
	}
	if err := c.RemoveTask(ctx, uuid); err != nil || !sawRemoveBody {
		t.Fatalf("RemoveTask failed: err=%v body=%v", err, sawRemoveBody)
	}
}
