// 文件说明：高斯 PLY 空间立体几何（旋转 OBB 盒 / N 边形棱柱）精确过滤与球谐阶数探测。
// 复用 ply_filter.go 中的 parseGaussianPLYHeader、readScalar 与 pointInPolygon2D，避免重复实现 PLY 解析。

package splat

import (
	"bufio"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
)

// SpatialOBB 描述 ENU 局部坐标系下的水平旋转有向包围盒（用于挖洞剔除）。
type SpatialOBB struct {
	CenterENU   [3]float64
	HalfExtents [3]float64
	CosNegYaw   float64
	SinNegYaw   float64
}

// SpatialPrism 描述 ENU 局部坐标系下的 N 边形立体棱柱（底面多边形 + 垂直 Z 区间）。
type SpatialPrism struct {
	ENUPoly [][2]float64
	ZMinENU float64
	ZMaxENU float64
}

// PointInsideOBB 判断 ENU 坐标点是否位于旋转 OBB 盒内部（含边界）。
func PointInsideOBB(x, y, z float64, obb SpatialOBB) bool {
	dx := x - obb.CenterENU[0]
	dy := y - obb.CenterENU[1]
	dz := z - obb.CenterENU[2]
	lx := obb.CosNegYaw*dx - obb.SinNegYaw*dy
	ly := obb.SinNegYaw*dx + obb.CosNegYaw*dy
	return math.Abs(lx) <= obb.HalfExtents[0] &&
		math.Abs(ly) <= obb.HalfExtents[1] &&
		math.Abs(dz) <= obb.HalfExtents[2]
}

// PointInsideAnyOBB 判断 ENU 坐标点是否落入任意一个 OBB 盒。
func PointInsideAnyOBB(x, y, z float64, obbs []SpatialOBB) bool {
	for _, obb := range obbs {
		if PointInsideOBB(x, y, z, obb) {
			return true
		}
	}
	return false
}

// PointInsideAnyPrism 判断 ENU 坐标点是否落入任意一个立体棱柱。
func PointInsideAnyPrism(x, y, z float64, prisms []SpatialPrism) bool {
	for _, pr := range prisms {
		if z < pr.ZMinENU || z > pr.ZMaxENU {
			continue
		}
		if pointInPolygon2D(x, y, pr.ENUPoly) {
			return true
		}
	}
	return false
}

// FilterPLYBySpatialOBBs 流式剔除落入任意 OBB 盒的高斯点，返回保留顶点数。
func FilterPLYBySpatialOBBs(srcPath, dstPath string, obbs []SpatialOBB) (int64, error) {
	return FilterPLYBySpatialVolumes(srcPath, dstPath, obbs, nil)
}

// FilterPLYBySpatialVolumes 流式剔除落入任意 OBB 盒或立体棱柱的高斯点，返回保留顶点数。
func FilterPLYBySpatialVolumes(srcPath, dstPath string, obbs []SpatialOBB, prisms []SpatialPrism) (int64, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	r := bufio.NewReaderSize(in, 256*1024)
	hdr, err := parseGaussianPLYHeader(r)
	if err != nil {
		return 0, err
	}

	bodyPath := dstPath + ".obb.body.tmp"
	bodyFile, err := os.Create(bodyPath)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = bodyFile.Close()
		_ = os.Remove(bodyPath)
	}()
	bw := bufio.NewWriterSize(bodyFile, 256*1024)

	const batchVerts = 4096
	buf := make([]byte, hdr.stride*batchVerts)
	remaining := hdr.vertexCount
	var kept int64
	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*hdr.stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return 0, fmt.Errorf("读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			rec := chunk[i*hdr.stride : (i+1)*hdr.stride]
			x, err := hdr.readScalar(rec, hdr.xIdx)
			if err != nil {
				return 0, err
			}
			y, err := hdr.readScalar(rec, hdr.yIdx)
			if err != nil {
				return 0, err
			}
			z, err := hdr.readScalar(rec, hdr.zIdx)
			if err != nil {
				return 0, err
			}
			if !PointInsideAnyOBB(x, y, z, obbs) && !PointInsideAnyPrism(x, y, z, prisms) {
				if _, err := bw.Write(rec); err != nil {
					return 0, err
				}
				kept++
			}
		}
		remaining -= int64(n)
	}
	if err := bw.Flush(); err != nil {
		return 0, err
	}
	if _, err := bodyFile.Seek(0, io.SeekStart); err != nil {
		return 0, err
	}

	out, err := os.Create(dstPath)
	if err != nil {
		return 0, err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(dstPath)
		}
	}()
	hdr.headerLines[hdr.vertexCountLineIdx] = fmt.Sprintf("element vertex %d", kept)
	if _, err := io.WriteString(out, strings.Join(hdr.headerLines, "\n")+"\n"); err != nil {
		return 0, err
	}
	if _, err := io.Copy(out, bodyFile); err != nil {
		return 0, err
	}
	if err := out.Sync(); err != nil {
		return 0, err
	}
	ok = true
	return kept, nil
}

// DetectPLYSHDegree 读取 PLY ASCII 头部的 f_rest_* 属性数量，换算球谐阶数（0~3）。
// 0→SH0，9→SH1，24→SH2，45→SH3，公式：deg = sqrt(restCount/3 + 1) - 1。
func DetectPLYSHDegree(plyPath string) int {
	f, err := os.Open(plyPath)
	if err != nil {
		return 0
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, 64*1024)
	restCount := 0
	for {
		line, rerr := reader.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		if trimmed == "end_header" {
			break
		}
		fields := strings.Fields(trimmed)
		if len(fields) >= 3 && fields[0] == "property" && strings.HasPrefix(fields[2], "f_rest_") {
			restCount++
		}
		if rerr != nil {
			break
		}
	}
	if restCount <= 0 {
		return 0
	}
	deg := int(math.Round(math.Sqrt(float64(restCount)/3.0+1.0) - 1.0))
	if deg < 0 {
		return 0
	}
	if deg > 3 {
		return 3
	}
	return deg
}
