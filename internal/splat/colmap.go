// 文件说明：OpenSfM reconstruction.json → COLMAP sparse/0 文本格式转换器。
// 核心职责：
// 1. 直接从 reconstruction.json 选择注册影像最多的连通分量，绕开引擎自带 export_colmap.py 对 features/matches 的强依赖；
// 2. 将 brown → FULL_OPENCV、perspective → PINHOLE/RADIAL、fisheye → RADIAL_FISHEYE、fisheye_opencv → OPENCV_FISHEYE；
// 3. 稳健处理轴角到四元数的转换（含零旋转保护），确定性排序输出 cameras.txt、images.txt、points3D.txt；
// 4. 提供 reference_lla.json 读取与重投影前向校验 helper，供后续训练与 3D Tiles 地理配准复用。

package splat

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ReferenceLLA 对应 opensfm/reference_lla.json 的局部 ENU 原点经纬度与高程。
// 注意：OpenSfM 在 AeroMesh 中输出的 altitude 通常为 0.0，此时 reconstruction.json 的 Z 值本身已是原始高程，
// 后续做 3D Tiles 锚定时切勿再额外叠加平均海拔。
type ReferenceLLA struct {
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Altitude  float64 `json:"altitude"`
}

// Reconstruction 对应 opensfm/reconstruction.json 数组中的单个连通分量。
type Reconstruction struct {
	Cameras map[string]Camera `json:"cameras"`
	Shots   map[string]Shot   `json:"shots"`
	Points  map[string]Point  `json:"points"`
}

// Camera 描述 OpenSfM 相机内参与畸变参数（归一化坐标，normalizer = max(width, height)）。
type Camera struct {
	ProjectionType string  `json:"projection_type"`
	Width          int     `json:"width"`
	Height         int     `json:"height"`
	Focal          float64 `json:"focal"`
	FocalX         float64 `json:"focal_x"`
	FocalY         float64 `json:"focal_y"`
	CX             float64 `json:"c_x"`
	CY             float64 `json:"c_y"`
	K1             float64 `json:"k1"`
	K2             float64 `json:"k2"`
	K3             float64 `json:"k3"`
	K4             float64 `json:"k4"`
	P1             float64 `json:"p1"`
	P2             float64 `json:"p2"`
}

// Shot 描述单张已注册影像的外参（world → camera）。
type Shot struct {
	Camera      string     `json:"camera"`
	Rotation    [3]float64 `json:"rotation"`
	Translation [3]float64 `json:"translation"`
}

// Point 描述稀疏 3D 点。
type Point struct {
	Coordinates [3]float64 `json:"coordinates"`
	Color       [3]float64 `json:"color"`
}

// ColmapCamera 表示转换后的 COLMAP 文本相机记录。
type ColmapCamera struct {
	ID     int
	Model  string
	Width  int
	Height int
	Params []float64
}

// ConvertOptions 控制 ConvertReconstructionToColmap 的可选行为。
type ConvertOptions struct {
	// IncludeImages 非空时仅导出集合内的影像文件名（用于按需过滤照片列表）。
	IncludeImages map[string]struct{}
	// AllowRelativeSubdir 保留原始 shot 名称作为 COLMAP image NAME；默认直接原样输出。
	// 当 photoDir 中照片位于平铺目录时通常即为文件名（如 DJI_0025.JPG）。
	ImageNameTransform func(name string) string
}

// ConvertStats 汇总一次转换的产出统计与校验信息。
type ConvertStats struct {
	ReconstructionCount int
	SelectedIndex       int
	CameraCount         int
	ImageCount          int
	PointCount          int
	SkippedImageCount   int
	CameraModels        map[string]int
	OutputDir           string
}

// LoadReferenceLLA 读取并校验 opensfm/reference_lla.json。
func LoadReferenceLLA(path string) (ReferenceLLA, error) {
	var lla ReferenceLLA
	data, err := os.ReadFile(path)
	if err != nil {
		return lla, err
	}
	if err := json.Unmarshal(data, &lla); err != nil {
		return lla, fmt.Errorf("解析 reference_lla.json 失败: %w", err)
	}
	if math.IsNaN(lla.Latitude) || math.IsNaN(lla.Longitude) || math.IsNaN(lla.Altitude) {
		return lla, errors.New("reference_lla.json 包含 NaN")
	}
	if lla.Latitude < -90 || lla.Latitude > 90 || lla.Longitude < -180 || lla.Longitude > 180 {
		return lla, fmt.Errorf("reference_lla.json 经纬度越界: lat=%.6f lon=%.6f", lla.Latitude, lla.Longitude)
	}
	return lla, nil
}

