// 文件说明：高斯泼溅 PLY 飞点与巨型雾状高斯裁剪器（流式 binary_little_endian 处理）。
// 核心职责：
// 1. 基于 OpenSfM 稀疏点云包围盒计算稳健的空间裁剪边界，剔除飘到数公里外/地下的飞点高斯；
// 2. 剔除 NaN/Inf、极低透明度（logit opacity）以及超大尺度（log scale）造成的模糊雾块；
// 3. 保留原始二进制顶点字节（完整保留 SH 系数、旋转四元数与缩放属性），常量内存写出 filtered.ply。

package splat

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
)

// 高斯泼溅后处理过滤档位。
const (
	// FilterPresetStandard 面向大面积航测/果园场景：按 p01..p99 稳健边界适度外扩，保留测区边缘。
	FilterPresetStandard = "standard"
	// FilterPresetTight 面向低空环绕单体建筑场景：按高置信实体核心紧裁剪并收紧透明/尺度阈值，去除天空与外圈杂雾。
	FilterPresetTight = "tight"
)

// PolygonClipRegion 描述局部 ENU 坐标下的单个水平裁剪多边形。
type PolygonClipRegion struct {
	Mode    string       // "keep_inside" | "cut_inside"
	ENUPoly [][2]float64 // [[east, north], ...]
}

// MultiPolygonClip 描述多线框组合裁剪条件（与 ViewerApp.vue CustomShader 语义一致）：
// (存在 keep_inside 框时需至少命中一个 keep_inside 框) && 未命中任何 cut_inside 框 && Z 在 ZRange 内。
type MultiPolygonClip struct {
	Regions []PolygonClipRegion
	ZRange  *[2]float64 // 可选局部 Z 上下限（与 PLY 顶点 Z 同坐标系）
}

// PLYFilterOptions 控制高斯 PLY 离群点与雾块裁剪阈值。
type PLYFilterOptions struct {
	// ClipBox 非空时仅保留落在包围盒内的顶点。
	ClipBox *BBox3D
	// MultiPolygon 非空时按多线框规则进行水平多边形与高度范围裁剪。
	MultiPolygon *MultiPolygonClip
	// MinOpacity 最小线性不透明度（0~1），对应 PLY logit opacity；<=0 表示不按透明度裁剪。
	MinOpacity float64
	// MaxScale 最大线性半轴尺度（exp(scale_i)）；<=0 表示不按尺度裁剪。
	MaxScale float64
}

// PLYFilterStats 汇总裁剪前后顶点数量与各原因剔除数。
type PLYFilterStats struct {
	Total          int64
	Kept           int64
	DroppedInvalid int64
	DroppedOutside int64
	DroppedOpacity int64
	DroppedScale   int64
	KeptBounds     BBox3D
}

// ComputeReconstructionBounds 计算 OpenSfM 重建稀疏点云的稳健包围盒（按轴取 p01..p99 分位边界）。
// 使用分位数而非裸 min/max，可避免少数公里级空三飞点把裁剪盒与 tileset.json 包围盒撑大。
func ComputeReconstructionBounds(rec Reconstruction) (BBox3D, bool) {
	xs := make([]float64, 0, len(rec.Points))
	ys := make([]float64, 0, len(rec.Points))
	zs := make([]float64, 0, len(rec.Points))
	for _, pt := range rec.Points {
		x, y, z := pt.Coordinates[0], pt.Coordinates[1], pt.Coordinates[2]
		if !isFinite(x) || !isFinite(y) || !isFinite(z) {
			continue
		}
		xs = append(xs, x)
		ys = append(ys, y)
		zs = append(zs, z)
	}
	if len(xs) == 0 {
		return BBox3D{}, false
	}
	sort.Float64s(xs)
	sort.Float64s(ys)
	sort.Float64s(zs)

	const lowQ = 0.01
	const highQ = 0.99
	return BBox3D{
		Min:   [3]float64{sortedQuantile(xs, lowQ), sortedQuantile(ys, lowQ), sortedQuantile(zs, lowQ)},
		Max:   [3]float64{sortedQuantile(xs, highQ), sortedQuantile(ys, highQ), sortedQuantile(zs, highQ)},
		Count: int64(len(xs)),
	}, true
}

