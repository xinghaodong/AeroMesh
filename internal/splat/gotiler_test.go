// 文件说明：gotiler 封装、PLY 包围盒扫描、ENU→ECEF 矩阵回写与 Brush 命令封装单元测试。
package splat

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestENUToECEFTransformMatchesGotiler(t *testing.T) {
	// 与刚实测的 gotiler v3.2.0 在 (lon=112.1457, lat=37.1992, height=0) 生成的矩阵逐元素核对
	got := ENUToECEFTransform(ReferenceLLA{
		Latitude:  37.1992,
		Longitude: 112.1457,
		Altitude:  0.0,
	}, [3]float64{0, 0, 0})

	want := [16]float64{
		-0.9262282538875672, -0.37696315695355204, 0, 0,
		0.22790739855317407, -0.5599864812145939, 0.7965383597427195, 0,
		-0.30026561472321966, 0.7377763340989659, 0.6045879931477122, 0,
		-1917482.6793679856, 4711406.409909439, 3835025.526805151, 1,
	}
	for i := 0; i < 16; i++ {
		tol := 1e-12
		if i >= 12 && i <= 14 {
			tol = 1e-6 // 米级平移列
		}
		if math.Abs(got[i]-want[i]) > tol {
			t.Fatalf("transform[%d] 不匹配: got=%.12f want=%.12f diff=%e", i, got[i], want[i], got[i]-want[i])
		}
	}

	// 验证局部 ENU 偏移折算等价于 ENU(lla) * [p - c] 还原回 ENU(lla) * p
	lla := ReferenceLLA{Latitude: 37.199215, Longitude: 112.145698, Altitude: 0.0}
	offset := [3]float64{12.5, -34.0, 160.2}
	shifted := ENUToECEFTransform(lla, offset)
	base := ENUToECEFTransform(lla, [3]float64{0, 0, 0})

	// 任意点 p 在局部空间减去 offset 后左乘 shifted，必须精确等于 p 左乘 base
	p := [3]float64{45.0, 20.0, 175.8}
	local := [3]float64{p[0] - offset[0], p[1] - offset[1], p[2] - offset[2]}
	apply := func(m [16]float64, v [3]float64) [3]float64 {
		return [3]float64{
			m[0]*v[0] + m[4]*v[1] + m[8]*v[2] + m[12],
			m[1]*v[0] + m[5]*v[1] + m[9]*v[2] + m[13],
			m[2]*v[0] + m[6]*v[1] + m[10]*v[2] + m[14],
		}
	}
	a := apply(shifted, local)
	b := apply(base, p)
	for i := 0; i < 3; i++ {
		if math.Abs(a[i]-b[i]) > 1e-6 {
			t.Fatalf("偏移抵消失败 axis=%d: got=%.9f want=%.9f", i, a[i], b[i])
		}
	}
}

