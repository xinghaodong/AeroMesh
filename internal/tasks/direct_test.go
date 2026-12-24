package tasks

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/nodeodx"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeDirectRunner struct {
	mu          sync.Mutex
	lastUUID    string
	lastOpts    []nodeodx.TaskOption
	srcImg      string
	sawHardlink bool
}

func (f *fakeDirectRunner) RunTask(_ context.Context, taskUUID, dataDir string, options []nodeodx.TaskOption, _ int, onLog func(string), onProgress func(engine.ProgressUpdate)) error {
	f.mu.Lock()
	f.lastUUID = taskUUID
	f.lastOpts = options
	srcImg := f.srcImg
	f.mu.Unlock()

	if srcImg != "" {
		dstImg := filepath.Join(dataDir, taskUUID, "images", filepath.Base(srcImg))
		fi1, err1 := os.Stat(srcImg)
		fi2, err2 := os.Stat(dstImg)
		if err1 == nil && err2 == nil && os.SameFile(fi1, fi2) {
			f.mu.Lock()
			f.sawHardlink = true
			f.mu.Unlock()
		}
	}

	if onLog != nil {
		onLog("INFO: Running opensfm stage")
	}
	if onProgress != nil {
		onProgress(engine.ProgressUpdate{Percent: 55, Stage: "特征提取与空三解算"})
	}
	modelDir := filepath.Join(dataDir, taskUUID, "3d_tiles", "model")
	if err := os.MkdirAll(modelDir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(modelDir, "tileset.json"), []byte("{}"), 0o644)
}

func TestEnqueueDirectHardlinkAndComplete(t *testing.T) {
	workDir := t.TempDir()
	photoDir := filepath.Join(workDir, "photos")
	if err := os.MkdirAll(photoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	img1 := filepath.Join(photoDir, "DJI_0001.jpg")
	if err := os.WriteFile(img1, []byte("fake-jpeg"), 0o644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeDirectRunner{srcImg: img1}
	mgr := NewManager(workDir, &spySink{})
	mgr.SetMaxParallel(2)

	schema := EnrichOptions(FallbackRawOptions())
	rec, err := mgr.EnqueueDirect(runner, "直连测试", photoDir, "fine", []string{img1}, 12, 8, map[string]any{
		"split": 15,
	}, schema)
	if err != nil {
		t.Fatalf("EnqueueDirect failed: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		got, ok := mgr.Get(rec.ID)
		if ok && got.Status == StateCompleted {
			if !got.Has3DTiles {
				t.Fatalf("expected Has3DTiles=true, got %+v", got)
			}
			// Verify hardlink existed during RunTask without copying bytes.
			runner.mu.Lock()
			sawHardlink := runner.sawHardlink
			runner.mu.Unlock()
			if !sawHardlink {
				t.Fatalf("expected zero-copy hardlink (os.SameFile) during RunTask")
			}
			// Verify intermediate images copy was auto-cleaned on success while source photo remains intact.
			if _, err := os.Stat(filepath.Join(got.OutputDir, "images")); !os.IsNotExist(err) {
				t.Fatalf("expected intermediate images dir to be auto-cleaned after completion")
			}
			if _, err := os.Stat(img1); err != nil {
				t.Fatalf("expected original source photo to stay untouched: %v", err)
			}
			logs := strings.Join(mgr.Logs(rec.ID), "\n")
			if !strings.Contains(logs, "硬链接") || !strings.Contains(logs, "opensfm") || !strings.Contains(logs, "已自动清理") {
				t.Fatalf("expected hardlink, stage, and cleanup logs, got:\n%s", logs)
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for direct task completion: %+v", mgr.List())
}

func TestPrepareTaskImagesDuplicateAndSanitize(t *testing.T) {
	srcRoot := t.TempDir()
	dstDir := filepath.Join(t.TempDir(), "images")
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeSrc := func(rel, content string) string {
		p := filepath.Join(srcRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	sources := []string{
		writeSrc("subA/DJI_0001.JPG", "photo-a"),
		writeSrc("subB/dji_0001.jpg", "photo-b"),
		writeSrc("subC/DJI_0001.jpg", "photo-c"),
		writeSrc("subD/中文 照片.JPG", "photo-cn"),
	}

	linked, copied, err := prepareTaskImages(context.Background(), dstDir, sources, nil)
	if err != nil {
		t.Fatalf("prepareTaskImages failed: %v", err)
	}
	if linked+copied != len(sources) {
		t.Fatalf("expected %d imported images, got linked=%d copied=%d", len(sources), linked, copied)
	}

	entries, err := os.ReadDir(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(sources) {
		t.Fatalf("expected %d distinct files in images/, got %d", len(sources), len(entries))
	}

	contents := make(map[string]bool, len(entries))
	for _, ent := range entries {
		name := ent.Name()
		for _, r := range name {
			if r > 127 {
				t.Fatalf("expected ASCII-sanitized filename, got %q", name)
			}
		}
		b, err := os.ReadFile(filepath.Join(dstDir, name))
		if err != nil {
			t.Fatal(err)
		}
		contents[string(bytes.TrimSpace(b))] = true
	}
	for _, want := range []string{"photo-a", "photo-b", "photo-c", "photo-cn"} {
		if !contents[want] {
			t.Fatalf("missing content %q after duplicate import (got %+v)", want, contents)
		}
	}
}

func TestShouldEmitDepthmapHeartbeat(t *testing.T) {
	if shouldEmitDepthmapHeartbeat("", "", 2*time.Minute) {
		t.Fatal("empty detail must not emit heartbeat")
	}
	if !shouldEmitDepthmapHeartbeat("深度图估算 1/2: 10/974", "", 0) {
		t.Fatal("first non-empty detail must emit heartbeat")
	}
	if shouldEmitDepthmapHeartbeat("深度图估算 1/2: 10/974", "深度图估算 1/2: 10/974", 2*time.Minute) {
		t.Fatal("identical detail within 4 minutes must not emit duplicate heartbeat")
	}
	if !shouldEmitDepthmapHeartbeat("几何优化完成，正在融合稠密点云", "几何优化完成，正在融合稠密点云", 4*time.Minute) {
		t.Fatal("frozen detail for >=4 minutes must emit keepalive heartbeat")
	}
	if shouldEmitDepthmapHeartbeat("深度图估算 1/2: 20/974", "深度图估算 1/2: 10/974", 15*time.Second) {
		t.Fatal("minor change within 60s must not spam console")
	}
	if !shouldEmitDepthmapHeartbeat("深度图估算 1/2: 50/974", "深度图估算 1/2: 10/974", 60*time.Second) {
		t.Fatal("changed detail after 60s must emit heartbeat")
	}
	if !shouldEmitDepthmapHeartbeat("深度图 1/2: 974/974 · 几何优化第 1 轮: 1/974", "深度图估算 1/2: 974/974", 5*time.Second) {
		t.Fatal("entering geometric consistency milestone must emit immediately")
	}
	if !shouldEmitDepthmapHeartbeat("点云融合完成，正在过滤噪点", "几何优化完成，正在融合稠密点云", 5*time.Second) {
		t.Fatal("entering filtering milestone must emit immediately")
	}
}
