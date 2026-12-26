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

func TestComputeReconstructionBoundsIgnoresExtremeOutliers(t *testing.T) {
	pts := make(map[string]Point, 202)
	for i := 0; i < 200; i++ {
		f := float64(i) / 199.0
		pts[fmt.Sprintf("p%d", i)] = Point{
			Coordinates: [3]float64{-25.0 + 50.0*f, -30.0 + 60.0*f, 270.0 + 15.0*f},
		}
	}
	// 注入两个极端飞点（共 2/202 ≈ 0.99%，位于 p01/p99 之外）
	pts["outlier_low"] = Point{Coordinates: [3]float64{-500, -900, -992}}
	pts["outlier_high"] = Point{Coordinates: [3]float64{700, 690, 530}}

	scene, ok := ComputeReconstructionBounds(Reconstruction{Points: pts})
	if !ok {
		t.Fatal("expected valid robust bounds")
	}
	if scene.Count != 202 {
		t.Fatalf("expected Count=202, got %d", scene.Count)
	}
	if scene.Min[0] < -30 || scene.Max[0] > 30 || scene.Min[1] < -35 || scene.Max[1] > 35 || scene.Min[2] < 268 || scene.Max[2] > 287 {
		t.Fatalf("robust bounds polluted by outliers: %+v", scene)
	}

	opts := BuildSplatClipOptions(scene)
	if opts.MaxScale > 4.0 {
		t.Fatalf("expected tight MaxScale for ~60m scene, got %.2f", opts.MaxScale)
	}
	if opts.ClipBox.Min[2] < 250 || opts.ClipBox.Max[2] > 310 {
		t.Fatalf("expected tight Z clip box, got [%.1f, %.1f]", opts.ClipBox.Min[2], opts.ClipBox.Max[2])
	}
}

func TestResolveSplatClipOptionsTightPreset(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "scene.ply")

	verts := make([]testSplatVert, 0, 500)
	// 300 个实体核心点（alpha >= 0.5, scale ≈ 0.08m）分布在 [-10,10] x [-12,12] x [272,280]
	for i := 0; i < 300; i++ {
		f := float64(i) / 299.0
		verts = append(verts, testSplatVert{
			x:       float32(-10.0 + 20.0*f),
			y:       float32(-12.0 + 24.0*f),
			z:       float32(272.0 + 8.0*f),
			opacity: 1.0, // sigmoid(1.0) ≈ 0.73 >= 0.5
			s0:      -2.5, s1: -2.5, s2: -3.0,
		})
	}
	// 60 个外圈天空半透明糊片（在 standard box 内，但 alpha=0.12 且在实体核心外）
	for i := 0; i < 60; i++ {
		verts = append(verts, testSplatVert{
			x:       float32(45.0 + float64(i)*0.2),
			y:       float32(-40.0),
			z:       float32(292.0),
			opacity: -2.0, // sigmoid(-2.0) ≈ 0.12 < 0.20
			s0:      0.5, s1: 0.5, s2: 0.5,
		})
	}
	// 10 个核心内巨型雾块（exp(1.0) ≈ 2.72m）
	for i := 0; i < 10; i++ {
		verts = append(verts, testSplatVert{
			x:       0, y: 0, z: 278,
			opacity: 0.8,
			s0:      1.0, s1: 0.5, s2: 0.0,
		})
	}
	writeTestGaussianPLY(t, src, verts)

	scene := BBox3D{
		Min: [3]float64{-50, -50, 270},
		Max: [3]float64{60, 50, 295},
	}

	stdOpts, stdNote, err := ResolveSplatClipOptions(src, scene, "")
	if err != nil {
		t.Fatalf("standard preset failed: %v", err)
	}
	if stdNote != FilterPresetStandard || stdOpts.MinOpacity != 0.05 {
		t.Fatalf("unexpected standard preset: note=%q opts=%+v", stdNote, stdOpts)
	}

	tightOpts, tightNote, err := ResolveSplatClipOptions(src, scene, FilterPresetTight)
	if err != nil {
		t.Fatalf("tight preset failed: %v", err)
	}
	if tightOpts.MinOpacity != 0.20 {
		t.Fatalf("expected tight MinOpacity=0.20, got %.2f (%s)", tightOpts.MinOpacity, tightNote)
	}
	if tightOpts.MaxScale < 0.35 || tightOpts.MaxScale > 0.80 {
		t.Fatalf("expected adaptive tight MaxScale in [0.35,0.80], got %.2f (%s)", tightOpts.MaxScale, tightNote)
	}
	if tightOpts.ClipBox.Max[0] > 15.0 || tightOpts.ClipBox.Min[0] < -15.0 || tightOpts.ClipBox.Max[2] > 283.0 {
		t.Fatalf("expected tight clipBox around core, got %+v (%s)", tightOpts.ClipBox, tightNote)
	}

	dst := filepath.Join(dir, "tight.ply")
	fstats, err := FilterPLYOutliers(src, dst, tightOpts)
	if err != nil {
		t.Fatalf("FilterPLYOutliers(tight) failed: %v", err)
	}
	if fstats.Kept != 300 || fstats.DroppedOutside != 60 || fstats.DroppedScale != 10 {
		t.Fatalf("unexpected tight filter stats: %+v", fstats)
	}
}