func TestReadPLYBoundsAndPatchTileset(t *testing.T) {
	dir := t.TempDir()
	plyPath := filepath.Join(dir, "sample.ply")
	header := "ply\nformat binary_little_endian 1.0\nelement vertex 3\nproperty float x\nproperty float y\nproperty float z\nproperty float opacity\nend_header\n"
	f, err := os.Create(plyPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(header); err != nil {
		t.Fatal(err)
	}
	verts := [][4]float32{
		{-10, 5, 150, 0.9},
		{30, -15, 170, 0.8},
		{0, 0, 160, 0.5},
	}
	for _, v := range verts {
		for _, val := range v {
			if err := binary.Write(f, binary.LittleEndian, val); err != nil {
				t.Fatal(err)
			}
		}
	}
	f.Close()

	bbox, err := ReadPLYBounds(plyPath)
	if err != nil {
		t.Fatalf("ReadPLYBounds 失败: %v", err)
	}
	if bbox.Count != 3 {
		t.Fatalf("期望 3 个顶点，实际 %d", bbox.Count)
	}
	if bc := bbox.BottomCenter(); bc != [3]float64{10, -5, 150} {
		t.Fatalf("BottomCenter 错误: %v", bc)
	}

	tilesetPath := filepath.Join(dir, "tileset.json")
	if err := os.WriteFile(tilesetPath, []byte(`{"asset":{"version":"1.1"},"geometricError":0,"root":{"boundingVolume":{"box":[0,0,10,10,0,0,0,20,0,0,0,10]},"geometricError":0,"content":{"uri":"data/tile_0.glb"},"transform":[1,0,0,0,0,1,0,0,0,0,1,0,0,0,0,1]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	tr := ENUToECEFTransform(ReferenceLLA{Latitude: 37.1992, Longitude: 112.1457, Altitude: 0}, bbox.BottomCenter())
	if err := PatchTilesetTransform(tilesetPath, tr); err != nil {
		t.Fatalf("PatchTilesetTransform 失败: %v", err)
	}
	raw, err := os.ReadFile(tilesetPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		GeometricError float64 `json:"geometricError"`
		Root           struct {
			GeometricError float64     `json:"geometricError"`
			Transform      [16]float64 `json:"transform"`
		} `json:"root"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.GeometricError < 500 || doc.Root.GeometricError < 500 {
		t.Fatalf("geometricError 未抬升至安全下限: top=%v root=%v", doc.GeometricError, doc.Root.GeometricError)
	}
	for i := 0; i < 16; i++ {
		if math.Abs(doc.Root.Transform[i]-tr[i]) > 1e-9 {
			t.Fatalf("回写矩阵[%d]不一致: got=%v want=%v", i, doc.Root.Transform[i], tr[i])
		}
	}
}

func TestReadRealBrushPLYBoundsIfPresent(t *testing.T) {
	plyPath := `D:\AeroMesh\experiments\brush\out_statue_arc\export_5000.ply`
	if _, err := os.Stat(plyPath); err != nil {
		t.Skip("本机未找到 export_5000.ply，跳过真实 PLY 测试")
	}
	bbox, err := ReadPLYBounds(plyPath)
	if err != nil {
		t.Fatalf("读取真实 PLY 包围盒失败: %v", err)
	}
	if bbox.Count != 22408 {
		t.Fatalf("期望 22408 顶点，实际 %d", bbox.Count)
	}
	t.Logf("statue export_5000.ply count=%d min=%v max=%v bottomCenter=%v",
		bbox.Count, bbox.Min, bbox.Max, bbox.BottomCenter())
}

func TestBuildBrushCommandIsolatesWorkDirAndRustLog(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "work")
	exportDir := filepath.Join(tmp, "out")
	cmd, err := BuildBrushCommand(context.Background(), BrushOptions{
		BrushExe:      "brush.exe",
		DatasetDir:    filepath.Join(tmp, "data"),
		ExportDir:     exportDir,
		WorkDir:       workDir,
		TotalSteps:    1000,
		MaxSplats:     500000,
		ExportEvery:   500,
		MaxResolution: 1024,
	})
	if err != nil {
		t.Fatalf("BuildBrushCommand 失败: %v", err)
	}
	if cmd.Dir != filepath.Clean(workDir) {
		t.Fatalf("cmd.Dir 未隔离到工作目录: got=%s want=%s", cmd.Dir, workDir)
	}
	joined := strings.Join(cmd.Args, " ")
	if !strings.Contains(joined, "--total-train-iters 1000") || !strings.Contains(joined, "--max-splats 500000") || !strings.Contains(joined, "--sh-degree 0") {
		t.Fatalf("Brush 1.0 参数不符合预期: %s", joined)
	}
	cmdSH3, err := BuildBrushCommand(context.Background(), BrushOptions{
		BrushExe:   "brush.exe",
		DatasetDir: filepath.Join(tmp, "data"),
		ExportDir:  exportDir,
		WorkDir:    workDir,
		SHDegree:   3,
	})
	if err != nil {
		t.Fatalf("BuildBrushCommand(SH=3) 失败: %v", err)
	}
	if joined3 := strings.Join(cmdSH3.Args, " "); !strings.Contains(joined3, "--sh-degree 3") {
		t.Fatalf("SH=3 未透传 --sh-degree 3: %s", joined3)
	}
	var foundRustLog bool
	for _, kv := range cmd.Env {
		if strings.HasPrefix(kv, "RUST_LOG=") {
			if kv != "RUST_LOG="+DefaultBrushRustLog {
				t.Fatalf("RUST_LOG 不符合预期: %s", kv)
			}
			foundRustLog = true
		}
	}
	if !foundRustLog {
		t.Fatal("未注入 RUST_LOG")
	}
}
