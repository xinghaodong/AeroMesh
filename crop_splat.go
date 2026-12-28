// 文件说明：高斯泼溅真裁剪导出适配器，将 clip.json 几何转为 ENU 后调用 internal/splat 执行过滤与重切。

package main

import (
	"aeromesh/internal/splat"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

func buildSplatOBBs(lla splat.ReferenceLLA, spatialBoxes []clipItem) []splat.SpatialOBB {
	out := make([]splat.SpatialOBB, 0, len(spatialBoxes))
	for _, sh := range spatialBoxes {
		if !isValidClipOBB(sh.Box) {
			continue
		}
		center := splat.WGS84ToENU(lla, splat.ReferenceLLA{
			Longitude: sh.Box.CenterLonLatHeight[0],
			Latitude:  sh.Box.CenterLonLatHeight[1],
			Altitude:  sh.Box.CenterLonLatHeight[2],
		})
		out = append(out, splat.SpatialOBB{
			CenterENU:   center,
			HalfExtents: [3]float64{sh.Box.HalfExtents[0], sh.Box.HalfExtents[1], sh.Box.HalfExtents[2]},
			CosNegYaw:   math.Cos(-sh.Box.YawRad),
			SinNegYaw:   math.Sin(-sh.Box.YawRad),
		})
	}
	return out
}

func buildSplatPrisms(lla splat.ReferenceLLA, spatialItems []clipItem) []splat.SpatialPrism {
	out := make([]splat.SpatialPrism, 0)
	for _, sh := range spatialItems {
		if !isValidClipPrism(sh) {
			continue
		}
		var sumLon, sumLat float64
		poly := make([][2]float64, 0, len(sh.WGS84Polygon))
		for _, pt := range sh.WGS84Polygon {
			if len(pt) < 2 {
				continue
			}
			sumLon += pt[0]
			sumLat += pt[1]
			enu := splat.WGS84ToENU(lla, splat.ReferenceLLA{Longitude: pt[0], Latitude: pt[1], Altitude: lla.Altitude})
			poly = append(poly, [2]float64{enu[0], enu[1]})
		}
		if len(poly) < 3 {
			continue
		}
		n := float64(len(poly))
		pBot := splat.WGS84ToENU(lla, splat.ReferenceLLA{Longitude: sumLon / n, Latitude: sumLat / n, Altitude: sh.ZRange[0]})
		pTop := splat.WGS84ToENU(lla, splat.ReferenceLLA{Longitude: sumLon / n, Latitude: sumLat / n, Altitude: sh.ZRange[1]})
		zMin, zMax := pBot[2], pTop[2]
		if zMax < zMin {
			zMin, zMax = zMax, zMin
		}
		out = append(out, splat.SpatialPrism{ENUPoly: poly, ZMinENU: zMin, ZMaxENU: zMax})
	}
	return out
}

func exportCroppedSplat(
	ctx context.Context,
	taskDir, stageDir, gotilerExe string,
	cf savedClipFile,
	keeps, cuts, spatialBoxes []clipItem,
) (int64, int, error) {
	llaPath := filepath.Join(taskDir, "opensfm", "reference_lla.json")
	lla, err := splat.LoadReferenceLLA(llaPath)
	if err != nil {
		return 0, 0, fmt.Errorf("读取 reference_lla.json 失败: %w", err)
	}
	srcPLY := filepath.Join(taskDir, "splat_source.ply")
	if !isRegularFile(srcPLY) {
		return 0, 0, errors.New("缺少 splat_source.ply")
	}

	regions := make([]splat.PolygonClipRegion, 0, len(keeps)+len(cuts))
	for _, sh := range append(append([]clipItem{}, keeps...), cuts...) {
		enuPoly := make([][2]float64, 0, len(sh.WGS84Polygon))
		for _, pt := range sh.WGS84Polygon {
			if len(pt) < 2 {
				continue
			}
			enu := splat.WGS84ToENU(lla, splat.ReferenceLLA{Longitude: pt[0], Latitude: pt[1], Altitude: lla.Altitude})
			enuPoly = append(enuPoly, [2]float64{enu[0], enu[1]})
		}
		if len(enuPoly) >= 3 {
			regions = append(regions, splat.PolygonClipRegion{Mode: sh.Mode, ENUPoly: enuPoly})
		}
	}
	spatialOBBs := buildSplatOBBs(lla, spatialBoxes)
	spatialPrisms := buildSplatPrisms(lla, spatialBoxes)
	if len(regions) == 0 && len(spatialOBBs) == 0 && len(spatialPrisms) == 0 {
		return 0, 0, errors.New("没有可转换的有效裁剪多边形或空间立体几何")
	}

	var zRange *[2]float64
	if len(cf.ZRangeRelativeToOrigin) == 2 && len(cf.OriginLonLatHeight) == 3 {
		originAlt := cf.OriginLonLatHeight[2] - lla.Altitude
		zr := [2]float64{originAlt + cf.ZRangeRelativeToOrigin[0], originAlt + cf.ZRangeRelativeToOrigin[1]}
		zRange = &zr
	}

	filteredPLY := filepath.Join(stageDir, ".splat_crop_tmp.ply")
	defer os.Remove(filteredPLY)
	curPLY := srcPLY
	var keptCount int64

	hasSpatial := len(spatialOBBs) > 0 || len(spatialPrisms) > 0
	if len(regions) > 0 {
		planarOut := filteredPLY
		if hasSpatial {
			planarOut = filepath.Join(stageDir, ".splat_planar_tmp.ply")
			defer os.Remove(planarOut)
		}
		fstats, err := splat.FilterPLYOutliers(curPLY, planarOut, splat.PLYFilterOptions{
			MultiPolygon: &splat.MultiPolygonClip{
				Regions: regions,
				ZRange:  zRange,
			},
		})
		if err != nil {
			return 0, 0, fmt.Errorf("多线框过滤高斯 PLY 失败: %w", err)
		}
		keptCount = fstats.Kept
		curPLY = planarOut
	}
	if hasSpatial {
		obbKept, err := splat.FilterPLYBySpatialVolumes(curPLY, filteredPLY, spatialOBBs, spatialPrisms)
		if err != nil {
			return 0, 0, fmt.Errorf("空间立体几何过滤高斯 PLY 失败: %w", err)
		}
		keptCount = obbKept
	}
	if keptCount == 0 {
		return 0, 0, errors.New("裁剪后剩余 0 个高斯点，请检查裁剪框位置与高度范围")
	}

	outTiles := filepath.Join(stageDir, "splat_tiles")
	shDegree := splat.DetectPLYSHDegree(filteredPLY)
	if _, err := splat.TileSplats(ctx, splat.GoTilerOptions{
		GotilerExe:   gotilerExe,
		InputPLY:     filteredPLY,
		OutputDir:    outTiles,
		MaxSHDegree:  shDegree,
		InputUpAxis:  "z",
		ReferenceLLA: &lla,
	}); err != nil {
		return 0, 0, fmt.Errorf("gotiler 重切 SPZ 失败: %w", err)
	}

	bytes, files := dirSizeAndFiles(outTiles)
	return bytes, files, nil
}
