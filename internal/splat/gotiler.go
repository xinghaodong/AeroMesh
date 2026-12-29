// 文件说明：gotiler 3D Tiles 1.1 转换封装、PLY 包围盒扫描与精确 ENU→ECEF 配准回写。
// 核心职责：
// 1. 流式解析标准 binary_little_endian 高斯 .ply 顶点包围盒（百万级点云仅占常量内存）；
// 2. 调用 gotiler splats 生成带 SPZ 压缩的 OGC 3D Tiles 1.1（KHR_gaussian_splatting_compression_spz_2）；
// 3. 解决 gotiler 将包围盒底部中心锚到 (lon,lat,height) 带来的局部偏移问题：
//    基于 reference_lla.json（ENU 原点）与原始包围盒底部中心偏移，直接回写精确列主序 ENU→ECEF 4×4 transform。

package splat

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	wgs84SemiMajor = 6378137.0
	wgs84InvFlat   = 298.257223563
	wgs84Flattening = 1.0 / wgs84InvFlat
	wgs84Ecc2      = 2*wgs84Flattening - wgs84Flattening*wgs84Flattening
)

// BBox3D 表示三维轴对齐包围盒。
type BBox3D struct {
	Min [3]float64
	Max [3]float64
	Count int64
}

// BottomCenter 返回包围盒底面中心 ((minX+maxX)/2, (minY+maxY)/2, minZ)。
// 这正是 gotiler splats 在 --input-up-axis z 模式下执行局部居中平移时对齐到原点的锚点。
func (b BBox3D) BottomCenter() [3]float64 {
	return [3]float64{
		(b.Min[0] + b.Max[0]) * 0.5,
		(b.Min[1] + b.Max[1]) * 0.5,
		b.Min[2],
	}
}

