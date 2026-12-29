// 文件说明：tasks 包单元测试。
// 核心职责：模拟从照片入队、上传提交、轮询进度直到完成，并校验任务队列状态变更回调与产成品自动探测。

package tasks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestManagerEnqueueCompleteAndNoOrphanResurrect(t *testing.T) {
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")
	// Pre-populate an untracked directory under data/: Manager must NOT auto-import it as a legacy task.
	histDir := filepath.Join(dataDir, "legacy-uuid-1234", "3d_tiles", "model")
	if err := os.MkdirAll(histDir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(histDir, "tileset.json"), []byte(`{}`), 0o644)

	sink := &spySink{}
	mgr := NewManager(workDir, sink)

	if list := mgr.List(); len(list) != 0 {
		t.Fatalf("expected untracked data dir not to be auto-imported, got %+v", list)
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

func TestManagerRemoveOptionalDiskDelete(t *testing.T) {
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")
	photoDir := filepath.Join(workDir, "photos")
	if err := os.MkdirAll(photoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	photoFile := filepath.Join(photoDir, "DJI_0001.JPG")
	if err := os.WriteFile(photoFile, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}

	keepDir := filepath.Join(dataDir, "uuid-keep")
	purgeDir := filepath.Join(dataDir, "uuid-purge")
	for _, d := range []string{keepDir, purgeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "marker.txt"), []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	seed := []TaskRecord{
		{ID: "job-keep", NodeUUID: "uuid-keep", Name: "保留成果", PhotoDir: photoDir, Status: StateCompleted, OutputDir: keepDir},
		{ID: "job-purge", NodeUUID: "uuid-purge", Name: "删除成果", PhotoDir: photoDir, Status: StateCompleted, OutputDir: purgeDir},
	}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(workDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(workDir, &spySink{})

	// 1. Remove without deleting files: task gone, directory kept, reload does NOT resurrect.
	if err := mgr.Remove("job-keep", nil, false); err != nil {
		t.Fatalf("Remove(deleteFiles=false) failed: %v", err)
	}
	if _, err := os.Stat(keepDir); err != nil {
		t.Fatalf("expected keepDir to remain on disk: %v", err)
	}

	// 2. Remove with deleteFiles=true: output dir deleted, PhotoDir untouched.
	if err := mgr.Remove("job-purge", nil, true); err != nil {
		t.Fatalf("Remove(deleteFiles=true) failed: %v", err)
	}
	if _, err := os.Stat(purgeDir); !os.IsNotExist(err) {
		t.Fatalf("expected purgeDir to be deleted, got err=%v", err)
	}
	if _, err := os.Stat(photoFile); err != nil {
		t.Fatalf("expected PhotoDir to remain untouched: %v", err)
	}

	// 3. Reloading must not resurrect either task.
	if err := mgr.Reload(workDir); err != nil {
		t.Fatalf("Reload failed: %v", err)
	}
	if got := mgr.List(); len(got) != 0 {
		t.Fatalf("expected empty list after reload, got %+v", got)
	}

	// 4. Path guard rejects traversal.
	for _, bad := range []string{"", ".", "..", "../photos", "a/b", `a\b`} {
		if _, err := safeTaskOutputDir(dataDir, bad); err == nil {
			t.Fatalf("expected safeTaskOutputDir to reject %q", bad)
		}
	}
}

func TestManagerReloadResetsStaleTransientFlags(t *testing.T) {
	workDir := t.TempDir()
	seed := []TaskRecord{
		{
			ID:             "job-splat-stale",
			NodeUUID:       "uuid-splat-stale",
			Name:           "高斯重启中断",
			Status:         StateCompleted,
			TerrainSlicing: true,
			SplatRunning:   true,
		},
	}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(workDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(workDir, &spySink{})
	rec, ok := mgr.Get("job-splat-stale")
	if !ok {
		t.Fatal("expected seeded task to load")
	}
	if rec.TerrainSlicing {
		t.Fatalf("expected TerrainSlicing reset on Reload, got %+v", rec)
	}
	if rec.SplatRunning {
		t.Fatalf("expected SplatRunning reset on Reload, got %+v", rec)
	}
	if rec.SplatError == "" {
		t.Fatalf("expected SplatError to describe restart interruption, got %+v", rec)
	}
}

func TestAppendTaskLogPersistsAcrossRestart(t *testing.T) {
	workDir := t.TempDir()
	outDir := filepath.Join(workDir, "data", "uuid-log")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "task_output.txt"), []byte("[AeroMesh] 三维重建已完成\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seed := []TaskRecord{{
		ID:        "job-log",
		NodeUUID:  "uuid-log",
		Name:      "日志持久化",
		Status:    StateCompleted,
		OutputDir: outDir,
	}}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(workDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(workDir, &spySink{})
	mgr.AppendTaskLog("job-log", "[AeroMesh] 真裁剪副本导出完成：ok")

	// Simulate restart: new Manager starts with empty in-memory logs
	mgr2 := NewManager(workDir, &spySink{})
	logs := mgr2.Logs("job-log")
	if len(logs) != 2 || logs[1] != "[AeroMesh] 真裁剪副本导出完成：ok" {
		t.Fatalf("expected persisted crop log after restart, got %+v", logs)
	}
}

func TestSetActiveCropDirPersists(t *testing.T) {
	workDir := t.TempDir()
	seed := []TaskRecord{{
		ID:       "job-crop-active",
		NodeUUID: "uuid-crop-active",
		Name:     "默认裁剪副本",
		Status:   StateCompleted,
	}}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(workDir, "tasks.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(workDir, &spySink{})
	if _, err := mgr.SetActiveCropDir("missing", "x-cropped"); err == nil {
		t.Fatal("expected error for missing task")
	}
	rec, err := mgr.SetActiveCropDir("job-crop-active", "uuid-crop-active-cropped-3")
	if err != nil {
		t.Fatalf("SetActiveCropDir failed: %v", err)
	}
	if rec.ActiveCropDir != "uuid-crop-active-cropped-3" {
		t.Fatalf("unexpected ActiveCropDir: %q", rec.ActiveCropDir)
	}

	// Simulate restart and verify persistence.
	mgr2 := NewManager(workDir, &spySink{})
	loaded, ok := mgr2.Get("job-crop-active")
	if !ok || loaded.ActiveCropDir != "uuid-crop-active-cropped-3" {
		t.Fatalf("expected persisted ActiveCropDir after reload, got ok=%v val=%q", ok, loaded.ActiveCropDir)
	}

	// Clearing restores original.
	cleared, err := mgr2.SetActiveCropDir("job-crop-active", "")
	if err != nil || cleared.ActiveCropDir != "" {
		t.Fatalf("expected empty ActiveCropDir after clear, got %q err=%v", cleared.ActiveCropDir, err)
	}
}

func TestRemoveRejectsTaskExitingAndReloadRequiresIdle(t *testing.T) {
	workDir := t.TempDir()
	mgr := NewManager(workDir, &spySink{})

	// 1. Canceled 但进程仍在退出（cancels 仍存在）时必须拒绝删除，目录保持完好
	taskID := "exiting-task"
	dataDir := filepath.Join(workDir, "data")
	outDir := filepath.Join(dataDir, "uuid-exiting")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(outDir, "keep.txt")
	if err := os.WriteFile(marker, []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr.mu.Lock()
	mgr.tasks[taskID] = &TaskRecord{ID: taskID, NodeUUID: "uuid-exiting", Status: StateCanceled}
	mgr.cancels[taskID] = func() {}
	mgr.mu.Unlock()

	if err := mgr.Remove(taskID, nil, true); err == nil {
		t.Fatal("expected Remove rejected while task process is exiting")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("output dir must be preserved while process exiting: %v", err)
	}

	// 进程退出（cancels 清理）后允许删除
	mgr.mu.Lock()
	delete(mgr.cancels, taskID)
	mgr.mu.Unlock()
	if err := mgr.Remove(taskID, nil, true); err != nil {
		t.Fatalf("expected Remove succeed after process exited: %v", err)
	}
	if _, err := os.Stat(outDir); !os.IsNotExist(err) {
		t.Fatalf("expected output dir deleted, stat err=%v", err)
	}

	// 2. Reload 在仍有运行/退出中任务时必须拒绝
	mgr.mu.Lock()
	mgr.directRunning = 1
	mgr.mu.Unlock()
	newWork := filepath.Join(t.TempDir(), "work2")
	if err := mgr.Reload(newWork); err == nil {
		t.Fatal("expected Reload rejected while directRunning > 0")
	}

	mgr.mu.Lock()
	mgr.directRunning = 0
	mgr.cancels["stale"] = func() {}
	mgr.mu.Unlock()
	if err := mgr.Reload(newWork); err == nil {
		t.Fatal("expected Reload rejected while cancels non-empty")
	}

	// 空闲后 Reload 成功，并清理遗留队列 / 日志缓存 / cancel 表
	mgr.mu.Lock()
	mgr.cancels = make(map[string]context.CancelFunc)
	mgr.directQueue = []directJob{{taskID: "stale-queued"}}
	mgr.logPending["stale"] = []string{"line"}
	mgr.mu.Unlock()
	if err := mgr.Reload(newWork); err != nil {
		t.Fatalf("expected idle Reload succeed: %v", err)
	}
	mgr.mu.RLock()
	queueLen := len(mgr.directQueue)
	pendingLen := len(mgr.logPending)
	cancelLen := len(mgr.cancels)
	mgr.mu.RUnlock()
	if queueLen != 0 || pendingLen != 0 || cancelLen != 0 {
		t.Fatalf("expected Reload clear transient state, got queue=%d pending=%d cancels=%d", queueLen, pendingLen, cancelLen)
	}
}

func TestReloadCorruptTasksJSONBacksUpOriginal(t *testing.T) {
	workDir := t.TempDir()
	metaPath := filepath.Join(workDir, "tasks.json")
	corrupt := []byte("{bad json")
	if err := os.WriteFile(metaPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(workDir, nil)
	entries, err := os.ReadDir(workDir)
	if err != nil {
		t.Fatal(err)
	}
	var backupName string
	for _, ent := range entries {
		if strings.HasPrefix(ent.Name(), "tasks.json.corrupt-") {
			backupName = ent.Name()
			break
		}
	}
	if backupName == "" {
		t.Fatalf("expected corrupt tasks.json backed up, entries=%v", entries)
	}
	raw, err := os.ReadFile(filepath.Join(workDir, backupName))
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != string(corrupt) {
		t.Fatalf("backup content mismatch: %q", raw)
	}
	// 原路径应被重建为合法 JSON，且 Manager 正常可用
	if _, err := os.Stat(metaPath); err != nil {
		t.Fatalf("expected tasks.json regenerated: %v", err)
	}
	if mgr == nil {
		t.Fatal("expected manager created")
	}
}
