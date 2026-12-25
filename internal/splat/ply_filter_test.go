package splat

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
)

type testSplatVert struct {
	x, y, z       float32
	opacity       float32
	s0, s1, s2    float32
}

func writeTestGaussianPLY(t *testing.T, path string, verts []testSplatVert) {
	t.Helper()
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "ply\nformat binary_little_endian 1.0\nelement vertex %d\n", len(verts))
	for _, prop := range []string{"x", "y", "z", "opacity", "scale_0", "scale_1", "scale_2"} {
		fmt.Fprintf(&buf, "property float %s\n", prop)
	}
	buf.WriteString("end_header\n")
	for _, v := range verts {
		for _, f := range []float32{v.x, v.y, v.z, v.opacity, v.s0, v.s1, v.s2} {
			_ = binary.Write(&buf, binary.LittleEndian, f)
		}
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFilterPLYOutliersRemovesFloatersAndOversized(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "raw.ply")
	dst := filepath.Join(dir, "filtered.ply")

	verts := []testSplatVert{
		// 正常地面点（高程 160m，高透明度，小尺度）
		{x: -10, y: -5, z: 160, opacity: 2.0, s0: -1.0, s1: -1.0, s2: -2.0},
		{x: 20, y: 15, z: 168, opacity: 1.5, s0: 0.0, s1: 0.5, s2: -1.0},
		// 飞到地下 2.1km 的离群飞点
		{x: 0, y: 0, z: -2167, opacity: 2.0, s0: 0.0, s1: 0.0, s2: 0.0},
		// 低透明度雾点（logit -5 ≈ alpha 0.0067 < 0.05）
		{x: 5, y: 5, z: 162, opacity: -5.0, s0: 0.0, s1: 0.0, s2: 0.0},
		// 超大尺度雾块（exp(4.0) ≈ 54.6m > 8m）
		{x: 5, y: 5, z: 163, opacity: 2.0, s0: 4.0, s1: 0.0, s2: 0.0},
		// NaN 点
		{x: float32(math.NaN()), y: 0, z: 160, opacity: 2.0, s0: 0.0, s1: 0.0, s2: 0.0},
	}
	writeTestGaussianPLY(t, src, verts)

	rec := Reconstruction{
		Points: map[string]Point{
			"1": {Coordinates: [3]float64{-40, -40, 156}},
			"2": {Coordinates: [3]float64{40, 40, 173}},
		},
	}
	scene, ok := ComputeReconstructionBounds(rec)
	if !ok {
		t.Fatal("expected valid scene bounds")
	}
	opts := BuildSplatClipOptions(scene)
	stats, err := FilterPLYOutliers(src, dst, opts)
	if err != nil {
		t.Fatalf("FilterPLYOutliers failed: %v", err)
	}
	if stats.Total != 6 || stats.Kept != 2 {
		t.Fatalf("unexpected filter counts: %+v", stats)
	}
	if stats.DroppedOutside != 1 || stats.DroppedOpacity != 1 || stats.DroppedScale != 1 || stats.DroppedInvalid != 1 {
		t.Fatalf("unexpected drop breakdown: %+v", stats)
	}

	bounds, err := ReadPLYBounds(dst)
	if err != nil {
		t.Fatalf("ReadPLYBounds on filtered PLY failed: %v", err)
	}
	if bounds.Count != 2 || bounds.Min[2] < 159 || bounds.Max[2] > 169 {
		t.Fatalf("unexpected kept bounds: %+v", bounds)
	}
}
