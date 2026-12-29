package tasks

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanupIntermediateArtifacts(t *testing.T) {
	dir := t.TempDir()

	// Deliverables & metadata that MUST survive
	mustKeep := []string{
		filepath.Join("3d_tiles", "model", "tileset.json"),
		filepath.Join("odm_dem", "dsm.tif"),
		filepath.Join("odm_dem", "dtm.tif"),
		filepath.Join("odm_orthophoto", "odm_orthophoto.tif"),
		filepath.Join("terrain_tiles", "dtm", "layer.json"),
		filepath.Join("odm_report", "report.pdf"),
		"task_output.txt",
		"benchmark.txt",
		"options.json",
		"boundary.geojson",
		"clip.json",
		// 不在中间产物黑名单内的未知/用户文件必须保留
		"user-notes.txt",
		filepath.Join("future_engine_output", "result.bin"),
		filepath.Join("custom_scripts", "check.py"),
	}
	for _, rel := range mustKeep {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Intermediates that MUST be deleted
	mustRemove := []string{
		filepath.Join("opensfm", "undistorted", "images", "a.jpg"),
		filepath.Join("images", "a.jpg"),
		filepath.Join("odm_meshing", "odm_mesh.ply"),
		filepath.Join("odm_texturing", "model.obj"),
		filepath.Join("odm_texturing_25d", "model.obj"),
		filepath.Join("odm_filterpoints", "point_cloud.ply"),
		filepath.Join("submodels", "submodel_0000", "3d_tiles", "model", "tileset.json"),
		"all.zip",
	}
	for _, rel := range mustRemove {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res, err := CleanupIntermediateArtifacts(dir, CleanupOptions{})
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if len(res.RemovedEntries) != 8 || res.ReclaimedBytes != 80 {
		t.Fatalf("unexpected cleanup result: %+v", res)
	}

	for _, rel := range mustKeep {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("expected kept file %s to exist: %v", rel, err)
		}
	}
	for _, rel := range mustRemove {
		top := filepath.Join(dir, filepath.Dir(rel))
		if filepath.Dir(rel) == "." {
			top = filepath.Join(dir, rel)
		}
		if _, err := os.Stat(top); !os.IsNotExist(err) {
			t.Fatalf("expected intermediate %s to be removed", rel)
		}
	}
}

func TestCleanupPreservesOpenSfMSplatMetadata(t *testing.T) {
	dir := t.TempDir()

	keepOpenSfM := []string{
		filepath.Join("opensfm", "reconstruction.json"),
		filepath.Join("opensfm", "reference_lla.json"),
		filepath.Join("opensfm", "reconstruction.topocentric.json"),
	}
	for _, rel := range keepOpenSfM {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	dropOpenSfM := []string{
		filepath.Join("opensfm", "undistorted", "images", "a.jpg"),
		filepath.Join("opensfm", "features", "a.jpg.features.npz"),
		filepath.Join("opensfm", "matches", "matches.pkl"),
		filepath.Join("opensfm", "tracks.csv"),
	}
	for _, rel := range dropOpenSfM {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res, err := CleanupIntermediateArtifacts(dir, CleanupOptions{})
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if len(res.RemovedEntries) != 4 || res.ReclaimedBytes != 40 {
		t.Fatalf("unexpected cleanup result: %+v", res)
	}

	for _, rel := range keepOpenSfM {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Fatalf("expected OpenSfM metadata %s to survive: %v", rel, err)
		}
	}
	for _, rel := range dropOpenSfM {
		if _, err := os.Stat(filepath.Join(dir, rel)); !os.IsNotExist(err) {
			t.Fatalf("expected OpenSfM intermediate %s to be deleted", rel)
		}
	}
}

func TestCleanupKeepSourceMesh(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{
		filepath.Join("odm_texturing", "odm_textured_model_geo.obj"),
		filepath.Join("odm_25dtexturing", "odm_textured_model_geo.obj"),
		filepath.Join("odm_meshing", "odm_mesh.ply"),
	} {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res, err := CleanupIntermediateArtifacts(dir, CleanupOptions{KeepSourceMesh: true})
	if err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if len(res.RemovedEntries) != 1 || res.RemovedEntries[0] != "odm_meshing" {
		t.Fatalf("expected only odm_meshing removed, got %+v", res.RemovedEntries)
	}
	for _, keep := range []string{"odm_texturing", "odm_25dtexturing"} {
		if _, err := os.Stat(filepath.Join(dir, keep)); err != nil {
			t.Fatalf("expected %s to survive when KeepSourceMesh=true: %v", keep, err)
		}
	}
}
