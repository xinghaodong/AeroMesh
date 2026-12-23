package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDummyFiles(t *testing.T, dir string, pattern string, n int) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf(pattern, i)), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDepthmapProbeLifecycle(t *testing.T) {
	taskDir := t.TempDir()
	imgDir := filepath.Join(taskDir, "opensfm", "undistorted", "images")
	mvsDir := filepath.Join(taskDir, "opensfm", "undistorted", "openmvs")
	dmDir := filepath.Join(mvsDir, "depthmaps")

	writeDummyFiles(t, imgDir, "img_%04d.jpg", 20)
	if err := os.MkdirAll(dmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	probe := newDepthmapProbe(taskDir, 20)
	if got := probe.Poll(false, 0); got != "" {
		t.Fatalf("expected empty label before any dmap, got %q", got)
	}

	// Pass 1: plain depthmaps
	writeDummyFiles(t, dmDir, "depth%04d.dmap", 8)
	if got := probe.Poll(false, 0); got != "深度图估算 1/2: 8/20" {
		t.Fatalf("unexpected pass-1 label: %q", got)
	}

	// Geometric pass 1
	writeDummyFiles(t, dmDir, "depth%04d.dmap", 20)
	writeDummyFiles(t, dmDir, "depth%04d.geo.dmap", 15)
	if got := probe.Poll(false, 0); !strings.Contains(got, "几何优化第 1 轮: 15/20") {
		t.Fatalf("unexpected geo-pass-1 label: %q", got)
	}

	// Simulate OpenMVS clearing *.geo.dmap and starting pass 2
	for i := 0; i < 15; i++ {
		_ = os.Remove(filepath.Join(dmDir, fmt.Sprintf("depth%04d.geo.dmap", i)))
	}
	writeDummyFiles(t, dmDir, "depth%04d.geo.dmap", 3)
	if got := probe.Poll(false, 0); !strings.Contains(got, "几何优化第 2 轮: 3/20") {
		t.Fatalf("unexpected geo-pass-2 label: %q", got)
	}

	// Simulate clearing geo.dmap right before fusion completes
	for i := 0; i < 3; i++ {
		_ = os.Remove(filepath.Join(dmDir, fmt.Sprintf("depth%04d.geo.dmap", i)))
	}
	if got := probe.Poll(false, 0); got != "几何优化完成，正在融合稠密点云" {
		t.Fatalf("unexpected fusing label: %q", got)
	}

	// Simulate scene_dense.ply created
	if err := os.WriteFile(filepath.Join(mvsDir, "scene_dense.ply"), []byte("ply"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := probe.Poll(false, 0); got != "点云融合完成，正在过滤噪点" {
		t.Fatalf("unexpected post-fuse label: %q", got)
	}

	// Simulate filtered ply created
	if err := os.WriteFile(filepath.Join(mvsDir, "scene_dense_dense_filtered.ply"), []byte("ply"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := probe.Poll(false, 0); got != "点云过滤完成，准备生成网格" {
		t.Fatalf("unexpected filtered label: %q", got)
	}
}