func sortedQuantile(sorted []float64, q float64) float64 {
	if len(sorted) == 1 {
		return sorted[0]
	}
	idx := int(math.Round(q * float64(len(sorted)-1)))
	if idx < 0 {
		idx = 0
	} else if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

// BuildSplatClipOptions 基于稳健稀疏点云包围盒推导空间裁剪盒与最大高斯尺度上限。
func BuildSplatClipOptions(scene BBox3D) PLYFilterOptions {
	spanX := math.Max(scene.Max[0]-scene.Min[0], 1.0)
	spanY := math.Max(scene.Max[1]-scene.Min[1], 1.0)
	spanZ := math.Max(scene.Max[2]-scene.Min[2], 1.0)
	spanXY := math.Max(spanX, spanY)

	padXY := clampFloat(spanXY*0.15, 20.0, 80.0)
	padZDown := clampFloat(spanZ*0.5, 10.0, 40.0)
	padZUp := clampFloat(spanZ*0.8, 15.0, 60.0)

	clip := BBox3D{
		Min: [3]float64{scene.Min[0] - padXY, scene.Min[1] - padXY, scene.Min[2] - padZDown},
		Max: [3]float64{scene.Max[0] + padXY, scene.Max[1] + padXY, scene.Max[2] + padZUp},
	}
	maxScale := clampFloat(spanXY*0.03, 1.5, 8.0)
	return PLYFilterOptions{
		ClipBox:    &clip,
		MinOpacity: 0.05,
		MaxScale:   maxScale,
	}
}

// ResolveSplatClipOptions 根据过滤档位推导最终裁剪参数。
// 当 preset == "tight" 时，先对 Brush 导出的 PLY 做常量内存抽样，提取高置信实体核心包围盒与自适应最大尺度上限；
// 若实体样本不足（<200 个），则回退至 standard 包围盒并保留提示信息。
func ResolveSplatClipOptions(plyPath string, scene BBox3D, preset string) (PLYFilterOptions, string, error) {
	base := BuildSplatClipOptions(scene)
	normalized := strings.ToLower(strings.TrimSpace(preset))
	if normalized != FilterPresetTight {
		return base, FilterPresetStandard, nil
	}

	tight, note, err := buildTightClipOptionsFromPLY(plyPath, base)
	if err != nil {
		return PLYFilterOptions{}, FilterPresetTight, err
	}
	return tight, note, nil
}

func buildTightClipOptionsFromPLY(plyPath string, base PLYFilterOptions) (PLYFilterOptions, string, error) {
	in, err := os.Open(plyPath)
	if err != nil {
		return PLYFilterOptions{}, "", err
	}
	defer in.Close()

	r := bufio.NewReaderSize(in, 256*1024)
	hdr, err := parseGaussianPLYHeader(r)
	if err != nil {
		return PLYFilterOptions{}, "", err
	}
	if hdr.opacityIdx < 0 || hdr.scaleIdx[0] < 0 || hdr.scaleIdx[1] < 0 || hdr.scaleIdx[2] < 0 {
		return PLYFilterOptions{
			ClipBox:    base.ClipBox,
			MinOpacity: 0.20,
			MaxScale:   clampFloat(base.MaxScale, 0.35, 0.80),
		}, "tight（缺少 opacity/scale 属性，仅收紧包围盒与尺度）", nil
	}

	const (
		targetSamples   = int64(100000)
		solidAlphaMin   = 0.50
		solidScaleMax   = 0.30
		tightAlphaMin   = 0.20
		minSolidSamples = 200
	)
	step := hdr.vertexCount / targetSamples
	if step < 1 {
		step = 1
	}

	solidXs := make([]float64, 0, 8192)
	solidYs := make([]float64, 0, 8192)
	solidZs := make([]float64, 0, 8192)
	scales := make([]float64, 0, 32768)

	batchVerts := 4096
	buf := make([]byte, hdr.stride*batchVerts)
	remaining := hdr.vertexCount
	var globalIdx int64

	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*hdr.stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return PLYFilterOptions{}, "", fmt.Errorf("抽样读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			cur := globalIdx
			globalIdx++
			if cur%step != 0 {
				continue
			}
			rec := chunk[i*hdr.stride : (i+1)*hdr.stride]
			x, err := hdr.readScalar(rec, hdr.xIdx)
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			y, err := hdr.readScalar(rec, hdr.yIdx)
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			z, err := hdr.readScalar(rec, hdr.zIdx)
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			if !isFinite(x) || !isFinite(y) || !isFinite(z) {
				continue
			}
			if base.ClipBox != nil {
				cb := base.ClipBox
				if x < cb.Min[0] || x > cb.Max[0] || y < cb.Min[1] || y > cb.Max[1] || z < cb.Min[2] || z > cb.Max[2] {
					continue
				}
			}
			op, err := hdr.readScalar(rec, hdr.opacityIdx)
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			s0, err := hdr.readScalar(rec, hdr.scaleIdx[0])
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			s1, err := hdr.readScalar(rec, hdr.scaleIdx[1])
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			s2, err := hdr.readScalar(rec, hdr.scaleIdx[2])
			if err != nil {
				return PLYFilterOptions{}, "", err
			}
			if !isFinite(op) || !isFinite(s0) || !isFinite(s1) || !isFinite(s2) {
				continue
			}
			alpha := sigmoid(op)
			if alpha < tightAlphaMin {
				continue
			}
			maxLogS := math.Max(s0, math.Max(s1, s2))
			linScale := math.Exp(clampFloat(maxLogS, -20.0, 20.0))
			scales = append(scales, linScale)
			if alpha >= solidAlphaMin && linScale <= solidScaleMax {
				solidXs = append(solidXs, x)
				solidYs = append(solidYs, y)
				solidZs = append(solidZs, z)
			}
		}
		remaining -= int64(n)
	}

	maxScale := 0.45
	if len(scales) >= minSolidSamples {
		sort.Float64s(scales)
		maxScale = clampFloat(sortedQuantile(scales, 0.98)*1.1, 0.35, 0.80)
	}

	if len(solidXs) < minSolidSamples {
		return PLYFilterOptions{
			ClipBox:    base.ClipBox,
			MinOpacity: tightAlphaMin,
			MaxScale:   maxScale,
		}, fmt.Sprintf("tight（实体样本不足 %d<%d，保留 standard 包围盒）", len(solidXs), minSolidSamples), nil
	}

	sort.Float64s(solidXs)
	sort.Float64s(solidYs)
	sort.Float64s(solidZs)

	const (
		padXY    = 3.0
		padZDown = 1.5
		padZUp   = 2.0
	)
	clip := BBox3D{
		Min: [3]float64{
			sortedQuantile(solidXs, 0.01) - padXY,
			sortedQuantile(solidYs, 0.01) - padXY,
			sortedQuantile(solidZs, 0.01) - padZDown,
		},
		Max: [3]float64{
			sortedQuantile(solidXs, 0.99) + padXY,
			sortedQuantile(solidYs, 0.99) + padXY,
			sortedQuantile(solidZs, 0.99) + padZUp,
		},
	}
	if base.ClipBox != nil {
		for axis := 0; axis < 3; axis++ {
			if clip.Min[axis] < base.ClipBox.Min[axis] {
				clip.Min[axis] = base.ClipBox.Min[axis]
			}
			if clip.Max[axis] > base.ClipBox.Max[axis] {
				clip.Max[axis] = base.ClipBox.Max[axis]
			}
		}
	}

	return PLYFilterOptions{
		ClipBox:    &clip,
		MinOpacity: tightAlphaMin,
		MaxScale:   maxScale,
	}, fmt.Sprintf("tight（实体样本=%d, maxScale=%.2fm, minAlpha=%.2f）", len(solidXs), maxScale, tightAlphaMin), nil
}

