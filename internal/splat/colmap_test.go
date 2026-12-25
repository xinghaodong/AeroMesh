// 文件说明：splat 包单元测试与本机真实 OpenSfM 数据集回归校验。
// 覆盖内容：
// 1. 各类相机模型（brown/perspective/fisheye/fisheye_opencv）参数映射与异常输入；
// 2. 轴角 → 四元数旋转等价性（含零旋转保护）；
// 3. 多连通分量选择、影像过滤、确定性排序与输出文本格式校验；
// 4. 若本机存在 D:\AeroMesh\workspace\data 下的真实任务，自动做前向重投影与 reference_lla 校验。

package splat

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestAngleAxisToQuaternionAndRotationEquivalence(t *testing.T) {
	// 零旋转保护
	q0 := AngleAxisToQuaternion([3]float64{0, 0, 0})
	if q0 != [4]float64{1, 0, 0, 0} {
		t.Fatalf("零旋转四元数错误: %v", q0)
	}

	// 真实样本旋转向量：验证 Rodrigues 旋转与四元数旋转完全等价且四元数为单位长度
	cases := [][3]float64{
		{-2.8327739225, 1.3013355741, -0.007954098},
		{0.1, -0.2, 0.3},
		{math.Pi, 0, 0},
		{0, -math.Pi * 0.5, 0},
	}
	pt := [3]float64{-7.94727178, 3.10893128, 163.20140708}
	for _, aa := range cases {
		q := AngleAxisToQuaternion(aa)
		norm := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
		if !almostEqual(norm, 1.0, 1e-12) {
			t.Fatalf("四元数非单位长度: aa=%v norm=%v", aa, norm)
		}
		r1 := RotateByAngleAxis(aa, pt)
		r2 := RotateByQuaternion(q, pt)
		for i := 0; i < 3; i++ {
			if !almostEqual(r1[i], r2[i], 1e-9) {
				t.Fatalf("旋转结果不一致: aa=%v axis=%d rodrigues=%.12f quat=%.12f", aa, i, r1[i], r2[i])
			}
		}
	}
}

func TestCameraToColmapModels(t *testing.T) {
	// brown -> FULL_OPENCV（使用 229dc9cd 的真实内参）
	brown, err := CameraToColmap(1, Camera{
		ProjectionType: "brown",
		Width:          4000,
		Height:         2250,
		FocalX:         0.5598155057838022,
		FocalY:         0.5598155057838022,
		CX:             -0.004993442366625475,
		CY:             0.0057905942943361904,
		K1:             0.007573624334693461,
		K2:             0.0028060838863890655,
		P1:             -0.00034472146293221316,
		P2:             0.0018742560582950165,
		K3:             0.007918445003972787,
	})
	if err != nil {
		t.Fatalf("brown 转换失败: %v", err)
	}
	if brown.Model != "FULL_OPENCV" || len(brown.Params) != 12 {
		t.Fatalf("期望 FULL_OPENCV(12)，实际 %s(%d)", brown.Model, len(brown.Params))
	}
	if !almostEqual(brown.Params[0], 0.5598155057838022*4000, 1e-9) {
		t.Fatalf("fx 错误: %v", brown.Params[0])
	}
	if !almostEqual(brown.Params[2], 2000+4000*(-0.004993442366625475), 1e-9) {
		t.Fatalf("cx 错误: %v", brown.Params[2])
	}
	if brown.Params[8] != 0.007918445003972787 || brown.Params[9] != 0 || brown.Params[10] != 0 || brown.Params[11] != 0 {
		t.Fatalf("k3..k6 顺序错误: %v", brown.Params[8:])
	}

	// perspective 无畸变 -> PINHOLE
	pin, err := CameraToColmap(2, Camera{
		ProjectionType: "perspective",
		Width:          4000,
		Height:         2250,
		Focal:          0.555725,
	})
	if err != nil {
		t.Fatalf("perspective 无畸变失败: %v", err)
	}
	if pin.Model != "PINHOLE" || len(pin.Params) != 4 {
		t.Fatalf("期望 PINHOLE(4)，实际 %s(%d)", pin.Model, len(pin.Params))
	}

	// perspective 有畸变 -> RADIAL
	rad, err := CameraToColmap(3, Camera{
		ProjectionType: "perspective",
		Width:          4000,
		Height:         2250,
		Focal:          0.6,
		K1:             -0.01,
		K2:             0.002,
	})
	if err != nil {
		t.Fatalf("perspective 有畸变失败: %v", err)
	}
	if rad.Model != "RADIAL" || len(rad.Params) != 5 {
		t.Fatalf("期望 RADIAL(5)，实际 %s(%d)", rad.Model, len(rad.Params))
	}

	// fisheye -> RADIAL_FISHEYE
	fe, err := CameraToColmap(4, Camera{
		ProjectionType: "fisheye",
		Width:          3000,
		Height:         4000,
		Focal:          0.4,
		K1:             0.1,
		K2:             -0.02,
	})
	if err != nil {
		t.Fatalf("fisheye 失败: %v", err)
	}
	if fe.Model != "RADIAL_FISHEYE" || len(fe.Params) != 5 || !almostEqual(fe.Params[0], 1600, 1e-9) {
		t.Fatalf("fisheye 输出异常: %+v", fe)
	}

	// fisheye_opencv -> OPENCV_FISHEYE
	feCV, err := CameraToColmap(5, Camera{
		ProjectionType: "fisheye_opencv",
		Width:          2000,
		Height:         1000,
		FocalX:         0.5,
		FocalY:         0.5,
		K1:             0.01,
		K2:             0.02,
		K3:             0.03,
		K4:             0.04,
	})
	if err != nil {
		t.Fatalf("fisheye_opencv 失败: %v", err)
	}
	if feCV.Model != "OPENCV_FISHEYE" || len(feCV.Params) != 8 {
		t.Fatalf("fisheye_opencv 输出异常: %+v", feCV)
	}

	// 不支持模型应报错
	if _, err := CameraToColmap(6, Camera{ProjectionType: "spherical", Width: 2000, Height: 1000, Focal: 0.5}); err == nil {
		t.Fatal("期望 spherical 报错")
	}
}

