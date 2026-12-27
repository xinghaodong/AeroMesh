package main

import (
	"aeromesh/internal/tasks"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSuggestUniqueCropOutName(t *testing.T) {
	parent := t.TempDir()
	taskDir := filepath.Join(parent, "task-abc")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := suggestUniqueCropOutName(taskDir); got != "task-abc-cropped" {
		t.Fatalf("expected task-abc-cropped, got %q", got)
	}
	if err := os.MkdirAll(filepath.Join(parent, "task-abc-cropped"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := suggestUniqueCropOutName(taskDir); got != "task-abc-cropped-2" {
		t.Fatalf("expected task-abc-cropped-2, got %q", got)
	}
}

func TestSanitizeCropOutName(t *testing.T) {
	taskDir := `E:\AeroMesh\workspace\data\task-123`
	got, err := sanitizeCropOutName("", taskDir)
	if err != nil || got != "task-123-cropped" {
		t.Fatalf("expected default task-123-cropped, got %q err=%v", got, err)
	}
	if _, err := sanitizeCropOutName("task-123", taskDir); err == nil {
		t.Fatal("expected error when outName equals source task dir")
	}
	if _, err := sanitizeCropOutName(`..\escape`, taskDir); err == nil {
		t.Fatal("expected error for path traversal name")
	}
}

func TestBuildCutlineGeoJSONAndArea(t *testing.T) {
	item := clipItem{
		Name: "保留框 1",
		Mode: "keep_inside",
		WGS84Polygon: [][]float64{
			{-93.4160, 45.0350, 275},
			{-93.4150, 45.0350, 275},
			{-93.4150, 45.0359, 275},
			{-93.4160, 45.0359, 275},
		},
	}
	gj, err := buildCutlineGeoJSON(item)
	if err != nil {
		t.Fatalf("buildCutlineGeoJSON failed: %v", err)
	}
	if !strings.Contains(gj, `"FeatureCollection"`) || !strings.Contains(gj, `"Polygon"`) {
		t.Fatalf("unexpected geojson: %s", gj)
	}
	area := estimatePolygonAreaSqM(item.WGS84Polygon)
	// ~78.7m x ~100m ≈ 7870 m²
	if area < 7000 || area > 9000 || math.IsNaN(area) {
		t.Fatalf("unexpected polygon area: %.1f m²", area)
	}
}

func TestActiveClipShapesFiltersHiddenAndInvalid(t *testing.T) {
	hidden := false
	shown := true
	cf := savedClipFile{
		Shapes: []clipItem{
			{Mode: "keep_inside", Visible: &shown, WGS84Polygon: [][]float64{{0, 0}, {1, 0}, {1, 1}}},
			{Mode: "cut_inside", Visible: &hidden, WGS84Polygon: [][]float64{{0, 0}, {1, 0}, {1, 1}}},
			{Mode: "cut_inside", Visible: nil, WGS84Polygon: [][]float64{{0, 0}, {1, 0}}},
		},
	}
	keeps, cuts := activeClipShapes(cf)
	if len(keeps) != 1 || len(cuts) != 0 {
		t.Fatalf("expected 1 keep and 0 cuts, got keeps=%d cuts=%d", len(keeps), len(cuts))
	}
}

func TestBuildGdalEnv(t *testing.T) {
	osgeoDir := t.TempDir()
	projDir := filepath.Join(osgeoDir, "data", "proj")
	gdalDir := filepath.Join(osgeoDir, "data", "gdal")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gdalDir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(osgeoDir, "gdalwarp.exe")
	base := []string{
		"PATH=C:\\Windows\\System32",
		"PROJ_DATA=C:\\stale\\proj",
		"proj_lib=C:\\stale\\proj_lib",
		"GDAL_DATA=C:\\stale\\gdal",
	}

	got := buildGdalEnv(exe, base)
	kv := make(map[string]string, len(got))
	counts := make(map[string]int, len(got))
	for _, entry := range got {
		k, v, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		uk := strings.ToUpper(k)
		kv[uk] = v
		counts[uk]++
	}
	if kv["PROJ_DATA"] != projDir || counts["PROJ_DATA"] != 1 {
		t.Fatalf("unexpected PROJ_DATA: val=%q count=%d", kv["PROJ_DATA"], counts["PROJ_DATA"])
	}
	if kv["PROJ_LIB"] != projDir || counts["PROJ_LIB"] != 1 {
		t.Fatalf("unexpected PROJ_LIB: val=%q count=%d", kv["PROJ_LIB"], counts["PROJ_LIB"])
	}
	if kv["GDAL_DATA"] != gdalDir || counts["GDAL_DATA"] != 1 {
		t.Fatalf("unexpected GDAL_DATA: val=%q count=%d", kv["GDAL_DATA"], counts["GDAL_DATA"])
	}
	if kv["PATH"] != "C:\\Windows\\System32" {
		t.Fatalf("PATH should be preserved, got %q", kv["PATH"])
	}

	// Missing data directories should leave existing base env untouched.
	emptyDir := t.TempDir()
	kept := buildGdalEnv(filepath.Join(emptyDir, "gdalwarp.exe"), []string{"PROJ_DATA=C:\\orig\\proj"})
	if len(kept) != 1 || kept[0] != "PROJ_DATA=C:\\orig\\proj" {
		t.Fatalf("expected original env untouched when data dirs missing, got %v", kept)
	}
}

func TestFindGdalToolInDirPrefersActiveJSON(t *testing.T) {
	engDir := t.TempDir()
	makeTool := func(ver string) string {
		p := filepath.Join(engDir, ver, "odx", "venv", "Lib", "site-packages", "osgeo", "gdalwarp.exe")
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("exe"), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	_ = makeTool("3.8.7-aeromesh.1")
	v5 := makeTool("3.8.7-aeromesh.5")
	if err := os.WriteFile(filepath.Join(engDir, "active.json"), []byte(`{"current":"3.8.7-aeromesh.5"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := findGdalToolInDir(engDir, "gdalwarp.exe"); got != v5 {
		t.Fatalf("expected active version tool %q, got %q", v5, got)
	}

	// Fallback when active version does not contain the requested tool.
	v1Raster := filepath.Join(engDir, "3.8.7-aeromesh.1", "odx", "venv", "Lib", "site-packages", "osgeo", "gdal_rasterize.exe")
	if err := os.WriteFile(v1Raster, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := findGdalToolInDir(engDir, "gdal_rasterize.exe"); got != v1Raster {
		t.Fatalf("expected fallback tool %q, got %q", v1Raster, got)
	}
}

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
			if got := detectPLYSHDegree(p); got != tc.want {
				t.Fatalf("restCount=%d: want SH%d, got SH%d", tc.restCount, tc.want, got)
			}
		})
	}
}

func TestListTaskCropExportsFiltersAndSorts(t *testing.T) {
	dataDir := t.TempDir()
	taskID := "task-abc"
	taskDir := filepath.Join(dataDir, taskID)
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}

	makeDir := func(name string, mtime time.Time) string {
		p := filepath.Join(dataDir, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		return p
	}
	t1 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	t2 := t1.Add(10 * time.Minute)
	c1 := makeDir(taskID+"-cropped", t1)
	c2 := makeDir(taskID+"-cropped-2", t2)
	// Should be excluded:
	_ = makeDir(taskID+"-cropped-3.tmp", t2.Add(time.Minute))
	_ = makeDir("other-task-cropped", t2.Add(time.Minute))
	_ = makeDir(taskID+"-croppedextra", t2.Add(time.Minute))

	// Populate artifacts on c2 and README on both, then set explicit mtimes so directory updates don't overwrite them.
	_ = os.WriteFile(filepath.Join(c1, "README_cropped.txt"), []byte("- DOM [done]: ok\n- DSM [skipped]: no\n"), 0o644)
	_ = os.WriteFile(filepath.Join(c2, "README_cropped.txt"), []byte("- DOM [done]: ok\n- Splat [done]: ok\n- Mesh [done]: ok\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(c2, "3d_tiles", "model"), 0o755)
	_ = os.WriteFile(filepath.Join(c2, "3d_tiles", "model", "tileset.json"), []byte("{}"), 0o644)
	_ = os.MkdirAll(filepath.Join(c2, "splat_tiles"), 0o755)
	_ = os.WriteFile(filepath.Join(c2, "splat_tiles", "tileset.json"), []byte("{}"), 0o644)
	_ = os.MkdirAll(filepath.Join(c2, "orthophoto_tiles", "15"), 0o755)
	_ = os.MkdirAll(filepath.Join(c2, "terrain_tiles", "dsm"), 0o755)
	_ = os.WriteFile(filepath.Join(c2, "terrain_tiles", "dsm", "layer.json"), []byte("{}"), 0o644)
	if err := os.Chtimes(c1, t1, t1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(c2, t2, t2); err != nil {
		t.Fatal(err)
	}

	entries, err := listCropExportsInDir(taskDir, taskID+"-cropped")
	if err != nil {
		t.Fatalf("listCropExportsInDir failed: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d: %+v", len(entries), entries)
	}
	if entries[0].DirName != taskID+"-cropped-2" || entries[0].ShortLabel != "cropped-2" || entries[0].DoneCount != 3 || entries[0].IsActive {
		t.Fatalf("unexpected newest entry: %+v", entries[0])
	}
	if !entries[0].Has3DTiles || !entries[0].HasSplat || !entries[0].HasOrthoTiles || !entries[0].HasDsmTiles || entries[0].HasDtmTiles || entries[0].HasPointCloud {
		t.Fatalf("unexpected artifact flags on c2: %+v", entries[0])
	}
	if entries[1].DirName != taskID+"-cropped" || entries[1].ShortLabel != "cropped" || entries[1].DoneCount != 1 || !entries[1].IsActive {
		t.Fatalf("unexpected older active entry: %+v", entries[1])
	}
}

func TestSetTaskActiveCropExportValidation(t *testing.T) {
	dataDir := t.TempDir()
	taskDir := filepath.Join(dataDir, "task-123")
	validDir := filepath.Join(dataDir, "task-123-cropped-2")
	for _, d := range []string{taskDir, validDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(dataDir, "other-cropped"), 0o755)

	if err := validateActiveCropExportDir(dataDir, taskDir, "task-123-cropped-2"); err != nil {
		t.Fatalf("expected valid cropped dir to pass, got %v", err)
	}
	badCases := []string{
		"../task-123-cropped-2",
		`sub\task-123-cropped-2`,
		"task-123-cropped-3.tmp",
		"task-123-cropped-999",
		"other-cropped",
		"task-123",
	}
	for _, bad := range badCases {
		if err := validateActiveCropExportDir(dataDir, taskDir, bad); err == nil {
			t.Fatalf("expected error for invalid dirName %q", bad)
		}
	}
}

func TestClassifyClipShapesAndSpatialOnlyPlan(t *testing.T) {
	shown := true
	hidden := false
	cf := savedClipFile{
		Version: 1,
		Shapes: []clipItem{
			{
				ID:      "box-1",
				Name:    "立体盒 1",
				Kind:    "box",
				Mode:    "cut_inside",
				Visible: &shown,
				Spatial: true,
				Box: &clipOBB{
					CenterLonLatHeight: []float64{116.4, 39.9, 50.0},
					HalfExtents:        []float64{5, 3, 4},
					YawRad:             math.Pi / 4,
				},
			},
			{
				ID:      "box-hidden",
				Kind:    "box",
				Mode:    "cut_inside",
				Visible: &hidden,
				Spatial: true,
				Box: &clipOBB{
					CenterLonLatHeight: []float64{116.4, 39.9, 50.0},
					HalfExtents:        []float64{5, 3, 4},
					YawRad:             0,
				},
			},
		},
	}
	keeps, cuts, boxes := classifyClipShapes(cf)
	if len(keeps) != 0 || len(cuts) != 0 || len(boxes) != 1 {
		t.Fatalf("expected 0 keeps, 0 cuts, 1 spatial box; got %d/%d/%d", len(keeps), len(cuts), len(boxes))
	}

	// Verify PreviewTaskCropExport handles spatial-only clip.json cleanly and skips 2.5D rasters.
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")
	taskDir := filepath.Join(dataDir, "uuid-spatial")
	for _, sub := range []string{
		filepath.Join(taskDir, "odm_orthophoto"),
		filepath.Join(taskDir, "odm_dem"),
		filepath.Join(taskDir, "odm_georeferencing"),
	} {
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	clipBytes, _ := json.Marshal(cf)
	if err := os.WriteFile(filepath.Join(taskDir, "clip.json"), clipBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(taskDir, "odm_orthophoto", "odm_orthophoto.tif"), []byte("tif"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "odm_dem", "dsm.tif"), []byte("tif"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "odm_georeferencing", "odm_georeferenced_model.laz"), []byte("laz"), 0o644)

	// Fake engine tools for pointcloud & gdalwarp so CanExportAny is exercised cleanly.
	engDir := filepath.Join(workDir, "engines")
	engBin := filepath.Join(engDir, "3.8.7", "odx", "SuperBuild", "install", "bin")
	pyExe := filepath.Join(engDir, "3.8.7", "odx", "venv", "Scripts", "python.exe")
	osgeoExe := filepath.Join(engDir, "3.8.7", "odx", "venv", "Lib", "site-packages", "osgeo", "gdalwarp.exe")
	for _, p := range []string{filepath.Join(engBin, "pdal.exe"), filepath.Join(engBin, "entwine.exe"), pyExe, osgeoExe} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.WriteFile(p, []byte("exe"), 0o644)
	}
	_ = os.WriteFile(filepath.Join(engDir, "active.json"), []byte(`{"current":"3.8.7"}`), 0o644)

	seed := []tasks.TaskRecord{{
		ID:        "job-spatial",
		NodeUUID:  "uuid-spatial",
		Name:      "空间盒测试",
		Status:    tasks.StateCompleted,
		OutputDir: taskDir,
	}}
	rawSeed, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(workDir, "tasks.json"), rawSeed, 0o644); err != nil {
		t.Fatal(err)
	}
	app := &App{tasks: tasks.NewManager(workDir, nil)}
	app.paths.WorkDir = workDir
	app.paths.DataDir = dataDir
	app.paths.EnginesDir = engDir

	plan, err := app.PreviewTaskCropExport("job-spatial", "")
	if err != nil {
		t.Fatalf("PreviewTaskCropExport failed: %v", err)
	}
	if !plan.HasClip || plan.SpatialBoxCount != 1 || !plan.CanExportAny {
		t.Fatalf("unexpected spatial-only plan: HasClip=%v SpatialBoxCount=%d CanExportAny=%v reason=%s",
			plan.HasClip, plan.SpatialBoxCount, plan.CanExportAny, plan.DisabledReason)
	}
	byKey := make(map[string]CropExportItemStatus, len(plan.Items))
	for _, it := range plan.Items {
		byKey[it.Key] = it
	}
	for _, rKey := range []string{"dom", "dsm"} {
		if byKey[rKey].Status != "skipped" || !strings.Contains(byKey[rKey].Reason, "空间立体盒") {
			t.Fatalf("expected raster %s skipped for spatial-only clip, got %+v", rKey, byKey[rKey])
		}
	}
	if byKey["pointcloud"].Status != "exact" {
		t.Fatalf("expected pointcloud exact for spatial-only clip, got %+v", byKey["pointcloud"])
	}
}

func TestPointInsideOBBRotatedAndHeight(t *testing.T) {
	yaw := math.Pi / 4 // 45 deg CCW
	obb := splatOBB{
		CenterENU:   [3]float64{10, 20, 5},
		HalfExtents: [3]float64{6, 2, 3}, // long axis along 45 deg, height Z in [2, 8]
		CosNegYaw:   math.Cos(-yaw),
		SinNegYaw:   math.Sin(-yaw),
	}
	s := math.Sqrt2 / 2
	// Along rotated +X by 5m (inside length 6, width 0, height 5)
	if !pointInsideOBB(10+5*s, 20+5*s, 5, obb) {
		t.Fatal("expected point along rotated long axis inside OBB")
	}
	// Along rotated +Y by 3m (outside width 2)
	if pointInsideOBB(10-3*s, 20+3*s, 5, obb) {
		t.Fatal("expected point beyond rotated half-width outside OBB")
	}
	// Same XY center but height above zMax (8)
	if pointInsideOBB(10, 20, 8.5, obb) {
		t.Fatal("expected point above OBB top outside OBB")
	}
	// Same XY center but height below zMin (2)
	if pointInsideOBB(10, 20, 1.5, obb) {
		t.Fatal("expected point below OBB bottom outside OBB")
	}
}

func TestFilterPLYBySpatialOBBs(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "in.ply")
	dst := filepath.Join(dir, "out.ply")

	verts := [][3]float32{
		{0, 0, 0},     // inside -> drop
		{1.5, 0, 0},   // inside (he=2) -> drop
		{0, 0, 10},    // above -> keep
		{5, 0, 0},     // outside X -> keep
		{0, 3, 0},     // outside Y -> keep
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

	obbs := []splatOBB{{
		CenterENU:   [3]float64{0, 0, 0},
		HalfExtents: [3]float64{2, 2, 2},
		CosNegYaw:   1,
		SinNegYaw:   0,
	}}
	kept, err := filterPLYBySpatialOBBs(src, dst, obbs)
	if err != nil {
		t.Fatalf("filterPLYBySpatialOBBs failed: %v", err)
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

func TestClassifyAndFilterSpatialPrism(t *testing.T) {
	visible := true
	// Concave L-shape polygon in ENU [0..10]x[0..10] minus [4..10]x[4..10]
	cf := savedClipFile{
		Version: 2,
		Shapes: []clipItem{
			{
				ID:      "prism-1",
				Name:    "L型棱柱",
				Kind:    "prism",
				Mode:    "cut_inside",
				Visible: &visible,
				Spatial: true,
				WGS84Polygon: [][]float64{
					{116.4000, 39.9000, 10},
					{116.4002, 39.9000, 10},
					{116.4002, 39.9001, 10},
					{116.4001, 39.9001, 10},
					{116.4001, 39.9002, 10},
					{116.4000, 39.9002, 10},
				},
				ZRange: []float64{10, 20},
			},
		},
	}
	keeps, cuts, spatial := classifyClipShapes(cf)
	if len(keeps) != 0 || len(cuts) != 0 || len(spatial) != 1 {
		t.Fatalf("expected 0/0/1, got %d/%d/%d", len(keeps), len(cuts), len(spatial))
	}

	prisms := []splatPrism{{
		ENUPoly: [][2]float64{{0, 0}, {10, 0}, {10, 4}, {4, 4}, {4, 10}, {0, 10}},
		ZMinENU: 5,
		ZMaxENU: 15,
	}}
	// Inside L-shape AND inside Z band -> dropped
	if !pointInsideAnyPrism(2, 2, 10, prisms) {
		t.Fatal("expected (2,2,10) inside L-prism")
	}
	// Inside concave cutout [4..10]x[4..10] -> kept
	if pointInsideAnyPrism(8, 8, 10, prisms) {
		t.Fatal("expected (8,8,10) outside concave L-prism")
	}
	// Above Z band -> kept
	if pointInsideAnyPrism(2, 2, 20, prisms) {
		t.Fatal("expected (2,2,20) above L-prism")
	}
	// Below Z band -> kept
	if pointInsideAnyPrism(2, 2, 2, prisms) {
		t.Fatal("expected (2,2,2) below L-prism")
	}
}

func TestPreviewCropExportDetectsDuplicateClip(t *testing.T) {
	workDir := t.TempDir()
	dataDir := filepath.Join(workDir, "data")
	taskDir := filepath.Join(dataDir, "uuid-dup")
	cropDir := filepath.Join(dataDir, "uuid-dup-cropped")
	for _, d := range []string{
		filepath.Join(taskDir, "odm_orthophoto"),
		filepath.Join(cropDir, "odm_orthophoto"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	clipJSON := `{"version":2,"shapes":[{"id":"c1","kind":"rectangle","mode":"cut_inside","wgs84Polygon":[[116.4,39.9,10],[116.401,39.9,10],[116.401,39.901,10],[116.4,39.901,10]]}]}`
	_ = os.WriteFile(filepath.Join(taskDir, "clip.json"), []byte(clipJSON), 0o644)
	_ = os.WriteFile(filepath.Join(cropDir, "clip.json"), []byte(clipJSON+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(taskDir, "odm_orthophoto", "odm_orthophoto.tif"), []byte("tif"), 0o644)
	_ = os.WriteFile(filepath.Join(cropDir, "odm_orthophoto", "odm_orthophoto.tif"), []byte("tif"), 0o644)

	engDir := filepath.Join(workDir, "engines")
	warpExe := filepath.Join(engDir, "3.8.7", "odx", "venv", "Lib", "site-packages", "osgeo", "gdalwarp.exe")
	_ = os.MkdirAll(filepath.Dir(warpExe), 0o755)
	_ = os.WriteFile(warpExe, []byte("exe"), 0o644)
	_ = os.WriteFile(filepath.Join(engDir, "active.json"), []byte(`{"current":"3.8.7"}`), 0o644)

	rawSeed, _ := json.Marshal([]tasks.TaskRecord{{
		ID: "job-dup", NodeUUID: "uuid-dup", Name: "重复检测", Status: tasks.StateCompleted, OutputDir: taskDir,
	}})
	_ = os.WriteFile(filepath.Join(workDir, "tasks.json"), rawSeed, 0o644)
	app := &App{tasks: tasks.NewManager(workDir, nil)}
	app.paths.WorkDir = workDir
	app.paths.DataDir = dataDir
	app.paths.EnginesDir = engDir

	plan, err := app.PreviewTaskCropExport("job-dup", "")
	if err != nil {
		t.Fatal(err)
	}
	if !plan.ClipMatchesLatest || plan.LatestCropDir != "uuid-dup-cropped" {
		t.Fatalf("expected ClipMatchesLatest=true on uuid-dup-cropped, got %+v", plan)
	}
	if len(plan.LatestDoneKeys) != 1 || plan.LatestDoneKeys[0] != "dom" {
		t.Fatalf("expected LatestDoneKeys=[dom], got %v", plan.LatestDoneKeys)
	}
}
