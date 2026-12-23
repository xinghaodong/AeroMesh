package tasks

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/nodeodx"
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