// ReadPLYBounds 流式扫描 binary_little_endian 高斯 .ply 的 x/y/z 顶点包围盒。
func ReadPLYBounds(plyPath string) (BBox3D, error) {
	f, err := os.Open(plyPath)
	if err != nil {
		return BBox3D{}, err
	}
	defer f.Close()

	r := bufio.NewReaderSize(f, 256*1024)
	var isBinaryLE bool
	var inVertex bool
	var vertexCount int64
	var propIndex int
	var xIdx, yIdx, zIdx = -1, -1, -1
	var propTypes []string
	var headerDone bool

	for {
		line, err := r.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return BBox3D{}, fmt.Errorf("读取 PLY 头失败: %w", err)
		}
		trimmed := strings.TrimSpace(line)
		fields := strings.Fields(trimmed)
		if len(fields) > 0 {
			switch fields[0] {
			case "format":
				if len(fields) >= 3 && fields[1] == "binary_little_endian" {
					isBinaryLE = true
				}
			case "element":
				if len(fields) >= 3 {
					inVertex = fields[1] == "vertex"
					if inVertex {
						n, perr := strconv.ParseInt(fields[2], 10, 64)
						if perr != nil || n <= 0 {
							return BBox3D{}, fmt.Errorf("PLY vertex 数量非法: %q", fields[2])
						}
						vertexCount = n
						propIndex = 0
						propTypes = propTypes[:0]
					}
				}
			case "property":
				if inVertex && len(fields) >= 3 {
					if fields[1] == "list" {
						return BBox3D{}, errors.New("vertex 元素不支持 list 属性")
					}
					switch fields[2] {
					case "x":
						xIdx = propIndex
					case "y":
						yIdx = propIndex
					case "z":
						zIdx = propIndex
					}
					propTypes = append(propTypes, fields[1])
					propIndex++
				}
			case "end_header":
				headerDone = true
			}
		}
		if headerDone {
			break
		}
		if errors.Is(err, io.EOF) {
			return BBox3D{}, errors.New("PLY 文件缺少 end_header")
		}
	}

	if !isBinaryLE {
		return BBox3D{}, errors.New("仅支持 binary_little_endian 格式的高斯 PLY")
	}
	if vertexCount <= 0 || xIdx < 0 || yIdx < 0 || zIdx < 0 {
		return BBox3D{}, fmt.Errorf("PLY 缺少有效顶点或 x/y/z 属性 (count=%d x=%d y=%d z=%d)", vertexCount, xIdx, yIdx, zIdx)
	}

	offsets := make([]int, len(propTypes))
	stride := 0
	for i, pt := range propTypes {
		sz, err := plyScalarSize(pt)
		if err != nil {
			return BBox3D{}, err
		}
		offsets[i] = stride
		stride += sz
	}

	readScalar := func(rec []byte, idx int) (float64, error) {
		off := offsets[idx]
		switch propTypes[idx] {
		case "float", "float32":
			return float64(math.Float32frombits(binary.LittleEndian.Uint32(rec[off : off+4]))), nil
		case "double", "float64":
			return math.Float64frombits(binary.LittleEndian.Uint64(rec[off : off+8])), nil
		default:
			return 0, fmt.Errorf("x/y/z 属性类型不支持: %s", propTypes[idx])
		}
	}

	// 批量读取减少 syscall 次数
	batchVerts := 4096
	buf := make([]byte, stride*batchVerts)
	bbox := BBox3D{
		Min: [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)},
		Max: [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)},
	}

	remaining := vertexCount
	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return BBox3D{}, fmt.Errorf("读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			rec := chunk[i*stride : (i+1)*stride]
			x, err := readScalar(rec, xIdx)
			if err != nil {
				return BBox3D{}, err
			}
			y, err := readScalar(rec, yIdx)
			if err != nil {
				return BBox3D{}, err
			}
			z, err := readScalar(rec, zIdx)
			if err != nil {
				return BBox3D{}, err
			}
			if math.IsNaN(x) || math.IsNaN(y) || math.IsNaN(z) || math.IsInf(x, 0) || math.IsInf(y, 0) || math.IsInf(z, 0) {
				continue
			}
			if x < bbox.Min[0] {
				bbox.Min[0] = x
			}
			if y < bbox.Min[1] {
				bbox.Min[1] = y
			}
			if z < bbox.Min[2] {
				bbox.Min[2] = z
			}
			if x > bbox.Max[0] {
				bbox.Max[0] = x
			}
			if y > bbox.Max[1] {
				bbox.Max[1] = y
			}
			if z > bbox.Max[2] {
				bbox.Max[2] = z
			}
			bbox.Count++
		}
		remaining -= int64(n)
	}
	if bbox.Count == 0 {
		return BBox3D{}, errors.New("PLY 中没有有效有限坐标顶点")
	}
	return bbox, nil
}

func plyScalarSize(t string) (int, error) {
	switch t {
	case "char", "int8", "uchar", "uint8":
		return 1, nil
	case "short", "int16", "ushort", "uint16":
		return 2, nil
	case "int", "int32", "uint", "uint32", "float", "float32":
		return 4, nil
	case "double", "float64":
		return 8, nil
	default:
		return 0, fmt.Errorf("未知 PLY 标量类型: %q", t)
	}
}

// ENUToECEFTransform 返回与 Cesium.Transforms.eastNorthUpToFixedFrame(fromDegrees(lon, lat, height))
// 数学等价、并在其右乘局部 ENU 平移 offset=[east, north, up] 后的 16 元素列主序 4×4 变换矩阵。
func ENUToECEFTransform(lla ReferenceLLA, enuOffset [3]float64) [16]float64 {
	lat := lla.Latitude * math.Pi / 180.0
	lon := lla.Longitude * math.Pi / 180.0
	sinLat, cosLat := math.Sin(lat), math.Cos(lat)
	sinLon, cosLon := math.Sin(lon), math.Cos(lon)

	// WGS84 大地坐标 → ECEF 原点
	n := wgs84SemiMajor / math.Sqrt(1.0-wgs84Ecc2*sinLat*sinLat)
	ox := (n + lla.Altitude) * cosLat * cosLon
	oy := (n + lla.Altitude) * cosLat * sinLon
	oz := (n*(1.0-wgs84Ecc2) + lla.Altitude) * sinLat

	// ENU 基向量（列向量）
	east := [3]float64{-sinLon, cosLon, 0}
	north := [3]float64{-sinLat * cosLon, -sinLat * sinLon, cosLat}
	up := [3]float64{cosLat * cosLon, cosLat * sinLon, sinLat}

	// 将局部偏移 enuOffset 折算进平移列，确保与 gotiler 底部中心居中操作精确抵消
	tx := ox + east[0]*enuOffset[0] + north[0]*enuOffset[1] + up[0]*enuOffset[2]
	ty := oy + east[1]*enuOffset[0] + north[1]*enuOffset[1] + up[1]*enuOffset[2]
	tz := oz + east[2]*enuOffset[0] + north[2]*enuOffset[1] + up[2]*enuOffset[2]

	return [16]float64{
		east[0], east[1], east[2], 0,
		north[0], north[1], north[2], 0,
		up[0], up[1], up[2], 0,
		tx, ty, tz, 1,
	}
}

