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

// PLYFilterOptions 控制高斯 PLY 离群点与雾块裁剪阈值。
type PLYFilterOptions struct {
	// ClipBox 非空时仅保留落在包围盒内的顶点。
	ClipBox *BBox3D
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

// FilterPLYOutliers 流式裁剪 binary_little_endian 高斯 PLY 中的飞点、低透明点与巨型雾状点。
func FilterPLYOutliers(srcPath, dstPath string, opts PLYFilterOptions) (PLYFilterStats, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return PLYFilterStats{}, err
	}
	defer in.Close()

	r := bufio.NewReaderSize(in, 256*1024)
	var headerLines []string
	var vertexCountLineIdx = -1
	var isBinaryLE bool
	var inVertex bool
	var vertexCount int64
	var propIndex int
	var xIdx, yIdx, zIdx = -1, -1, -1
	var opacityIdx = -1
	var scaleIdx = [3]int{-1, -1, -1}
	var propTypes []string
	var headerDone bool

	for {
		line, rerr := r.ReadString('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return PLYFilterStats{}, fmt.Errorf("读取 PLY 头失败: %w", rerr)
		}
		trimmed := strings.TrimRight(line, "\r\n")
		headerLines = append(headerLines, trimmed)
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
							return PLYFilterStats{}, fmt.Errorf("PLY vertex 数量非法: %q", fields[2])
						}
						vertexCount = n
						vertexCountLineIdx = len(headerLines) - 1
						propIndex = 0
						propTypes = propTypes[:0]
					}
				}
			case "property":
				if inVertex && len(fields) >= 3 {
					if fields[1] == "list" {
						return PLYFilterStats{}, errors.New("vertex 元素不支持 list 属性")
					}
					switch fields[2] {
					case "x":
						xIdx = propIndex
					case "y":
						yIdx = propIndex
					case "z":
						zIdx = propIndex
					case "opacity":
						opacityIdx = propIndex
					case "scale_0":
						scaleIdx[0] = propIndex
					case "scale_1":
						scaleIdx[1] = propIndex
					case "scale_2":
						scaleIdx[2] = propIndex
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
		if errors.Is(rerr, io.EOF) {
			return PLYFilterStats{}, errors.New("PLY 文件缺少 end_header")
		}
	}

	if !isBinaryLE {
		return PLYFilterStats{}, errors.New("仅支持 binary_little_endian 格式的高斯 PLY")
	}
	if vertexCount <= 0 || vertexCountLineIdx < 0 || xIdx < 0 || yIdx < 0 || zIdx < 0 {
		return PLYFilterStats{}, fmt.Errorf("PLY 缺少有效顶点或 x/y/z 属性 (count=%d)", vertexCount)
	}

	offsets := make([]int, len(propTypes))
	stride := 0
	for i, pt := range propTypes {
		sz, serr := plyScalarSize(pt)
		if serr != nil {
			return PLYFilterStats{}, serr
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
			return 0, fmt.Errorf("属性类型不支持: %s", propTypes[idx])
		}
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
	checkOpacity := opts.MinOpacity > 0 && opts.MinOpacity < 1 && opacityIdx >= 0
	if checkOpacity {
		logitThreshold = math.Log(opts.MinOpacity / (1.0 - opts.MinOpacity))
	}
	checkScale := opts.MaxScale > 0 && scaleIdx[0] >= 0 && scaleIdx[1] >= 0 && scaleIdx[2] >= 0
	var maxLogScale float64
	if checkScale {
		maxLogScale = math.Log(opts.MaxScale)
	}

	stats := PLYFilterStats{
		Total: vertexCount,
		KeptBounds: BBox3D{
			Min: [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)},
			Max: [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)},
		},
	}

	batchVerts := 4096
	buf := make([]byte, stride*batchVerts)
	remaining := vertexCount
	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return stats, fmt.Errorf("读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			rec := chunk[i*stride : (i+1)*stride]
			x, err := readScalar(rec, xIdx)
			if err != nil {
				return stats, err
			}
			y, err := readScalar(rec, yIdx)
			if err != nil {
				return stats, err
			}
			z, err := readScalar(rec, zIdx)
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
			if checkOpacity {
				op, err := readScalar(rec, opacityIdx)
				if err != nil {
					return stats, err
				}
				if !isFinite(op) || op < logitThreshold {
					stats.DroppedOpacity++
					continue
				}
			}
			if checkScale {
				s0, err := readScalar(rec, scaleIdx[0])
				if err != nil {
					return stats, err
				}
				s1, err := readScalar(rec, scaleIdx[1])
				if err != nil {
					return stats, err
				}
				s2, err := readScalar(rec, scaleIdx[2])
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

	headerLines[vertexCountLineIdx] = fmt.Sprintf("element vertex %d", stats.Kept)
	out, err := os.Create(dstPath)
	if err != nil {
		return stats, err
	}
	outBuf := bufio.NewWriterSize(out, 256*1024)
	for _, hl := range headerLines {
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