type gaussianPLYHeader struct {
	headerLines        []string
	vertexCountLineIdx int
	vertexCount        int64
	xIdx, yIdx, zIdx   int
	opacityIdx         int
	scaleIdx           [3]int
	propTypes          []string
	offsets            []int
	stride             int
}

func (h *gaussianPLYHeader) readScalar(rec []byte, idx int) (float64, error) {
	off := h.offsets[idx]
	switch h.propTypes[idx] {
	case "float", "float32":
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(rec[off : off+4]))), nil
	case "double", "float64":
		return math.Float64frombits(binary.LittleEndian.Uint64(rec[off : off+8])), nil
	case "char", "int8":
		return float64(int8(rec[off])), nil
	case "uchar", "uint8":
		return float64(rec[off]), nil
	case "short", "int16":
		return float64(int16(binary.LittleEndian.Uint16(rec[off : off+2]))), nil
	case "ushort", "uint16":
		return float64(binary.LittleEndian.Uint16(rec[off : off+2])), nil
	case "int", "int32":
		return float64(int32(binary.LittleEndian.Uint32(rec[off : off+4]))), nil
	case "uint", "uint32":
		return float64(binary.LittleEndian.Uint32(rec[off : off+4])), nil
	default:
		return 0, fmt.Errorf("属性类型不支持: %s", h.propTypes[idx])
	}
}