// LoadReconstructions 读取 opensfm/reconstruction.json。
func LoadReconstructions(path string) ([]Reconstruction, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var recs []Reconstruction
	if err := json.Unmarshal(data, &recs); err != nil {
		return nil, fmt.Errorf("解析 reconstruction.json 失败: %w", err)
	}
	if len(recs) == 0 {
		return nil, errors.New("reconstruction.json 为空，没有可用的重建分量")
	}
	return recs, nil
}

// SelectLargestReconstruction 选择已注册影像最多的连通分量。
func SelectLargestReconstruction(recs []Reconstruction) (int, Reconstruction, error) {
	if len(recs) == 0 {
		return -1, Reconstruction{}, errors.New("没有可用的重建分量")
	}
	bestIdx := -1
	bestShots := -1
	for i, r := range recs {
		if len(r.Shots) > bestShots {
			bestIdx = i
			bestShots = len(r.Shots)
		}
	}
	if bestShots <= 0 {
		return -1, Reconstruction{}, errors.New("reconstruction.json 中没有任何已注册影像")
	}
	return bestIdx, recs[bestIdx], nil
}

// CameraToColmap 将 OpenSfM 相机参数转换为 COLMAP 模型名称及参数数组。
// 参数顺序严格对齐 COLMAP src/colmap/sensor/models.h 与 OpenSfM export_colmap.py：
//   - PINHOLE:        fx fy cx cy
//   - RADIAL:         f cx cy k1 k2
//   - FULL_OPENCV:    fx fy cx cy k1 k2 p1 p2 k3 k4 k5 k6
//   - RADIAL_FISHEYE: f cx cy k1 k2
//   - OPENCV_FISHEYE: fx fy cx cy k1 k2 k3 k4
func CameraToColmap(id int, cam Camera) (ColmapCamera, error) {
	if cam.Width <= 0 || cam.Height <= 0 {
		return ColmapCamera{}, fmt.Errorf("相机尺寸非法: %dx%d", cam.Width, cam.Height)
	}
	normalizer := float64(cam.Width)
	if cam.Height > cam.Width {
		normalizer = float64(cam.Height)
	}
	cx := float64(cam.Width)*0.5 + normalizer*cam.CX
	cy := float64(cam.Height)*0.5 + normalizer*cam.CY

	proj := strings.ToLower(strings.TrimSpace(cam.ProjectionType))
	if proj == "" {
		return ColmapCamera{}, errors.New("相机 projection_type 为空")
	}

	resolveFocalXY := func() (float64, float64, error) {
		fx := cam.FocalX
		fy := cam.FocalY
		if fx <= 0 {
			fx = cam.Focal
		}
		if fy <= 0 {
			fy = fx
		}
		if fx <= 0 || fy <= 0 || math.IsNaN(fx) || math.IsNaN(fy) {
			return 0, 0, fmt.Errorf("相机焦距非法: focal=%v focal_x=%v focal_y=%v", cam.Focal, cam.FocalX, cam.FocalY)
		}
		return fx * normalizer, fy * normalizer, nil
	}

	switch proj {
	case "brown":
		fx, fy, err := resolveFocalXY()
		if err != nil {
			return ColmapCamera{}, err
		}
		return ColmapCamera{
			ID:     id,
			Model:  "FULL_OPENCV",
			Width:  cam.Width,
			Height: cam.Height,
			Params: []float64{fx, fy, cx, cy, cam.K1, cam.K2, cam.P1, cam.P2, cam.K3, 0, 0, 0},
		}, nil

	case "perspective":
		fx, fy, err := resolveFocalXY()
		if err != nil {
			return ColmapCamera{}, err
		}
		if math.Abs(cam.K1) < 1e-12 && math.Abs(cam.K2) < 1e-12 {
			return ColmapCamera{
				ID:     id,
				Model:  "PINHOLE",
				Width:  cam.Width,
				Height: cam.Height,
				Params: []float64{fx, fy, cx, cy},
			}, nil
		}
		f := fx
		return ColmapCamera{
			ID:     id,
			Model:  "RADIAL",
			Width:  cam.Width,
			Height: cam.Height,
			Params: []float64{f, cx, cy, cam.K1, cam.K2},
		}, nil

	case "fisheye":
		fx, _, err := resolveFocalXY()
		if err != nil {
			return ColmapCamera{}, err
		}
		return ColmapCamera{
			ID:     id,
			Model:  "RADIAL_FISHEYE",
			Width:  cam.Width,
			Height: cam.Height,
			Params: []float64{fx, cx, cy, cam.K1, cam.K2},
		}, nil

	case "fisheye_opencv":
		fx, fy, err := resolveFocalXY()
		if err != nil {
			return ColmapCamera{}, err
		}
		return ColmapCamera{
			ID:     id,
			Model:  "OPENCV_FISHEYE",
			Width:  cam.Width,
			Height: cam.Height,
			Params: []float64{fx, fy, cx, cy, cam.K1, cam.K2, cam.K3, cam.K4},
		}, nil

	default:
		return ColmapCamera{}, fmt.Errorf("暂不支持的 OpenSfM 相机模型: %q", cam.ProjectionType)
	}
}