func TestFilterPLYOutliersMultiPolygonKeepAndCut(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "raw.ply")
	dst := filepath.Join(dir, "cropped.ply")

	verts := []testSplatVert{
		// 框内保留点
		{x: 0, y: 0, z: 10, opacity: 2.0, s0: -2, s1: -2, s2: -2},
		// 框内但落在挖洞矩形 [4,8]x[4,8] 中
		{x: 6, y: 6, z: 10, opacity: 2.0, s0: -2, s1: -2, s2: -2},
		// 框外点
		{x: 25, y: 0, z: 10, opacity: 2.0, s0: -2, s1: -2, s2: -2},
		// 框内但超出高度上限
		{x: -2, y: -2, z: 50, opacity: 2.0, s0: -2, s1: -2, s2: -2},
	}
	writeTestGaussianPLY(t, src, verts)

	zRange := [2]float64{0, 20}
	opts := PLYFilterOptions{
		MultiPolygon: &MultiPolygonClip{
			ZRange: &zRange,
			Regions: []PolygonClipRegion{
				{Mode: "keep_inside", ENUPoly: [][2]float64{{-10, -10}, {10, -10}, {10, 10}, {-10, 10}}},
				{Mode: "cut_inside", ENUPoly: [][2]float64{{4, 4}, {8, 4}, {8, 8}, {4, 8}}},
			},
		},
	}
	stats, err := FilterPLYOutliers(src, dst, opts)
	if err != nil {
		t.Fatalf("FilterPLYOutliers(MultiPolygon) failed: %v", err)
	}
	if stats.Kept != 1 || stats.DroppedOutside != 3 {
		t.Fatalf("expected kept=1 droppedOutside=3, got %+v", stats)
	}
}

func TestWGS84ToENUOriginZero(t *testing.T) {
	origin := ReferenceLLA{Latitude: 45.035193, Longitude: -93.415681, Altitude: 0}
	enu := WGS84ToENU(origin, origin)
	if math.Abs(enu[0]) > 1e-9 || math.Abs(enu[1]) > 1e-9 || math.Abs(enu[2]) > 1e-9 {
		t.Fatalf("expected zero ENU offset at origin, got %+v", enu)
	}
	eastTarget := ReferenceLLA{Latitude: origin.Latitude, Longitude: origin.Longitude + 0.001, Altitude: 5}
	enu2 := WGS84ToENU(origin, eastTarget)
	if enu2[0] <= 70 || enu2[0] >= 85 || math.Abs(enu2[1]) > 1.0 || math.Abs(enu2[2]-5.0) > 1.0 {
		t.Fatalf("unexpected ENU east offset: %+v", enu2)
	}
}
