package main

import (
	"aeromesh/internal/config"
	"aeromesh/internal/tasks"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestAppTaskSinkDetectFinishedTransitions(t *testing.T) {
	sink := &appTaskSink{
		lastStatus: map[string]tasks.TaskState{
			"done-old":  tasks.StateCompleted,
			"run-1":     tasks.StateRunning,
			"cancel-1":  tasks.StateRunning,
			"failing-1": tasks.StateQueued,
		},
	}

	got, justCompleted := sink.detectFinishedTransitions([]tasks.TaskRecord{
		{ID: "done-old", Name: "历史任务", Status: tasks.StateCompleted},
		{ID: "cold-boot-done", Name: "启动已有", Status: tasks.StateCompleted},
		{ID: "run-1", Name: "测区A", Status: tasks.StateCompleted, Has3DTiles: true},
		{ID: "cancel-1", Name: "取消任务", Status: tasks.StateCanceled},
		{ID: "failing-1", Name: "测区B", Status: tasks.StateFailed, Error: "disk full"},
	})

	if len(got) != 3 {
		t.Fatalf("expected 3 transitions, got %d (%+v)", len(got), got)
	}
	if got[0].ID != "cold-boot-done" || got[1].ID != "run-1" || got[2].ID != "failing-1" {
		t.Fatalf("unexpected transitioned tasks: %+v", got)
	}
	if len(justCompleted) != 1 || justCompleted[0].ID != "run-1" {
		t.Fatalf("expected only run-1 in justCompleted, got %+v", justCompleted)
	}

	// Second snapshot with identical terminal states must not re-notify or auto-start.
	again, againCompleted := sink.detectFinishedTransitions([]tasks.TaskRecord{
		{ID: "done-old", Name: "历史任务", Status: tasks.StateCompleted},
		{ID: "cold-boot-done", Name: "启动已有", Status: tasks.StateCompleted},
		{ID: "run-1", Name: "测区A", Status: tasks.StateCompleted, Has3DTiles: true},
		{ID: "cancel-1", Name: "取消任务", Status: tasks.StateCanceled},
		{ID: "failing-1", Name: "测区B", Status: tasks.StateFailed, Error: "disk full"},
	})
	if len(again) != 0 || len(againCompleted) != 0 {
		t.Fatalf("expected 0 duplicate transitions, got finished=%d completed=%d", len(again), len(againCompleted))
	}

	if !isOpenSfMOnlyTask(tasks.TaskRecord{CustomOptions: map[string]any{"end-with": "opensfm"}}) {
		t.Fatal("expected end-with=opensfm to be detected")
	}
	if isOpenSfMOnlyTask(tasks.TaskRecord{CustomOptions: map[string]any{"end-with": "odm_postprocess"}}) {
		t.Fatal("expected end-with=odm_postprocess not to match opensfm-only")
	}
}

func TestBuildTaskNotificationContent(t *testing.T) {
	title, body := buildTaskNotificationContent(tasks.TaskRecord{
		Name:          "测试1",
		Status:        tasks.StateCompleted,
		Has3DTiles:    true,
		HasDSM:        true,
		HasOrthophoto: true,
	})
	if title != "建模完成：测试1" {
		t.Fatalf("unexpected title: %q", title)
	}
	if body != "已生成：3D Tiles、DSM、正射 DOM" {
		t.Fatalf("unexpected body: %q", body)
	}

	failTitle, failBody := buildTaskNotificationContent(tasks.TaskRecord{
		Name:   "测试2",
		Status: tasks.StateFailed,
		Error:  strings.Repeat("错", 150),
	})
	if failTitle != "建模失败：测试2" {
		t.Fatalf("unexpected fail title: %q", failTitle)
	}
	if !strings.HasSuffix(failBody, "...") || len([]rune(failBody)) != 123 {
		t.Fatalf("expected truncated error body of 123 runes, got len=%d (%q)", len([]rune(failBody)), failBody)
	}
}

func TestBuildQuitConfirmMessage(t *testing.T) {
	if got := buildQuitConfirmMessage(0, 0, false); got != "确定要退出 AeroMesh 吗？" {
		t.Fatalf("unexpected empty message: %q", got)
	}
	got := buildQuitConfirmMessage(2, 1, true)
	if !strings.Contains(got, "2 个建模任务") || !strings.Contains(got, "1 个地形切片任务") || !strings.Contains(got, "1 个引擎下载/安装任务") {
		t.Fatalf("unexpected active work message: %q", got)
	}
}

func TestNotificationThreadID(t *testing.T) {
	got := notificationThreadID("aeromesh-tasks")
	if runtime.GOOS == "windows" {
		if got != "" {
			t.Fatalf("expected empty ThreadID on windows to avoid malformed Wails toast header, got %q", got)
		}
	} else if got != "aeromesh-tasks" {
		t.Fatalf("expected ThreadID to be preserved on %s, got %q", runtime.GOOS, got)
	}
}

func TestResolveOfflineZipManifest(t *testing.T) {
	dir := t.TempDir()
	manifest := `{
		"schemaVersion": 1,
		"version": "3.8.7-aeromesh.4",
		"engineType": "odx",
		"sha256": "117ef2a6c38fd69307dcf29cf7d98467fbe055bb54385cf26012b3d6241a0a26",
		"urls": ["https://github.com/xinghaodong/AeroMesh/releases/download/engine-3.8.7-aeromesh.4/aeromesh-engine-windows-amd64-3.8.7-aeromesh.4.zip"]
	}`
	if err := os.WriteFile(filepath.Join(dir, "engine-manifest.json"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}

	// Matching zip uses directory manifest version and SHA.
	v4Zip := filepath.Join(dir, "aeromesh-engine-windows-amd64-3.8.7-aeromesh.4.zip")
	ver, sha, _, engType, _ := resolveOfflineZipManifest(v4Zip)
	if ver != "3.8.7-aeromesh.4" || sha != "117ef2a6c38fd69307dcf29cf7d98467fbe055bb54385cf26012b3d6241a0a26" || engType != "odx" {
		t.Fatalf("expected matched manifest for .4 zip, got ver=%q sha=%q engType=%q", ver, sha, engType)
	}

	// Older zip in same directory ignores mismatched .4 manifest and infers clean version.
	v3Zip := filepath.Join(dir, "aeromesh-engine-windows-amd64-3.8.7-aeromesh.3.zip")
	ver, sha, _, _, _ = resolveOfflineZipManifest(v3Zip)
	if ver != "3.8.7-aeromesh.3" || sha != "" {
		t.Fatalf("expected mismatched dir manifest to be skipped for .3 zip, got ver=%q sha=%q", ver, sha)
	}

	// Per-file companion manifest takes precedence.
	v3Manifest := `{"version": "3.8.7-aeromesh.3", "engineType": "odx", "sha256": "cbd86f34"}`
	if err := os.WriteFile(v3Zip+".manifest.json", []byte(v3Manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	ver, sha, _, _, _ = resolveOfflineZipManifest(v3Zip)
	if ver != "3.8.7-aeromesh.3" || sha != "cbd86f34" {
		t.Fatalf("expected per-file manifest to match, got ver=%q sha=%q", ver, sha)
	}
}

func TestCollectImagesSubdirsDuplicatesAndNonPhotos(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(rel, content string) string {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	p1 := mustWrite("flight1/DJI_0001.JPG", "a")
	p2 := mustWrite("flight2/dji_0001.jpg", "b")
	p3 := mustWrite("flight2/正射 样本.JPEG", "c")
	p4 := mustWrite("misc/top.png", "d")
	p5 := mustWrite("misc/dem.tif", "e")
	p6 := mustWrite("misc/extra.TIFF", "f")
	// Non-photos and hidden/macOS metadata dirs must be ignored
	mustWrite("flight1/readme.txt", "x")
	mustWrite("flight1/meta.xml", "x")
	mustWrite("flight1/video.mp4", "x")
	mustWrite("flight1/.DS_Store", "x")
	mustWrite(".hidden/ignored.jpg", "x")
	mustWrite("__MACOSX/._DJI_0001.JPG", "x")

	got, err := collectImages(root)
	if err != nil {
		t.Fatalf("collectImages failed: %v", err)
	}
	want := []string{p1, p2, p3, p4, p5, p6}
	if len(got) != len(want) {
		t.Fatalf("expected %d images, got %d: %v", len(want), len(got), got)
	}
	seen := make(map[string]bool, len(got))
	for _, p := range got {
		seen[p] = true
	}
	for _, w := range want {
		if !seen[w] {
			t.Fatalf("expected %s to be collected, got %v", w, got)
		}
	}
}

func TestInstallVCRedistRestrictsPathToEngineRedist(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	if err := os.MkdirAll(enginesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	a := &App{cfg: config.AppConfig{EnginesDir: enginesDir}}

	outside := filepath.Join(tmp, "evil.exe")
	if err := os.WriteFile(outside, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.InstallVCRedist(outside); err == nil {
		t.Fatal("expected executable outside enginesDir rejected")
	}

	renamed := filepath.Join(enginesDir, "v3.8.7", "redist", "evil.exe")
	if err := os.MkdirAll(filepath.Dir(renamed), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(renamed, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.InstallVCRedist(renamed); err == nil {
		t.Fatal("expected non vc_redist.x64.exe filename rejected")
	}

	if err := a.InstallVCRedist(filepath.Join(enginesDir, "..", "engines", "v3.8.7", "redist", "vc_redist.x64.exe")); err == nil {
		t.Fatal("expected missing vc_redist file rejected")
	}
}