// AngleAxisToQuaternion 将 OpenSfM 轴角向量转换为 COLMAP 单位四元数 [qw, qx, qy, qz]。
func AngleAxisToQuaternion(aa [3]float64) [4]float64 {
	angle := math.Sqrt(aa[0]*aa[0] + aa[1]*aa[1] + aa[2]*aa[2])
	if angle < 1e-12 {
		return [4]float64{1, 0, 0, 0}
	}
	half := angle * 0.5
	s := math.Sin(half) / angle
	return [4]float64{
		math.Cos(half),
		aa[0] * s,
		aa[1] * s,
		aa[2] * s,
	}
}

// RotateByAngleAxis 使用 Rodrigues 公式将三维向量按轴角旋转。
func RotateByAngleAxis(aa, v [3]float64) [3]float64 {
	theta := math.Sqrt(aa[0]*aa[0] + aa[1]*aa[1] + aa[2]*aa[2])
	if theta < 1e-12 {
		return v
	}
	kx, ky, kz := aa[0]/theta, aa[1]/theta, aa[2]/theta
	c := math.Cos(theta)
	s := math.Sin(theta)
	dot := kx*v[0] + ky*v[1] + kz*v[2]
	cx := ky*v[2] - kz*v[1]
	cy := kz*v[0] - kx*v[2]
	cz := kx*v[1] - ky*v[0]
	oneMinusC := 1.0 - c
	return [3]float64{
		v[0]*c + cx*s + kx*dot*oneMinusC,
		v[1]*c + cy*s + ky*dot*oneMinusC,
		v[2]*c + cz*s + kz*dot*oneMinusC,
	}
}

// RotateByQuaternion 使用单位四元数 [qw, qx, qy, qz] 旋转三维向量。
func RotateByQuaternion(q [4]float64, v [3]float64) [3]float64 {
	w, x, y, z := q[0], q[1], q[2], q[3]
	tx := 2.0 * (y*v[2] - z*v[1])
	ty := 2.0 * (z*v[0] - x*v[2])
	tz := 2.0 * (x*v[1] - y*v[0])
	return [3]float64{
		v[0] + w*tx + (y*tz - z*ty),
		v[1] + w*ty + (z*tx - x*tz),
		v[2] + w*tz + (x*ty - y*tx),
	}
}

// ConvertReconstructionFile 读取 reconstruction.json 并写出 outDir/{cameras,images,points3D}.txt。
func ConvertReconstructionFile(reconstructionPath, outDir string, opts ConvertOptions) (ConvertStats, error) {
	recs, err := LoadReconstructions(reconstructionPath)
	if err != nil {
		return ConvertStats{}, err
	}
	idx, rec, err := SelectLargestReconstruction(recs)
	if err != nil {
		return ConvertStats{}, err
	}
	stats, err := WriteColmapText(rec, outDir, opts)
	if err != nil {
		return ConvertStats{}, err
	}
	stats.ReconstructionCount = len(recs)
	stats.SelectedIndex = idx
	return stats, nil
}