func TestWriteColmapTextAndSelectLargest(t *testing.T) {
	recs := []Reconstruction{
		{
			Cameras: map[string]Camera{"c": {ProjectionType: "perspective", Width: 100, Height: 100, Focal: 1.0}},
			Shots:   map[string]Shot{"a.jpg": {Camera: "c"}},
		},
		{
			Cameras: map[string]Camera{"c1": {ProjectionType: "brown", Width: 4000, Height: 2250, FocalX: 0.56, FocalY: 0.56, K1: 0.01}},
			Shots: map[string]Shot{
				"b.jpg": {Camera: "c1", Rotation: [3]float64{0, 0, 0}, Translation: [3]float64{1, 2, 3}},
				"a.jpg": {Camera: "c1", Rotation: [3]float64{0.1, -0.2, 0.3}, Translation: [3]float64{0, 0, 10}},
				"skip":  {Camera: "c1", Rotation: [3]float64{0, 0, 0}, Translation: [3]float64{0, 0, 10}},
			},
			Points: map[string]Point{
				"10": {Coordinates: [3]float64{0, 0, 20}, Color: [3]float64{260, -5, 127.6}},
				"2":  {Coordinates: [3]float64{1, 2, 30}, Color: [3]float64{10, 20, 30}},
			},
		},
	}

	idx, best, err := SelectLargestReconstruction(recs)
	if err != nil || idx != 1 {
		t.Fatalf("期望选中分量 1，实际 idx=%d err=%v", idx, err)
	}

	outDir := filepath.Join(t.TempDir(), "sparse", "0")
	stats, err := WriteColmapText(best, outDir, ConvertOptions{
		IncludeImages: map[string]struct{}{"a.jpg": {}, "b.jpg": {}},
	})
	if err != nil {
		t.Fatalf("WriteColmapText 失败: %v", err)
	}
	if stats.CameraCount != 1 || stats.ImageCount != 2 || stats.PointCount != 2 || stats.SkippedImageCount != 1 {
		t.Fatalf("统计异常: %+v", stats)
	}

	// 检查 points3D.txt 是否按数值 ID 排序且 RGB 已 clamp
	ptsRaw, err := os.ReadFile(filepath.Join(outDir, "points3D.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var ptLines []string
	for _, line := range strings.Split(string(ptsRaw), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			ptLines = append(ptLines, line)
		}
	}
	if len(ptLines) != 2 {
		t.Fatalf("points3D 行数错误: %d", len(ptLines))
	}
	// 第一行是原 ID=2（坐标 1 2 30），第二行是原 ID=10（RGB clamp 后 255 0 128）
	fields1 := strings.Fields(ptLines[0])
	fields2 := strings.Fields(ptLines[1])
	if fields1[0] != "1" || !strings.HasPrefix(fields1[3], "30.") {
		t.Fatalf("第一行排序错误: %s", ptLines[0])
	}
	if fields2[0] != "2" || fields2[4] != "255" || fields2[5] != "0" || fields2[6] != "128" {
		t.Fatalf("RGB clamp 错误: %s", ptLines[1])
	}

	// 检查 images.txt 每张图占两行（含空观测行）且按名称排序
	imgRaw, err := os.ReadFile(filepath.Join(outDir, "images.txt"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(string(imgRaw), "\n"), "\n")
	// 4 行注释 + 2 * (1 行 pose + 1 空行) = 8 行；去掉末尾空行后第 5 行是 a.jpg，第 7 行是 b.jpg
	if len(lines) < 7 {
		t.Fatalf("images.txt 行数不足: %d\n%s", len(lines), string(imgRaw))
	}
	if !strings.HasSuffix(lines[4], " 1 a.jpg") || lines[5] != "" || !strings.HasSuffix(lines[6], " 1 b.jpg") {
		t.Fatalf("images.txt 格式错误:\n%s", string(imgRaw))
	}
}

func TestRealWorkspaceReconstructionsIfPresent(t *testing.T) {
	samples := []string{
		`D:\AeroMesh\workspace\data\229dc9cd-9f90-4e9e-9115-27b96faf8bb7`,
		`D:\AeroMesh\workspace\data\579c87aa-e084-47f9-a539-0bb044bd1b11`,
	}
	tested := 0
	for _, taskDir := range samples {
		recPath := filepath.Join(taskDir, "opensfm", "reconstruction.json")
		llaPath := filepath.Join(taskDir, "opensfm", "reference_lla.json")
		if _, err := os.Stat(recPath); err != nil {
			continue
		}
		tested++

		lla, err := LoadReferenceLLA(llaPath)
		if err != nil {
			t.Fatalf("%s reference_lla 读取失败: %v", taskDir, err)
		}
		if lla.Latitude == 0 && lla.Longitude == 0 {
			t.Fatalf("%s reference_lla 坐标全零", taskDir)
		}

		outDir := filepath.Join(t.TempDir(), filepath.Base(taskDir), "sparse", "0")
		stats, err := ConvertReconstructionFile(recPath, outDir, ConvertOptions{})
		if err != nil {
			t.Fatalf("%s 转换失败: %v", taskDir, err)
		}
		if stats.CameraCount == 0 || stats.ImageCount == 0 || stats.PointCount == 0 {
			t.Fatalf("%s 导出结果为空: %+v", taskDir, stats)
		}
		if stats.CameraModels["FULL_OPENCV"] == 0 {
			t.Fatalf("%s 期望包含 FULL_OPENCV 相机模型，实际: %+v", taskDir, stats.CameraModels)
		}

		// 验证 cameras.txt 每行参数个数与模型严格匹配
		camRaw, err := os.ReadFile(filepath.Join(outDir, "cameras.txt"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(camRaw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if fields[1] == "FULL_OPENCV" && len(fields) != 16 {
				t.Fatalf("FULL_OPENCV 行字段数应为 16 (id+model+w+h+12)，实际 %d: %s", len(fields), line)
			}
			for _, f := range fields[4:] {
				v, perr := strconv.ParseFloat(f, 64)
				if perr != nil || math.IsNaN(v) || math.IsInf(v, 0) {
					t.Fatalf("cameras.txt 含非法数值 %q: %s", f, line)
				}
			}
		}

		// 验证前 3 帧有足够稀疏点落在相机前方且进入画面
		recs, err := LoadReconstructions(recPath)
		if err != nil {
			t.Fatal(err)
		}
		_, rec, err := SelectLargestReconstruction(recs)
		if err != nil {
			t.Fatal(err)
		}
		checks, err := VerifyShotProjections(rec, 3)
		if err != nil {
			t.Fatalf("%s 重投影校验失败: %v", taskDir, err)
		}
		for _, ck := range checks {
			if ck.InFrontCount == 0 || ck.InFrameCount == 0 {
				t.Fatalf("%s 帧 %s 投影异常: inFront=%d inFrame=%d", taskDir, ck.ImageName, ck.InFrontCount, ck.InFrameCount)
			}
			t.Logf("%s [%s] inFront=%d/%d inFrame=%d (lat=%.5f lon=%.5f alt=%.1f)",
				filepath.Base(taskDir)[:8], ck.ImageName, ck.InFrontCount, stats.PointCount, ck.InFrameCount,
				lla.Latitude, lla.Longitude, lla.Altitude)
		}
	}
	if tested == 0 {
		t.Skip("本机未发现 D:\\AeroMesh\\workspace\\data 真实样本，跳过真实数据回归")
	}
}
