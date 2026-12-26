package meshcrop

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindSourceMeshOBJ(t *testing.T) {
	dir := t.TempDir()
	if got := FindSourceMeshOBJ(dir); got != "" {
		t.Fatalf("expected empty, got %s", got)
	}

	// Fallback to odm_25dtexturing
	p25 := filepath.Join(dir, "odm_25dtexturing", "odm_textured_model_geo.obj")
	if err := os.MkdirAll(filepath.Dir(p25), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p25, []byte("v 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FindSourceMeshOBJ(dir); got != p25 {
		t.Fatalf("expected %s, got %s", p25, got)
	}

	// Prefer odm_texturing over odm_25dtexturing
	p3d := filepath.Join(dir, "odm_texturing", "odm_textured_model_geo.obj")
	if err := os.MkdirAll(filepath.Dir(p3d), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p3d, []byte("v 0 0 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FindSourceMeshOBJ(dir); got != p3d {
		t.Fatalf("expected %s, got %s", p3d, got)
	}
}
