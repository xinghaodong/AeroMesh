// 文件说明：engine 包单元测试。
// 核心职责：测试便携引擎 Python 虚拟环境重定位、纯净环境变量生成，以及 active.json 目录发现（含跳过隐藏目录逻辑）。

package engine

import (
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
	for _, forbidden := range []string{"PYTHONPATH=", "GDAL_DATA=", "PROJ_LIB="} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("clean env leaked %s:\n%s", forbidden, joined)
		}
	}
	if !strings.Contains(joined, "ODM_3D_TILES_KTX2_THREADS=12") {
		t.Fatalf("missing ktx2 threads override in clean env")
	}
}

func TestValidateAndDiscoverPortableEngineRoot(t *testing.T) {
	tmp := t.TempDir()
	enginesDir := filepath.Join(tmp, "engines")
	verDir := filepath.Join(enginesDir, "v3.8.7-win64")

	files := []string{
		filepath.Join(verDir, "odx", "win32env.bat"),
		filepath.Join(verDir, "odx", "run.py"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "PoissonRecon.exe"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "Obj2Tiles.exe"),
		filepath.Join(verDir, "odx", "SuperBuild", "install", "bin", "ktx.dll"),
		filepath.Join(verDir, "nodeodx", "nodeodx.exe"),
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
