// 文件说明：裁剪配置 clip.json 数据结构、几何合法性校验、线框分类、面积估算与 GeoJSON 导出辅助。

package main

import (
	"aeromesh/internal/splat"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
)

type savedClipFile struct {
	Version                int        `json:"version"`
	UUID                   string     `json:"uuid"`
	ZRangeRelativeToOrigin []float64  `json:"zRangeRelativeToOrigin"`
	OriginLonLatHeight     []float64  `json:"originLonLatHeight"`
	Shapes                 []clipItem `json:"shapes"`
}

type clipOBB struct {
	CenterLonLatHeight []float64 `json:"centerLonLatHeight"`
	HalfExtents        []float64 `json:"halfExtents"`
	YawRad             float64   `json:"yawRad"`
}

type clipItem struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Kind         string      `json:"kind"`
	Mode         string      `json:"mode"` // "keep_inside" | "cut_inside"
	Visible      *bool       `json:"visible"`
	Spatial      bool        `json:"spatial,omitempty"`
	WGS84Polygon [][]float64 `json:"wgs84Polygon"`
	ZRange       []float64   `json:"zRange,omitempty"`
	Box          *clipOBB    `json:"box,omitempty"`
}

func loadSavedClipFile(taskDir string) (savedClipFile, []byte, error) {
	clipPath := filepath.Join(taskDir, "clip.json")
	raw, err := os.ReadFile(clipPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return savedClipFile{}, nil, errors.New("未找到裁剪配置文件 clip.json，请先在三维预览页绘制线框并点击「保存裁剪」")
		}
		return savedClipFile{}, nil, fmt.Errorf("读取 clip.json 失败: %w", err)
	}
	var cf savedClipFile
	if err := json.Unmarshal(raw, &cf); err != nil {
		return savedClipFile{}, nil, fmt.Errorf("解析 clip.json 失败: %w", err)
	}
	if len(cf.Shapes) == 0 {
		return savedClipFile{}, nil, errors.New("clip.json 中没有有效裁剪线框")
	}
	return cf, raw, nil
}

func isValidClipOBB(box *clipOBB) bool {
	if box == nil || len(box.CenterLonLatHeight) != 3 || len(box.HalfExtents) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		c := box.CenterLonLatHeight[i]
		h := box.HalfExtents[i]
		if math.IsNaN(c) || math.IsInf(c, 0) || math.IsNaN(h) || math.IsInf(h, 0) || h <= 0 {
			return false
		}
	}
	return !math.IsNaN(box.YawRad) && !math.IsInf(box.YawRad, 0)
}

func validPolygonPoints(poly [][]float64) bool {
	if len(poly) < 3 {
		return false
	}
	for _, p := range poly {
		if len(p) < 2 {
			return false
		}
		if math.IsNaN(p[0]) || math.IsInf(p[0], 0) || math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
			return false
		}
	}
	return true
}

func isValidClipPrism(sh clipItem) bool {
	if !sh.Spatial || sh.Kind != "prism" || !validPolygonPoints(sh.WGS84Polygon) || len(sh.ZRange) < 2 {
		return false
	}
	z0, z1 := sh.ZRange[0], sh.ZRange[1]
	return !math.IsNaN(z0) && !math.IsInf(z0, 0) && !math.IsNaN(z1) && !math.IsInf(z1, 0) && z1 > z0
}

func classifyClipShapes(cf savedClipFile) (keeps []clipItem, cuts []clipItem, spatialBoxes []clipItem) {
	for _, sh := range cf.Shapes {
		if sh.Visible != nil && !*sh.Visible {
			continue
		}
		if sh.Spatial {
			if isValidClipOBB(sh.Box) || isValidClipPrism(sh) {
				spatialBoxes = append(spatialBoxes, sh)
			}
			continue
		}
		if !validPolygonPoints(sh.WGS84Polygon) {
			continue
		}
		switch sh.Mode {
		case "keep_inside":
			keeps = append(keeps, sh)
		case "cut_inside":
			cuts = append(cuts, sh)
		}
	}
	return keeps, cuts, spatialBoxes
}

func activeClipShapes(cf savedClipFile) (keeps []clipItem, cuts []clipItem) {
	keeps, cuts, _ = classifyClipShapes(cf)
	return keeps, cuts
}

func estimatePolygonAreaSqM(wgs84 [][]float64) float64 {
	if !validPolygonPoints(wgs84) {
		return 0
	}
	var sumLon, sumLat float64
	for _, p := range wgs84 {
		sumLon += p[0]
		sumLat += p[1]
	}
	origin := splat.ReferenceLLA{Longitude: sumLon / float64(len(wgs84)), Latitude: sumLat / float64(len(wgs84))}
	pts := make([][2]float64, len(wgs84))
	for i, p := range wgs84 {
		enu := splat.WGS84ToENU(origin, splat.ReferenceLLA{Longitude: p[0], Latitude: p[1]})
		pts[i] = [2]float64{enu[0], enu[1]}
	}
	var area float64
	j := len(pts) - 1
	for i := 0; i < len(pts); i++ {
		area += (pts[j][0] + pts[i][0]) * (pts[j][1] - pts[i][1])
		j = i
	}
	return math.Abs(area) * 0.5
}

func buildMultiPolygonGeoJSON(items []clipItem) (string, error) {
	features := make([]map[string]any, 0, len(items))
	for _, item := range items {
		ring := make([][]float64, 0, len(item.WGS84Polygon)+1)
		for _, p := range item.WGS84Polygon {
			if len(p) < 2 || math.IsNaN(p[0]) || math.IsInf(p[0], 0) || math.IsNaN(p[1]) || math.IsInf(p[1], 0) {
				continue
			}
			ring = append(ring, []float64{p[0], p[1]})
		}
		if len(ring) < 3 {
			continue
		}
		first := ring[0]
		last := ring[len(ring)-1]
		if math.Abs(first[0]-last[0]) > 1e-10 || math.Abs(first[1]-last[1]) > 1e-10 {
			ring = append(ring, []float64{first[0], first[1]})
		}
		features = append(features, map[string]any{
			"type":       "Feature",
			"properties": map[string]any{"name": item.Name, "mode": item.Mode},
			"geometry": map[string]any{
				"type":        "Polygon",
				"coordinates": [][][]float64{ring},
			},
		})
	}
	if len(features) == 0 {
		return "", errors.New("没有可用的多边形要素")
	}
	fc := map[string]any{
		"type":     "FeatureCollection",
		"features": features,
	}
	b, err := json.MarshalIndent(fc, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func buildCutlineGeoJSON(keep clipItem) (string, error) {
	return buildMultiPolygonGeoJSON([]clipItem{keep})
}