func parseGaussianPLYHeader(r *bufio.Reader) (*gaussianPLYHeader, error) {
	h := &gaussianPLYHeader{
		vertexCountLineIdx: -1,
		xIdx:               -1,
		yIdx:               -1,
		zIdx:               -1,
		opacityIdx:         -1,
		scaleIdx:           [3]int{-1, -1, -1},
	}
	var isBinaryLE, inVertex, headerDone bool
	var propIndex int

	for {
		line, rerr := r.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return nil, fmt.Errorf("读取 PLY 头失败: %w", rerr)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		h.headerLines = append(h.headerLines, trimmed)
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
							return nil, fmt.Errorf("PLY vertex 数量非法: %q", fields[2])
						}
						h.vertexCount = n
						h.vertexCountLineIdx = len(h.headerLines) - 1
						propIndex = 0
						h.propTypes = h.propTypes[:0]
					}
				}
			case "property":
				if inVertex && len(fields) >= 3 {
					if fields[1] == "list" {
						return nil, errors.New("vertex 元素不支持 list 属性")
					}
					switch fields[2] {
					case "x":
						h.xIdx = propIndex
					case "y":
						h.yIdx = propIndex
					case "z":
						h.zIdx = propIndex
					case "opacity":
						h.opacityIdx = propIndex
					case "scale_0":
						h.scaleIdx[0] = propIndex
					case "scale_1":
						h.scaleIdx[1] = propIndex
					case "scale_2":
						h.scaleIdx[2] = propIndex
					}
					h.propTypes = append(h.propTypes, fields[1])
					propIndex++
				}
			case "end_header":
				headerDone = true
			}
		}
		if headerDone {
			break
		}
		if errors.Is(rerr, io.EOF) {
			return nil, errors.New("PLY 文件缺少 end_header")
		}
	}

	if !isBinaryLE {
		return nil, errors.New("仅支持 binary_little_endian 格式的高斯 PLY")
	}
	if h.vertexCount <= 0 || h.vertexCountLineIdx < 0 || h.xIdx < 0 || h.yIdx < 0 || h.zIdx < 0 {
		return nil, fmt.Errorf("PLY 缺少有效顶点或 x/y/z 属性 (count=%d)", h.vertexCount)
	}

	h.offsets = make([]int, len(h.propTypes))
	for i, pt := range h.propTypes {
		sz, serr := plyScalarSize(pt)
		if serr != nil {
			return nil, serr
		}
		h.offsets[i] = h.stride
		h.stride += sz
	}
	return h, nil
}

func sigmoid(x float64) float64 {
	return 1.0 / (1.0 + math.Exp(-clampFloat(x, -20.0, 20.0)))
}

