package splat

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectPLYSHDegree(t *testing.T) {
	cases := []struct {
		name      string
		restCount int
		want      int
	}{
		{"SH0", 0, 0},
		{"SH1", 9, 1},
		{"SH2", 24, 2},
		{"SH3", 45, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var sb strings.Builder
			sb.WriteString("ply\nformat binary_little_endian 1.0\nelement vertex 1\n")
			sb.WriteString("property float x\nproperty float y\nproperty float z\n")
			sb.WriteString("property float f_dc_0\nproperty float f_dc_1\nproperty float f_dc_2\n")
			for i := 0; i < tc.restCount; i++ {
				fmt.Fprintf(&sb, "property float f_rest_%d\n", i)
			}
			sb.WriteString("end_header\n")
			p := filepath.Join(t.TempDir(), tc.name+".ply")
			if err := os.WriteFile(p, []byte(sb.String()), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := DetectPLYSHDegree(p); got != tc.want {
				t.Fatalf("restCount=%d: want SH%d, got SH%d", tc.restCount, tc.want, got)
			}
		})
	}
}

func TestPointInsideOBBRotatedAndHeight(t *testing.T) {
	yaw := math.Pi / 4 // 45 deg CCW
	obb := SpatialOBB{
		CenterENU:   [3]float64{10, 20, 5},
		HalfExtents: [3]float64{6, 2, 3}, // long axis along 45 deg, height Z in [2, 8]
		CosNegYaw:   math.Cos(-yaw),
		SinNegYaw:   math.Sin(-yaw),
	}
	s := math.Sqrt2 / 2
	if !PointInsideOBB(10+5*s, 20+5*s, 5, obb) {
		t.Fatal("expected point along rotated long axis inside OBB")
	}
	if PointInsideOBB(10-3*s, 20+3*s, 5, obb) {
		t.Fatal("expected point beyond rotated half-width outside OBB")
	}
	if PointInsideOBB(10, 20, 8.5, obb) {
		t.Fatal("expected point above OBB top outside OBB")
	}
	if PointInsideOBB(10, 20, 1.5, obb) {
		t.Fatal("expected point below OBB bottom outside OBB")
	}
}

func TestFilterPLYBySpatialOBBs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.ply")
	dst := filepath.Join(dir, "out.ply")

	verts := [][3]float32{
		{0, 0, 0},   // inside -> drop
		{1.5, 0, 0}, // inside (he=2) -> drop
		{0, 0, 10},  // above -> keep
		{5, 0, 0},   // outside X -> keep
		{0, 3, 0},   // outside Y -> keep
	}
	var sb strings.Builder
	sb.WriteString("ply\nformat binary_little_endian 1.0\n")
	fmt.Fprintf(&sb, "element vertex %d\n", len(verts))
	sb.WriteString("property float x\nproperty float y\nproperty float z\nend_header\n")
	data := []byte(sb.String())
	for _, v := range verts {
		for _, c := range v {
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], math.Float32bits(c))
			data = append(data, b[:]...)
		}
	}
	if err := os.WriteFile(src, data, 0o644); err != nil {
		t.Fatal(err)
	}

	obbs := []SpatialOBB{{
		CenterENU:   [3]float64{0, 0, 0},
		HalfExtents: [3]float64{2, 2, 2},
		CosNegYaw:   1,
		SinNegYaw:   0,
	}}
	kept, err := FilterPLYBySpatialOBBs(src, dst, obbs)
	if err != nil {
		t.Fatalf("FilterPLYBySpatialOBBs failed: %v", err)
	}
	if kept != 3 {
		t.Fatalf("expected 3 kept vertices, got %d", kept)
	}
	outRaw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(outRaw), "element vertex 3\n") {
		t.Fatalf("expected updated header count 3, got %q", string(outRaw[:80]))
	}
}

func TestPointInsideAnyPrismConcave(t *testing.T) {
	prisms := []SpatialPrism{{
		ENUPoly: [][2]float64{{0, 0}, {10, 0}, {10, 4}, {4, 4}, {4, 10}, {0, 10}},
		ZMinENU: 5,
		ZMaxENU: 15,
	}}
	if !PointInsideAnyPrism(2, 2, 10, prisms) {
		t.Fatal("expected (2,2,10) inside L-prism")
	}
	if PointInsideAnyPrism(8, 8, 10, prisms) {
		t.Fatal("expected (8,8,10) outside concave L-prism")
	}
	if PointInsideAnyPrism(2, 2, 20, prisms) {
		t.Fatal("expected (2,2,20) above L-prism")
	}
	if PointInsideAnyPrism(2, 2, 2, prisms) {
		t.Fatal("expected (2,2,2) below L-prism")
	}
}
