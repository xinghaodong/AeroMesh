package terrain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestCheckEnvMissingEngine(t *testing.T) {
	st := CheckEnv(context.Background(), "")
	if st.Ready {
		t.Fatal("expected Ready=false for empty engineRoot")
	}

	st = CheckEnv(context.Background(), t.TempDir())
	if st.Ready {
		t.Fatal("expected Ready=false when venv python is missing")
	}
}

func TestLoadExtent(t *testing.T) {
	dir := t.TempDir()
	want := ExtentMeta{
		Kind:       KindDTM,
		Bounds:     [4]float64{1, 2, 3, 4},
		MinZoom:    17,
		MaxZoom:    21,
		SnapZoom:   17,
		TileCount:  42,
		MeanHeight: 161.47,
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extent.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := LoadExtent(dir)
	if err != nil {
		t.Fatalf("LoadExtent failed: %v", err)
	}
	if got.Kind != want.Kind || got.TileCount != want.TileCount || got.MeanHeight != want.MeanHeight {
		t.Fatalf("unexpected meta: %+v", got)
	}
}

func TestGenerateForTaskUsesCachedOutputAndRejectsEmpty(t *testing.T) {
	emptyDir := t.TempDir()
	if _, err := GenerateForTask(context.Background(), emptyDir, emptyDir, GenerateOptions{}); err == nil {
		t.Fatal("expected error when no DEM files exist")
	}

	taskDir := t.TempDir()
	demDir := filepath.Join(taskDir, "odm_dem")
	tileDir := filepath.Join(taskDir, "terrain_tiles", "dtm")
	if err := os.MkdirAll(demDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tileDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(demDir, "dtm.tif"), []byte("placeholder"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tileDir, "layer.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	metaRaw, _ := json.Marshal(ExtentMeta{Kind: KindDTM, TileCount: 7, MaxZoom: 20})
	if err := os.WriteFile(filepath.Join(tileDir, "extent.json"), metaRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := GenerateForTask(context.Background(), t.TempDir(), taskDir, GenerateOptions{Force: false})
	if err != nil {
		t.Fatalf("expected cached output to succeed without python, got: %v", err)
	}
	if res.DTM == nil || res.DTM.TileCount != 7 {
		t.Fatalf("unexpected cached result: %+v", res)
	}
}
