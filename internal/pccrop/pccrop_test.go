package pccrop

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindSourceLAZ(t *testing.T) {
	dir := t.TempDir()
	if got := FindSourceLAZ(dir); got != "" {
		t.Fatalf("expected empty, got %s", got)
	}
	laz := filepath.Join(dir, "odm_georeferencing", "odm_georeferenced_model.laz")
	if err := os.MkdirAll(filepath.Dir(laz), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(laz, []byte("laz"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := FindSourceLAZ(dir); got != laz {
		t.Fatalf("expected %s, got %s", laz, got)
	}
}