// PatchTilesetTransform 将 tileset.json 根节点的 transform 覆写为指定 4×4 列主序矩阵，
// 并在单瓦片场景下兜底修复 gotiler v3.2.0 写入 geometricError=0 导致 Cesium 跳过加载内容的问题。
func PatchTilesetTransform(tilesetPath string, transform [16]float64) error {
	return normalizeTilesetJSON(tilesetPath, &transform)
}

// EnsureTilesetGeometricErrorFloor 确保含 root.content 的 tileset.json 具备正值 geometricError。
func EnsureTilesetGeometricErrorFloor(tilesetPath string) error {
	return normalizeTilesetJSON(tilesetPath, nil)
}

func normalizeTilesetJSON(tilesetPath string, transform *[16]float64) error {
	raw, err := os.ReadFile(tilesetPath)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("解析 tileset.json 失败: %w", err)
	}
	rootObj, ok := doc["root"].(map[string]any)
	if !ok {
		return errors.New("tileset.json 缺少 root 对象")
	}
	if transform != nil {
		mat := make([]float64, 16)
		copy(mat, transform[:])
		rootObj["transform"] = mat
	}

	// gotiler v3.2.0 在仅生成 1 个叶子瓦片时会将 top-level 与 root geometricError 均写为 0，
	// 实测 Cesium 1.148.1 在此情况下不会请求 root.content (data/tile_0.glb) 导致画布纯黑。
	if _, hasContent := rootObj["content"]; hasContent {
		floor := computeGeometricErrorFloor(rootObj)
		if asFloat(rootObj["geometricError"]) <= 0 {
			rootObj["geometricError"] = floor
		}
		if asFloat(doc["geometricError"]) <= 0 {
			doc["geometricError"] = asFloat(rootObj["geometricError"])
		}
	}

	out, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	return os.WriteFile(tilesetPath, out, 0o644)
}

func computeGeometricErrorFloor(rootObj map[string]any) float64 {
	const defaultFloor = 500.0
	bv, ok := rootObj["boundingVolume"].(map[string]any)
	if !ok {
		return defaultFloor
	}
	rawBox, ok := bv["box"].([]any)
	if !ok || len(rawBox) != 12 {
		return defaultFloor
	}
	var maxHalf float64
	for i := 3; i < 12; i++ {
		if v := math.Abs(asFloat(rawBox[i])); v > maxHalf {
			maxHalf = v
		}
	}
	if maxHalf <= 0 {
		return defaultFloor
	}
	return math.Max(defaultFloor, math.Ceil(maxHalf*8))
}

func asFloat(v any) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case json.Number:
		f, _ := x.Float64()
		return f
	default:
		return 0
	}
}

// GoTilerOptions 描述调用 gotiler splats 的常用参数。
type GoTilerOptions struct {
	GotilerExe    string
	InputPLY      string
	OutputDir     string
	MaxSHDegree   int     // 0~3；默认 0（显存更低）
	MinOpacity    float64 // 0~1；默认 0.05
	SplatsPerTile int     // 0 时使用 gotiler 默认 40000
	InputUpAxis   string  // 默认 "z"（OpenSfM ENU 坐标）；COLMAP/OpenCV 场景通常为 "-y"
	// ReferenceLLA 非空时自动读取 PLY 包围盒底部中心偏移并精确回写 tileset.json 的 root.transform，
	// 消除 gotiler 自动居中贴地造成的水平与高程偏移。
	ReferenceLLA *ReferenceLLA
}