// FilterPLYOutliers 流式裁剪 binary_little_endian 高斯 PLY 中的飞点、低透明点与巨型雾状点。
func FilterPLYOutliers(srcPath, dstPath string, opts PLYFilterOptions) (PLYFilterStats, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return PLYFilterStats{}, err
	}
	defer in.Close()

	r := bufio.NewReaderSize(in, 256*1024)
	hdr, err := parseGaussianPLYHeader(r)
	if err != nil {
		return PLYFilterStats{}, err
	}

	bodyPath := dstPath + ".body.tmp"
	bodyFile, err := os.Create(bodyPath)
	if err != nil {
		return PLYFilterStats{}, err
	}
	defer func() {
		_ = bodyFile.Close()
		_ = os.Remove(bodyPath)
	}()
	bw := bufio.NewWriterSize(bodyFile, 256*1024)

	var logitThreshold float64
	checkOpacity := opts.MinOpacity > 0 && opts.MinOpacity < 1 && hdr.opacityIdx >= 0
	if checkOpacity {
		logitThreshold = math.Log(opts.MinOpacity / (1.0 - opts.MinOpacity))
	}
	checkScale := opts.MaxScale > 0 && hdr.scaleIdx[0] >= 0 && hdr.scaleIdx[1] >= 0 && hdr.scaleIdx[2] >= 0
	var maxLogScale float64
	if checkScale {
		maxLogScale = math.Log(opts.MaxScale)
	}

	stats := PLYFilterStats{
		Total: hdr.vertexCount,
		KeptBounds: BBox3D{
			Min: [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)},
			Max: [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)},
		},
	}

	batchVerts := 4096
	buf := make([]byte, hdr.stride*batchVerts)
	remaining := hdr.vertexCount
	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*hdr.stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return stats, fmt.Errorf("读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			rec := chunk[i*hdr.stride : (i+1)*hdr.stride]
			x, err := hdr.readScalar(rec, hdr.xIdx)
			if err != nil {
				return stats, err
			}
			y, err := hdr.readScalar(rec, hdr.yIdx)
			if err != nil {
				return stats, err
			}
			z, err := hdr.readScalar(rec, hdr.zIdx)
			if err != nil {
				return stats, err
			}
			if !isFinite(x) || !isFinite(y) || !isFinite(z) {
				stats.DroppedInvalid++
				continue
			}
			if opts.ClipBox != nil {
				cb := opts.ClipBox
				if x < cb.Min[0] || x > cb.Max[0] || y < cb.Min[1] || y > cb.Max[1] || z < cb.Min[2] || z > cb.Max[2] {
					stats.DroppedOutside++
					continue
				}
			}
			if opts.MultiPolygon != nil && !matchesMultiPolygonClip(opts.MultiPolygon, x, y, z) {
				stats.DroppedOutside++
				continue
			}
			if checkOpacity {
				op, err := hdr.readScalar(rec, hdr.opacityIdx)
				if err != nil {
					return stats, err
				}
				if !isFinite(op) || op < logitThreshold {
					stats.DroppedOpacity++
					continue
				}
			}
			if checkScale {
				s0, err := hdr.readScalar(rec, hdr.scaleIdx[0])
				if err != nil {
					return stats, err
				}
				s1, err := hdr.readScalar(rec, hdr.scaleIdx[1])
				if err != nil {
					return stats, err
				}
				s2, err := hdr.readScalar(rec, hdr.scaleIdx[2])
				if err != nil {
					return stats, err
				}
				if !isFinite(s0) || !isFinite(s1) || !isFinite(s2) || s0 > maxLogScale || s1 > maxLogScale || s2 > maxLogScale {
					stats.DroppedScale++
					continue
				}
			}

			if _, err := bw.Write(rec); err != nil {
				return stats, err
			}
			expandBox(&stats.KeptBounds, x, y, z)
			stats.Kept++
			stats.KeptBounds.Count++
		}
		remaining -= int64(n)
	}
	if err := bw.Flush(); err != nil {
		return stats, err
	}
	if _, err := bodyFile.Seek(0, io.SeekStart); err != nil {
		return stats, err
	}

	hdr.headerLines[hdr.vertexCountLineIdx] = fmt.Sprintf("element vertex %d", stats.Kept)
	out, err := os.Create(dstPath)
	if err != nil {
		return stats, err
	}
	outBuf := bufio.NewWriterSize(out, 256*1024)
	for _, hl := range hdr.headerLines {
		if _, err := outBuf.WriteString(hl + "\n"); err != nil {
			_ = out.Close()
			return stats, err
		}
	}
	if _, err := io.Copy(outBuf, bodyFile); err != nil {
		_ = out.Close()
		return stats, err
	}
	if err := outBuf.Flush(); err != nil {
		_ = out.Close()
		return stats, err
	}
	if err := out.Close(); err != nil {
		return stats, err
	}
	return stats, nil
}