// WriteColmapText 将单个 Reconstruction 确定性导出为 COLMAP 文本格式 sparse/0 文件。
func WriteColmapText(rec Reconstruction, outDir string, opts ConvertOptions) (ConvertStats, error) {
	stats := ConvertStats{
		CameraModels: make(map[string]int),
		OutputDir:    outDir,
	}
	if len(rec.Cameras) == 0 {
		return stats, errors.New("reconstruction 不包含任何相机")
	}
	if len(rec.Shots) == 0 {
		return stats, errors.New("reconstruction 不包含任何已注册影像")
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return stats, fmt.Errorf("创建 COLMAP 输出目录失败: %w", err)
	}

	// 1. 排序并转换相机
	camKeys := make([]string, 0, len(rec.Cameras))
	for k := range rec.Cameras {
		camKeys = append(camKeys, k)
	}
	sort.Strings(camKeys)

	camIDMap := make(map[string]int, len(camKeys))
	colmapCams := make([]ColmapCamera, 0, len(camKeys))
	for i, k := range camKeys {
		cc, err := CameraToColmap(i+1, rec.Cameras[k])
		if err != nil {
			return stats, fmt.Errorf("转换相机 %q 失败: %w", k, err)
		}
		camIDMap[k] = cc.ID
		colmapCams = append(colmapCams, cc)
		stats.CameraModels[cc.Model]++
	}
	stats.CameraCount = len(colmapCams)

	// 2. 写出 cameras.txt
	if err := writeCamerasTxt(filepath.Join(outDir, "cameras.txt"), colmapCams); err != nil {
		return stats, err
	}

	// 3. 排序并写出 images.txt（每张影像占两行，第二行留空以保持 COLMAP 规范）
	shotKeys := make([]string, 0, len(rec.Shots))
	for k := range rec.Shots {
		if opts.IncludeImages != nil {
			if _, ok := opts.IncludeImages[k]; !ok {
				stats.SkippedImageCount++
				continue
			}
		}
		shotKeys = append(shotKeys, k)
	}
	if len(shotKeys) == 0 {
		return stats, errors.New("过滤后没有任何可导出的影像")
	}
	sort.Strings(shotKeys)

	if err := writeImagesTxt(filepath.Join(outDir, "images.txt"), shotKeys, rec.Shots, camIDMap, opts.ImageNameTransform); err != nil {
		return stats, err
	}
	stats.ImageCount = len(shotKeys)

	// 4. 排序并写出 points3D.txt
	ptKeys := make([]string, 0, len(rec.Points))
	for k := range rec.Points {
		ptKeys = append(ptKeys, k)
	}
	sort.Slice(ptKeys, func(i, j int) bool {
		ni, ei := strconv.ParseInt(ptKeys[i], 10, 64)
		nj, ej := strconv.ParseInt(ptKeys[j], 10, 64)
		if ei == nil && ej == nil {
			return ni < nj
		}
		return ptKeys[i] < ptKeys[j]
	})

	if err := writePoints3DTxt(filepath.Join(outDir, "points3D.txt"), ptKeys, rec.Points); err != nil {
		return stats, err
	}
	stats.PointCount = len(ptKeys)

	return stats, nil
}

func writeCamerasTxt(path string, cams []ColmapCamera) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 64*1024)
	if _, err := fmt.Fprintf(w, "# Camera list with one line of data per camera:\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "#   CAMERA_ID, MODEL, WIDTH, HEIGHT, PARAMS[]\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "# Number of cameras: %d\n", len(cams)); err != nil {
		return err
	}
	var b strings.Builder
	for _, c := range cams {
		b.Reset()
		fmt.Fprintf(&b, "%d %s %d %d", c.ID, c.Model, c.Width, c.Height)
		for _, p := range c.Params {
			b.WriteByte(' ')
			b.WriteString(strconv.FormatFloat(p, 'f', 10, 64))
		}
		b.WriteByte('\n')
		if _, err := w.WriteString(b.String()); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writeImagesTxt(path string, shotKeys []string, shots map[string]Shot, camIDMap map[string]int, nameTransform func(string) string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 64*1024)
	if _, err := fmt.Fprintf(w, "# Image list with two lines of data per image:\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "#   IMAGE_ID, QW, QX, QY, QZ, TX, TY, TZ, CAMERA_ID, NAME\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "#   POINTS2D[] as (X, Y, POINT3D_ID)\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "# Number of images: %d, mean observations per image: 0\n", len(shotKeys)); err != nil {
		return err
	}
	for i, key := range shotKeys {
		s := shots[key]
		cid, ok := camIDMap[s.Camera]
		if !ok {
			return fmt.Errorf("影像 %q 引用的相机 %q 不存在", key, s.Camera)
		}
		q := AngleAxisToQuaternion(s.Rotation)
		name := key
		if nameTransform != nil {
			name = nameTransform(key)
		}
		if _, err := fmt.Fprintf(
			w,
			"%d %s %s %s %s %s %s %s %d %s\n\n",
			i+1,
			strconv.FormatFloat(q[0], 'f', 10, 64),
			strconv.FormatFloat(q[1], 'f', 10, 64),
			strconv.FormatFloat(q[2], 'f', 10, 64),
			strconv.FormatFloat(q[3], 'f', 10, 64),
			strconv.FormatFloat(s.Translation[0], 'f', 10, 64),
			strconv.FormatFloat(s.Translation[1], 'f', 10, 64),
			strconv.FormatFloat(s.Translation[2], 'f', 10, 64),
			cid,
			name,
		); err != nil {
			return err
		}
	}
	return w.Flush()
}