// TileSplats 调用 gotiler splats 将 PLY 转换为带 SPZ 压缩的 3D Tiles 1.1，并在提供 ReferenceLLA 时回写精确 ENU transform。
func TileSplats(ctx context.Context, opts GoTilerOptions) (BBox3D, error) {
	if opts.GotilerExe == "" {
		return BBox3D{}, errors.New("gotiler 可执行文件路径为空")
	}
	if opts.InputPLY == "" || opts.OutputDir == "" {
		return BBox3D{}, errors.New("InputPLY 与 OutputDir 不能为空")
	}
	upAxis := opts.InputUpAxis
	if upAxis == "" {
		upAxis = "z"
	}
	minOpacity := opts.MinOpacity
	if minOpacity <= 0 {
		minOpacity = 0.05
	}
	if opts.MaxSHDegree < 0 || opts.MaxSHDegree > 3 {
		return BBox3D{}, fmt.Errorf("MaxSHDegree 必须在 0~3 之间，实际 %d", opts.MaxSHDegree)
	}

	var bbox BBox3D
	if opts.ReferenceLLA != nil {
		if upAxis != "z" {
			return BBox3D{}, fmt.Errorf("使用 ReferenceLLA 自动精确配准时 InputUpAxis 必须为 \"z\"，实际 %q", upAxis)
		}
		var err error
		bbox, err = ReadPLYBounds(opts.InputPLY)
		if err != nil {
			return BBox3D{}, fmt.Errorf("读取 PLY 包围盒失败: %w", err)
		}
	}

	args := []string{
		"splats",
		"--out", opts.OutputDir,
		"--max-sh-degree", strconv.Itoa(opts.MaxSHDegree),
		"--min-opacity", strconv.FormatFloat(minOpacity, 'f', -1, 64),
		"--input-up-axis", upAxis,
		"--no-preview",
		"--plain",
	}
	if opts.SplatsPerTile > 0 {
		args = append(args, "--splats-per-tile", strconv.Itoa(opts.SplatsPerTile))
	}
	if opts.ReferenceLLA != nil {
		// 先用原点经纬度生成局部居中瓦片，再在下方按包围盒底部中心偏移精确回写 transform。
		args = append(args,
			"--longitude", strconv.FormatFloat(opts.ReferenceLLA.Longitude, 'f', -1, 64),
			"--latitude", strconv.FormatFloat(opts.ReferenceLLA.Latitude, 'f', -1, 64),
			"--height", strconv.FormatFloat(opts.ReferenceLLA.Altitude, 'f', -1, 64),
		)
	}
	args = append(args, opts.InputPLY)

	// 已知限制（2B1 暂缓，见 docs/security-hardening.md）：Windows 下 CommandContext 仅终止直接子进程，
	// 其派生的孙进程可能残留并继续占用 CPU / 写入临时目录，后续统一迁移到 internal/proc 进程树托管。
	cmd := exec.CommandContext(ctx, opts.GotilerExe, args...)
	cmd.Dir = filepath.Dir(opts.OutputDir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return bbox, fmt.Errorf("gotiler splats 执行失败: %w\n%s", err, strings.TrimSpace(string(out)))
	}

	tilesetPath := filepath.Join(opts.OutputDir, "tileset.json")
	if opts.ReferenceLLA != nil {
		tr := ENUToECEFTransform(*opts.ReferenceLLA, bbox.BottomCenter())
		if perr := PatchTilesetTransform(tilesetPath, tr); perr != nil {
			return bbox, fmt.Errorf("回写 tileset.json ENU transform 失败: %w", perr)
		}
	} else if perr := EnsureTilesetGeometricErrorFloor(tilesetPath); perr != nil {
		return bbox, fmt.Errorf("修正 tileset.json geometricError 失败: %w", perr)
	}
	return bbox, nil
}