func expandBox(b *BBox3D, x, y, z float64) {
	if x < b.Min[0] {
		b.Min[0] = x
	}
	if y < b.Min[1] {
		b.Min[1] = y
	}
	if z < b.Min[2] {
		b.Min[2] = z
	}
	if x > b.Max[0] {
		b.Max[0] = x
	}
	if y > b.Max[1] {
		b.Max[1] = y
	}
	if z > b.Max[2] {
		b.Max[2] = z
	}
}

func isFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func clampFloat(v, minV, maxV float64) float64 {
	if v < minV {
		return minV
	}
	if v > maxV {
		return maxV
	}
	return v
}

// WGS84ToENU 将目标大地坐标转换为以 origin 为原点的局部 ENU 米制坐标 [east, north, up]。
func WGS84ToENU(origin, target ReferenceLLA) [3]float64 {
	toECEF := func(lla ReferenceLLA) [3]float64 {
		lat := lla.Latitude * math.Pi / 180.0
		lon := lla.Longitude * math.Pi / 180.0
		sinLat, cosLat := math.Sin(lat), math.Cos(lat)
		sinLon, cosLon := math.Sin(lon), math.Cos(lon)
		n := wgs84SemiMajor / math.Sqrt(1.0-wgs84Ecc2*sinLat*sinLat)
		return [3]float64{
			(n + lla.Altitude) * cosLat * cosLon,
			(n + lla.Altitude) * cosLat * sinLon,
			(n*(1.0-wgs84Ecc2) + lla.Altitude) * sinLat,
		}
	}
	o := toECEF(origin)
	p := toECEF(target)
	dx, dy, dz := p[0]-o[0], p[1]-o[1], p[2]-o[2]

	lat := origin.Latitude * math.Pi / 180.0
	lon := origin.Longitude * math.Pi / 180.0
	sinLat, cosLat := math.Sin(lat), math.Cos(lat)
	sinLon, cosLon := math.Sin(lon), math.Cos(lon)

	east := -sinLon*dx + cosLon*dy
	north := -sinLat*cosLon*dx - sinLat*sinLon*dy + cosLat*dz
	up := cosLat*cosLon*dx + cosLat*sinLon*dy + sinLat*dz
	return [3]float64{east, north, up}
}

func matchesMultiPolygonClip(mp *MultiPolygonClip, x, y, z float64) bool {
	if mp == nil || len(mp.Regions) == 0 {
		return true
	}
	if mp.ZRange != nil && (z < mp.ZRange[0] || z > mp.ZRange[1]) {
		return false
	}
	var hasKeep, inKeep bool
	for _, r := range mp.Regions {
		if len(r.ENUPoly) < 3 {
			continue
		}
		switch r.Mode {
		case "keep_inside":
			hasKeep = true
			if !inKeep && pointInPolygon2D(x, y, r.ENUPoly) {
				inKeep = true
			}
		case "cut_inside":
			if pointInPolygon2D(x, y, r.ENUPoly) {
				return false
			}
		}
	}
	if hasKeep && !inKeep {
		return false
	}
	return true
}

func pointInPolygon2D(x, y float64, poly [][2]float64) bool {
	inside := false
	j := len(poly) - 1
	for i := 0; i < len(poly); i++ {
		xi, yi := poly[i][0], poly[i][1]
		xj, yj := poly[j][0], poly[j][1]
		if (yi > y) != (yj > y) {
			if x < (xj-xi)*(y-yi)/(yj-yi)+xi {
				inside = !inside
			}
		}
		j = i
	}
	return inside
}
