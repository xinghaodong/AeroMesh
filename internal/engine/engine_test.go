// 文件说明：engine 包单元测试。
// 核心职责：测试便携引擎 Python 虚拟环境重定位、纯净环境变量生成，以及 active.json 目录发现（含跳过隐藏目录逻辑）。

package engine

import (
	"aeromesh/internal/nodeodx"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRelocateODXVenvAndCleanEnv(t *testing.T) {
	tmp := t.TempDir()
	odxDir := filepath.Join(tmp, "odx")
	workDir := filepath.Join(tmp, "workspace")

	if err := RelocateODXVenv(odxDir); err != nil {
		t.Fatalf("RelocateODXVenv failed: %v", err)
	}

	pyvenvRaw, err := os.ReadFile(filepath.Join(odxDir, "venv", "pyvenv.cfg"))
	if err != nil {
		t.Fatalf("read pyvenv.cfg failed: %v", err)
	}
	if !strings.Contains(string(pyvenvRaw), filepath.Join(odxDir, "venv", "Scripts")) {
		t.Fatalf("unexpected pyvenv.cfg: %s", string(pyvenvRaw))
	}

	cv2Raw, err := os.ReadFile(filepath.Join(odxDir, "venv", "Lib", "site-packages", "cv2", "config.py"))
	if err != nil {
		t.Fatalf("read config.py failed: %v", err)
	}
	if !strings.Contains(string(cv2Raw), filepath.Join(odxDir, "SuperBuild", "install", "bin")) {
		t.Fatalf("unexpected config.py: %s", string(cv2Raw))
	}

	// Pollute host environment intentionally and verify BuildCleanEnv drops host leaks.
	t.Setenv("PYTHONPATH", "/should/not/leak")
	t.Setenv("GDAL_DATA", "/bad/gdal")
	t.Setenv("PROJ_LIB", "/bad/proj")

	env, err := BuildCleanEnv(odxDir, workDir, 12)
	if err != nil {
		t.Fatalf("BuildCleanEnv failed: %v", err)
	}
	joined := strings.Join(env, "\n")
	for _, forbidden := range []string{"PYTHONPATH=", "/bad/gdal", "/bad/proj", "/should/not/leak"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("clean env leaked %s:\n%s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "GDAL_DATA="+filepath.Join(odxDir, "venv", "Lib", "site-packages", "osgeo", "data", "gdal")) {
		t.Fatalf("expected portable GDAL_DATA pointing inside odxDir:\n%s", joined)
	}
	if !strings.Contains(joined, "PROJ_LIB="+filepath.Join(odxDir, "venv", "Lib", "site-packages", "rasterio", "proj_data")) {
		t.Fatalf("expected portable PROJ_LIB pointing inside odxDir:\n%s", joined)
	}
	if !strings.Contains(joined, "ODM_3D_TILES_KTX2_THREADS=12") {
		t.Fatalf("missing ktx2 threads override in clean env")
	}

	defaultEnv, err := BuildCleanEnv(odxDir, workDir, 0)
	if err != nil {
		t.Fatalf("BuildCleanEnv(default) failed: %v", err)
	}
	if !strings.Contains(strings.Join(defaultEnv, "\n"), "ODM_3D_TILES_KTX2_THREADS=1") {
		t.Fatalf("expected default ktx2 threads=1 in clean env")
	}
}

func TestSyncNodeODXTasksDumpProtectsExistingDirs(t *testing.T) {
	dataDir := t.TempDir()
	keepUUID := "f94a68f0-fa4a-42d1-97af-f764b39a673c"
	staleUUID := "11111111-1111-1111-1111-111111111111"
	if err := os.MkdirAll(filepath.Join(dataDir, keepUUID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dataDir, "not-a-uuid"), 0o755); err != nil {
		t.Fatal(err)
	}
	staleDump := `[{"uuid":"` + staleUUID + `","status":{"code":40},"dateCreated":1}]`
	if err := os.WriteFile(filepath.Join(dataDir, "tasks.json"), []byte(staleDump), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := SyncNodeODXTasksDump(dataDir); err != nil {
		t.Fatalf("SyncNodeODXTasksDump failed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.Contains(text, keepUUID) {
		t.Fatalf("expected %s to be protected in tasks.json, got:\n%s", keepUUID, text)
	}
	if strings.Contains(text, staleUUID) {
		t.Fatalf("expected missing dir %s to be pruned from tasks.json, got:\n%s", staleUUID, text)
	}
	if strings.Contains(text, "not-a-uuid") {
		t.Fatalf("expected non-UUID dir to be ignored, got:\n%s", text)
	}
}

func TestBindAndDetachWorkspaceJunctionsPreserveTarget(t *testing.T) {
	tmp := t.TempDir()
	nodeodxDir := filepath.Join(tmp, "nodeodx")
	dataDir := filepath.Join(tmp, "work", "data")
	tmpDir := filepath.Join(tmp, "work", "tmp")
	_ = os.MkdirAll(nodeodxDir, 0o755)
	_ = os.MkdirAll(dataDir, 0o755)
	_ = os.MkdirAll(tmpDir, 0o755)

	sentinel := filepath.Join(dataDir, "keep.txt")
	if err := os.WriteFile(sentinel, []byte("precious"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := BindWorkspaceJunctions(nodeodxDir, dataDir, tmpDir); err != nil {
		t.Fatalf("BindWorkspaceJunctions failed: %v", err)
	}
	DetachWorkspaceJunctions(nodeodxDir)
	if err := os.RemoveAll(nodeodxDir); err != nil {
		t.Fatalf("RemoveAll(nodeodxDir) failed: %v", err)
	}
	got, err := os.ReadFile(sentinel)
	if err != nil || string(got) != "precious" {
		t.Fatalf("target data was lost after detach+RemoveAll: err=%v got=%q", err, string(got))
	}
}

func TestValidateAndDiscoverPortableEngineRoot(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	verDir := filepath.Join(enginesDir, "v3.8.7-win64")

	files := []string{
		filepath.Join(verDir, "odx", "run.py"),
		filepath.Join(verDir, "odx", "venv", "Scripts", "python.exe"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "PoissonRecon.exe"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "Obj2Tiles.exe"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "ktx.dll"),
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("stub"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	found := DiscoverEngineRoot(enginesDir, "")
	if found != verDir {
		t.Fatalf("expected DiscoverEngineRoot=%s, got %s", verDir, found)
	}

	// Verify active.json priority overrides directory sort order
	olderDir := filepath.Join(enginesDir, "v3.8.6-win64")
	for _, f := range files {
		rel, _ := filepath.Rel(verDir, f)
		dst := filepath.Join(olderDir, rel)
		_ = os.MkdirAll(filepath.Dir(dst), 0o755)
		_ = os.WriteFile(dst, []byte("stub"), 0o644)
	}
	if err := SaveActivePointer(enginesDir, ActivePointer{Current: "v3.8.6-win64", Previous: "v3.8.7-win64"}); err != nil {
		t.Fatal(err)
	}
	if got := DiscoverEngineRoot(enginesDir, ""); got != olderDir {
		t.Fatalf("expected active.json Current=%s, got %s", olderDir, got)
	}
}

func TestBuildODXCLIArgsAndDirectProgress(t *testing.T) {
	args := BuildODXCLIArgs([]nodeodx.TaskOption{
		{Name: "3d-tiles", Value: true},
		{Name: "skip-report", Value: false},
		{Name: "split", Value: 250},
		{Name: "crop", Value: 2.5},
		{Name: "feature-quality", Value: "high"},
		{Name: "boundary", Value: "   "},
	})
	joined := strings.Join(args, " ")
	for _, want := range []string{"--3d-tiles", "--split 250", "--crop 2.5", "--feature-quality high"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected %q in CLI args %q", want, joined)
		}
	}
	if strings.Contains(joined, "skip-report") || strings.Contains(joined, "boundary") {
		t.Fatalf("unexpected false/empty flags in %q", joined)
	}
	if p := estimateStageProgress("INFO: Running odm_meshing stage"); p != 60 {
		t.Fatalf("expected stage progress 60, got %v", p)
	}
}

func TestVersionNameWhitelistAndPointerSanitize(t *testing.T) {
	for _, bad := range []string{"", ".", "..", "../x", ".downloads", "a/b", `a\b`, "active.json", "engine.json", "v 1"} {
		if IsValidVersionName(bad) {
			t.Fatalf("expected %q invalid", bad)
		}
	}
	for _, good := range []string{"v3.8.7-win64", "3.8.7-a", "1.0.0-brush.f0c682c", "v1.2.3+build.4"} {
		if !IsValidVersionName(good) {
			t.Fatalf("expected %q valid", good)
		}
	}

	enginesDir := t.TempDir()
	raw := []byte(`{"current":"../outside","previous":"v3.8.6-win64"}`)
	if err := os.WriteFile(filepath.Join(enginesDir, "active.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	ptr, err := LoadActivePointer(enginesDir)
	if err != nil {
		t.Fatal(err)
	}
	if ptr.Current != "" || ptr.Previous != "v3.8.6-win64" {
		t.Fatalf("expected invalid current filtered, got %+v", ptr)
	}
	if err := SaveActivePointer(enginesDir, ActivePointer{Current: "../evil"}); err == nil {
		t.Fatal("expected SaveActivePointer reject traversal version")
	}
}

func TestRelocateODXVenvDoesNotBreakOnQuotesInPath(t *testing.T) {
	base := t.TempDir()
	odxDir := filepath.Join(base, "engine'''dir", "odx")
	if err := RelocateODXVenv(odxDir); err != nil {
		t.Fatalf("RelocateODXVenv failed on path with quotes: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(odxDir, "venv", "Lib", "site-packages", "cv2", "config-3.12.py"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "r'''") {
		t.Fatalf("expected config-3.12.py no longer uses triple-single-quote literal: %s", raw)
	}
	if !strings.Contains(string(raw), `r"`) {
		t.Fatalf("expected raw double-quoted literal in config-3.12.py: %s", raw)
	}
}