func writePoints3DTxt(path string, ptKeys []string, pts map[string]Point) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 256*1024)
	if _, err := fmt.Fprintf(w, "# 3D point list with one line of data per point:\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "#   POINT3D_ID, X, Y, Z, R, G, B, ERROR, TRACK[] as (IMAGE_ID, POINT2D_IDX)\n"); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "# Number of points: %d, mean track length: 0\n", len(ptKeys)); err != nil {
		return err
	}
	var line strings.Builder
	for i, k := range ptKeys {
		p := pts[k]
		line.Reset()
		line.WriteString(strconv.Itoa(i + 1))
		line.WriteByte(' ')
		line.WriteString(strconv.FormatFloat(p.Coordinates[0], 'f', 8, 64))
		line.WriteByte(' ')
		line.WriteString(strconv.FormatFloat(p.Coordinates[1], 'f', 8, 64))
		line.WriteByte(' ')
		line.WriteString(strconv.FormatFloat(p.Coordinates[2], 'f', 8, 64))
		line.WriteByte(' ')
		line.WriteString(strconv.Itoa(clampByte(p.Color[0])))
		line.WriteByte(' ')
		line.WriteString(strconv.Itoa(clampByte(p.Color[1])))
		line.WriteByte(' ')
		line.WriteString(strconv.Itoa(clampByte(p.Color[2])))
		line.WriteString(" 0\n")
		if _, err := w.WriteString(line.String()); err != nil {
			return err
		}
	}
	return w.Flush()
}

func clampByte(v float64) int {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	if v >= 255 {
		return 255
	}
	return int(math.Round(v))
}

// ProjectionCheck 记录单张影像的稀疏点前向与成像区落点统计。
type ProjectionCheck struct {
	ImageName    string
	InFrontCount int
	InFrameCount int
}

// VerifyShotProjections 使用导出的 COLMAP 四元数/平移与相机内参（忽略畸变的线性针孔近似）
// 检查稀疏点是否正常位于相机前方并落入画面，用于验证外参与内参转换方向无误。
func VerifyShotProjections(rec Reconstruction, maxShots int) ([]ProjectionCheck, error) {
	shotKeys := make([]string, 0, len(rec.Shots))
	for k := range rec.Shots {
		shotKeys = append(shotKeys, k)
	}
	sort.Strings(shotKeys)
	if maxShots > 0 && len(shotKeys) > maxShots {
		shotKeys = shotKeys[:maxShots]
	}

	checks := make([]ProjectionCheck, 0, len(shotKeys))
	for _, k := range shotKeys {
		s := rec.Shots[k]
		rawCam, ok := rec.Cameras[s.Camera]
		if !ok {
			return nil, fmt.Errorf("影像 %q 引用的相机 %q 不存在", k, s.Camera)
		}
		cc, err := CameraToColmap(1, rawCam)
		if err != nil {
			return nil, err
		}
		var fx, fy, cx, cy float64
		switch cc.Model {
		case "PINHOLE", "FULL_OPENCV", "OPENCV_FISHEYE":
			fx, fy, cx, cy = cc.Params[0], cc.Params[1], cc.Params[2], cc.Params[3]
		case "RADIAL", "RADIAL_FISHEYE":
			fx, fy, cx, cy = cc.Params[0], cc.Params[0], cc.Params[1], cc.Params[2]
		default:
			return nil, fmt.Errorf("不支持校验的相机模型: %s", cc.Model)
		}
		q := AngleAxisToQuaternion(s.Rotation)
		var inFront, inFrame int
		for _, p := range rec.Points {
			pc := RotateByQuaternion(q, p.Coordinates)
			pc[0] += s.Translation[0]
			pc[1] += s.Translation[1]
			pc[2] += s.Translation[2]
			if pc[2] <= 0 {
				continue
			}
			inFront++
			u := fx*(pc[0]/pc[2]) + cx
			v := fy*(pc[1]/pc[2]) + cy
			if u >= 0 && u < float64(cc.Width) && v >= 0 && v < float64(cc.Height) {
				inFrame++
			}
		}
		checks = append(checks, ProjectionCheck{
			ImageName:    k,
			InFrontCount: inFront,
			InFrameCount: inFrame,
		})
	}
	return checks, nil
}
