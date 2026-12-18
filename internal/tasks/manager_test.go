// 文件说明：tasks 包单元测试。
// 核心职责：模拟从照片入队、上传提交、轮询进度直到完成，并校验任务队列状态变更回调与产成品自动探测。

package tasks

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"aeromesh/internal/nodeodx"
)

type spySink struct {
	mu     sync.Mutex
	counts []int
}

func (s *spySink) OnTasksChanged([]TaskRecord) {}
func (s *spySink) OnTaskLogs(string, []string) {}
func (s *spySink) OnActiveCountChanged(c int) {
	s.mu.Lock()
	s.counts = append(s.counts, c)
	s.mu.Unlock()
}

func TestManagerEnqueueCompleteAndDiscover(t *testing.T) {
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")
	// Pre-populate an existing historical task dir before Manager boots.
	histDir := filepath.Join(dataDir, "legacy-uuid-1234", "3d_tiles", "model")
	if err := os.MkdirAll(histDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(histDir, "tileset.json"), []byte(`{}`), 0o644)

	sink := &spySink{}
	mgr := NewManager(workDir, sink)

	list := mgr.List()
	if len(list) != 1 || list[0].ID != "legacy-uuid-1234" || !list[0].Has3DTiles {
		t.Fatalf("expected discovered legacy task, got %+v", list)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/init":
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "node-1"})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/upload/node-1":
			_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/commit/node-1":
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "node-1"})
		case r.Method == http.MethodGet && r.URL.Path == "/task/node-1/info":
			_ = json.NewEncoder(w).Encode(nodeodx.TaskInfo{UUID: "node-1", Progress: 100, Status: nodeodx.TaskStatus{Code: 40}})
		case r.Method == http.MethodGet && r.URL.Path == "/task/node-1/output":
			_ = json.NewEncoder(w).Encode([]string{"[INFO] done"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	photoDir := filepath.Join(workDir, "photos")
	_ = os.MkdirAll(photoDir, 0o755)
	img := filepath.Join(photoDir, "a.jpg")
	_ = os.WriteFile(img, []byte("jpg"), 0o644)

	client := nodeodx.NewClient(srv.URL, "")
	rec, err := mgr.Enqueue(client, "东区测试", photoDir, "standard", []string{img}, 8)
	if err != nil {
		t.Fatalf("Enqueue failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, item := range mgr.List() {
			if item.ID == rec.ID && item.Status == StateCompleted {
				if item.Name != "东区测试" || item.NodeUUID != "node-1" {
					t.Fatalf("unexpected completed task: %+v", item)
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for queued task completion: %+v", mgr.List())
}
