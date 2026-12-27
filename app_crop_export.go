// 文件说明：AeroMesh 第 3 节「真裁剪导出副本（-cropped）」后端协调器。
// 核心职责：
// 1. 严格只读原任务成果目录，在独立同级目录（如 <taskDir>-cropped）的临时目录 .tmp 中构建；
// 2. 高斯泼溅：基于可选保留的 splat_source.ply 做多线框（keep_inside/cut_inside + 高度范围）精确过滤并调用 gotiler 重切；
// 3. 正射 DOM / DEM：若探测到引擎自带 gdalwarp.exe，使用 GeoJSON cutline 精确裁剪 GeoTIFF（保持 CRS 与分辨率）；
// 4. 倾斜模型 3D Tiles：若保留了源网格（odm_texturing/odm_textured_model_geo.obj），精确裁剪三角面并调用 Obj2Tiles 重切；
//    否则诚实报告状态，绝不用整瓦片删除冒充精确几何裁剪；点云暂未接入多边形重切；
// 5. 全程原子替换，失败或取消时自动清理临时目录，绝不留下半成品。

package main

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/meshcrop"
	"aeromesh/internal/pccrop"
	"aeromesh/internal/splat"
	"aeromesh/internal/tasks"
	"aeromesh/internal/terrain"
	"aeromesh/internal/updater"
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// CropExportItemStatus 描述单个成果类型的预计或实际裁剪状态。
type CropExportItemStatus struct {
	Key           string `json:"key"`           // "splat" | "dom" | "dsm" | "dtm" | "mesh" | "pointcloud"
	Label         string `json:"label"`         // 中文名称
	Status        string `json:"status"`        // "exact" | "unavailable" | "unsupported" | "missing" | "done" | "skipped" | "failed"
	Reason        string `json:"reason"`        // 清晰中文说明
	OriginalBytes int64  `json:"originalBytes"` // 原成果字节数
	ExportedBytes int64  `json:"exportedBytes"` // 导出字节数（仅导出后填充）
	FileCount     int    `json:"fileCount"`     // 导出文件数（仅导出后填充）
}

// CropExportPlan 描述导出前的预估信息与每个成果的可裁剪能力。
type CropExportPlan struct {
	TaskID           string                 `json:"taskId"`
	TaskDir          string                 `json:"taskDir"`
	HasClip          bool                   `json:"hasClip"`
	DisabledReason   string                 `json:"disabledReason,omitempty"`
	SuggestedOutName string                 `json:"suggestedOutName"`
	OutDir           string                 `json:"outDir"`
	OutDirExists     bool                   `json:"outDirExists"`
	KeepCount        int                    `json:"keepCount"`
	CutCount         int                    `json:"cutCount"`
	SpatialBoxCount  int                    `json:"spatialBoxCount"`
	HasZRange        bool                   `json:"hasZRange"`
	ZRange           [2]float64             `json:"zRange,omitempty"`
	KeepAreaSqM      float64                `json:"keepAreaSqM"`
	KeepAreaMu       float64                `json:"keepAreaMu"`
	HasSourcePLY       bool                   `json:"hasSourcePly"`
	HasSourceMesh      bool                   `json:"hasSourceMesh"`
	HasObj2Tiles       bool                   `json:"hasObj2Tiles"`
	HasSourceLAZ       bool                   `json:"hasSourceLaz"`
	HasPointCloudTools bool                   `json:"hasPointCloudTools"`
	HasGdalWarp        bool                   `json:"hasGdalWarp"`
	CanExportAny       bool                   `json:"canExportAny"`
	LatestCropDir      string                 `json:"latestCropDir,omitempty"`
	LatestCropLabel    string                 `json:"latestCropLabel,omitempty"`
	ClipMatchesLatest  bool                   `json:"clipMatchesLatest,omitempty"`
	LatestDoneKeys     []string               `json:"latestDoneKeys,omitempty"`
	SourceSplatNewer   bool                   `json:"sourceSplatNewer,omitempty"`
	Items              []CropExportItemStatus `json:"items"`
}

// CropExportResult 描述真裁剪导出完成后的实际产出统计。
type CropExportResult struct {
	OutputDir     string                 `json:"outputDir"`
	FileCount     int                    `json:"fileCount"`
	OriginalBytes int64                  `json:"originalBytes"`
	ExportedBytes int64                  `json:"exportedBytes"`
	ElapsedSec    float64                `json:"elapsedSec"`
	Items         []CropExportItemStatus `json:"items"`
}

// CropExportHistoryEntry 描述某个任务在磁盘上的一个历史真裁剪副本目录（-cropped / -cropped-*）。
type CropExportHistoryEntry struct {
	DirName       string `json:"dirName"`
	FullPath      string `json:"fullPath"`
	ShortLabel    string `json:"shortLabel"`
	ModTimeMs     int64  `json:"modTimeMs"`
	ExportedBytes int64  `json:"exportedBytes"`
	FileCount     int    `json:"fileCount"`
	DoneCount     int    `json:"doneCount"`
	Has3DTiles    bool   `json:"has3DTiles"`
	HasSplat      bool   `json:"hasSplat"`
	HasPointCloud bool   `json:"hasPointCloud"`
	HasOrthoTiles bool   `json:"hasOrthoTiles"`
	HasDsmTiles   bool   `json:"hasDsmTiles"`
	HasDtmTiles   bool   `json:"hasDtmTiles"`
	IsActive      bool   `json:"isActive"`
}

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

func (a *App) resolveTaskDir(taskID string) (tasks.TaskRecord, string, error) {
	rec, ok := a.tasks.Get(taskID)
	if !ok {
		return tasks.TaskRecord{}, "", errors.New("任务不存在")
	}
	tdir := rec.OutputDir
	if tdir == "" && rec.NodeUUID != "" {
		tdir = filepath.Join(a.paths.DataDir, rec.NodeUUID)
	}
	if strings.TrimSpace(tdir) == "" {
		return rec, "", errors.New("任务成果目录不存在")
	}
	if _, err := os.Stat(tdir); err != nil {
		return rec, "", fmt.Errorf("无法访问任务成果目录: %w", err)
	}
	return rec, filepath.Clean(tdir), nil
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

func suggestUniqueCropOutName(taskDir string) string {
	parent := filepath.Dir(taskDir)
	base := filepath.Base(taskDir) + "-cropped"
	if _, err := os.Stat(filepath.Join(parent, base)); errors.Is(err, os.ErrNotExist) {
		return base
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d", base, i)
		if _, err := os.Stat(filepath.Join(parent, candidate)); errors.Is(err, os.ErrNotExist) {
			return candidate
		}
	}
	return fmt.Sprintf("%s-%d", base, time.Now().Unix())
}

func sanitizeCropOutName(raw string, taskDir string) (string, error) {
	defaultName := suggestUniqueCropOutName(taskDir)
	name := strings.TrimSpace(raw)
	if name == "" {
		name = defaultName
	}
	if strings.ContainsAny(name, `/\:*?"<>|`) || name == "." || name == ".." {
		return "", errors.New("导出目录名称包含非法字符，请使用纯文件夹名")
	}
	if strings.EqualFold(name, filepath.Base(taskDir)) {
		return "", errors.New("导出目录不能与原任务目录同名（禁止覆盖原成果）")
	}
	return name, nil
}

func findGdalToolInDir(engDir, exeName string) string {
	if strings.TrimSpace(engDir) == "" {
		return ""
	}
	var activeVer string
	if ptr, err := engine.LoadActivePointer(engDir); err == nil && ptr.Current != "" {
		activeVer = ptr.Current
		c := filepath.Join(engDir, activeVer, "odx", "venv", "Lib", "site-packages", "osgeo", exeName)
		if isRegularFile(c) {
			return c
		}
	}
	if entries, err := os.ReadDir(engDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() || ent.Name() == activeVer {
				continue
			}
			c := filepath.Join(engDir, ent.Name(), "odx", "venv", "Lib", "site-packages", "osgeo", exeName)
			if isRegularFile(c) {
				return c
			}
		}
	}
	return ""
}

func (a *App) findGdalTool(exeName string) string {
	a.mu.Lock()
	engDir := a.paths.EnginesDir
	a.mu.Unlock()
	return findGdalToolInDir(engDir, exeName)
}

func (a *App) findGdalWarpExe() string {
	return a.findGdalTool("gdalwarp.exe")
}

func (a *App) findGdalRasterizeExe() string {
	return a.findGdalTool("gdal_rasterize.exe")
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

func isValidClipPrism(sh clipItem) bool {
	if !sh.Spatial || sh.Kind != "prism" || len(sh.WGS84Polygon) < 3 || len(sh.ZRange) < 2 {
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
		if len(sh.WGS84Polygon) < 3 {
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
	if len(wgs84) < 3 {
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
			if len(p) < 2 {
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

// PreviewTaskCropExport 生成导出裁剪副本前的预估与能力说明（不写入任何文件）。
// 未检测到 clip.json 时返回 HasClip=false 与 DisabledReason（不抛 error，避免 Wails 控制台刷红）。
func (a *App) PreviewTaskCropExport(taskID, outName string) (CropExportPlan, error) {
	_, taskDir, err := a.resolveTaskDir(taskID)
	if err != nil {
		return CropExportPlan{DisabledReason: err.Error()}, nil
	}
	cf, _, err := loadSavedClipFile(taskDir)
	if err != nil {
		return CropExportPlan{TaskID: taskID, TaskDir: taskDir, HasClip: false, DisabledReason: err.Error()}, nil
	}
	safeName, err := sanitizeCropOutName(outName, taskDir)
	if err != nil {
		return CropExportPlan{}, err
	}
	keeps, cuts, spatialBoxes := classifyClipShapes(cf)
	if len(keeps) == 0 && len(cuts) == 0 && len(spatialBoxes) == 0 {
		return CropExportPlan{TaskID: taskID, TaskDir: taskDir, HasClip: true, DisabledReason: "没有处于显示状态的有效裁剪线框"}, nil
	}

	var keepArea float64
	for _, k := range keeps {
		keepArea += estimatePolygonAreaSqM(k.WGS84Polygon)
	}
	sourcePLY := filepath.Join(taskDir, "splat_source.ply")
	hasSourcePLY := isRegularFile(sourcePLY)
	sourceMeshOBJ := meshcrop.FindSourceMeshOBJ(taskDir)
	hasSourceMesh := sourceMeshOBJ != ""
	meshTools := meshcrop.FindEngineTools(a.paths.EnginesDir)
	hasObj2Tiles := meshTools.PythonExe != "" && meshTools.Obj2TilesExe != ""
	sourceLAZ := pccrop.FindSourceLAZ(taskDir)
	hasSourceLAZ := sourceLAZ != ""
	pcTools := pccrop.FindEngineTools(a.paths.EnginesDir)
	hasPCTools := pcTools.PythonExe != "" && pcTools.PDALExe != "" && pcTools.EntwineExe != ""
	gdalWarp := a.findGdalWarpExe()
	gdalRasterize := a.findGdalRasterizeExe()
	hasGdalWarp := gdalWarp != ""
	hasGdalCut := gdalRasterize != ""
	tc := a.GetSplatToolchainStatus()

	suggested := suggestUniqueCropOutName(taskDir)
	outDir := filepath.Join(filepath.Dir(taskDir), safeName)
	_, existErr := os.Stat(outDir)
	outDirExists := existErr == nil

	plan := CropExportPlan{
		TaskID:           taskID,
		TaskDir:          taskDir,
		HasClip:          true,
		SuggestedOutName: suggested,
		OutDir:           outDir,
		OutDirExists:     outDirExists,
		KeepCount:        len(keeps),
		CutCount:         len(cuts),
		SpatialBoxCount:  len(spatialBoxes),
		KeepAreaSqM:      keepArea,
		KeepAreaMu:       keepArea / (2000.0 / 3.0),
		HasSourcePLY:       hasSourcePLY,
		HasSourceMesh:      hasSourceMesh,
		HasObj2Tiles:       hasObj2Tiles,
		HasSourceLAZ:       hasSourceLAZ,
		HasPointCloudTools: hasPCTools,
		HasGdalWarp:        hasGdalWarp,
	}
	if len(cf.ZRangeRelativeToOrigin) == 2 {
		plan.HasZRange = true
		plan.ZRange = [2]float64{cf.ZRangeRelativeToOrigin[0], cf.ZRangeRelativeToOrigin[1]}
	}

	// 1. 高斯泼溅
	splatDir := filepath.Join(taskDir, "splat_tiles")
	splatBytes, _ := dirSizeAndFiles(splatDir)
	splatItem := CropExportItemStatus{Key: "splat", Label: "高斯泼溅 (SPZ 3D Tiles)", OriginalBytes: splatBytes}
	switch {
	case !isRegularFile(filepath.Join(splatDir, "tileset.json")):
		splatItem.Status = "missing"
		splatItem.Reason = "无高斯泼溅成果"
	case !hasSourcePLY:
		splatItem.Status = "unavailable"
		splatItem.Reason = "未保留 splat_source.ply（请在「生成高斯泼溅」勾选「保留高斯源 PLY」后重跑）"
	case tc.GotilerPath == "":
		splatItem.Status = "unavailable"
		splatItem.Reason = "未安装高斯扩展包（缺少 gotiler.exe）"
	default:
		splatItem.Status = "exact"
		if len(keeps) == 0 && len(cuts) == 0 && len(spatialBoxes) > 0 {
			splatItem.Reason = fmt.Sprintf("基于 splat_source.ply 按 %d 个空间立体盒精确挖洞并重切 SPZ", len(spatialBoxes))
		} else if len(spatialBoxes) > 0 {
			splatItem.Reason = fmt.Sprintf("基于 splat_source.ply 按多线框 + 高度范围 + %d 个空间立体盒精确过滤并重切 SPZ", len(spatialBoxes))
		} else {
			splatItem.Reason = "基于 splat_source.ply 按多线框 + 高度范围精确过滤并重切 SPZ"
		}
		plan.CanExportAny = true
	}
	plan.Items = append(plan.Items, splatItem)

	// 2. 正射 DOM / DSM / DTM GeoTIFF（2.5D 栅格不支持空间立体盒）
	for _, tif := range []struct {
		key, label, relPath string
	}{
		{"dom", "正射影像 (DOM GeoTIFF)", filepath.Join("odm_orthophoto", "odm_orthophoto.tif")},
		{"dsm", "数字表面模型 (DSM GeoTIFF)", filepath.Join("odm_dem", "dsm.tif")},
		{"dtm", "数字地形模型 (DTM GeoTIFF)", filepath.Join("odm_dem", "dtm.tif")},
	} {
		full := filepath.Join(taskDir, tif.relPath)
		item := CropExportItemStatus{Key: tif.key, Label: tif.label}
		if st, serr := os.Stat(full); serr == nil && !st.IsDir() {
			item.OriginalBytes = st.Size()
			switch {
			case len(keeps) == 0 && len(cuts) == 0 && len(spatialBoxes) > 0:
				item.Status = "skipped"
				item.Reason = fmt.Sprintf("仅含 %d 个空间立体盒（2.5D 栅格不支持三维立体挖洞，已跳过）", len(spatialBoxes))
			case !hasGdalWarp:
				item.Status = "unavailable"
				item.Reason = "未在引擎目录检测到 gdalwarp.exe"
			case len(cuts) > 0 && !hasGdalCut:
				item.Status = "unavailable"
				item.Reason = "未检测到 gdal_rasterize.exe，无法执行挖洞裁剪"
			case len(keeps) > 0 && len(cuts) > 0:
				item.Status = "exact"
				item.Reason = "保留框裁切 + 挖洞框置透明/空值（gdalwarp + gdal_rasterize）"
				plan.CanExportAny = true
			case len(cuts) > 0:
				item.Status = "exact"
				item.Reason = "仅按挖洞框精确抠除置透明/空值（支持多框与越界挖洞）"
				plan.CanExportAny = true
			default:
				item.Status = "exact"
				item.Reason = "按保留框精确裁剪（保留原坐标系与分辨率）"
				plan.CanExportAny = true
			}
			if item.Status == "exact" && len(spatialBoxes) > 0 {
				item.Reason += fmt.Sprintf("（仅应用平面框，跳过 %d 个空间立体盒）", len(spatialBoxes))
			}
			if tif.key == "dom" && item.Status == "exact" {
				if hasAnyZoomDir(filepath.Join(taskDir, "orthophoto_tiles")) {
					item.Reason += "（含重建 orthophoto_tiles）"
				} else {
					item.Reason += "（仅 GeoTIFF；原任务暂无 orthophoto_tiles）"
				}
			} else if (tif.key == "dsm" || tif.key == "dtm") && item.Status == "exact" {
				if isRegularFile(filepath.Join(taskDir, "terrain_tiles", tif.key, "layer.json")) {
					item.Reason += "（含重建 terrain_tiles）"
				} else {
					item.Reason += "（仅 GeoTIFF；原任务暂无 terrain_tiles）"
				}
			}
		} else {
			item.Status = "missing"
			item.Reason = "无此成果"
		}
		plan.Items = append(plan.Items, item)
	}

	// 3. 倾斜模型（保留源网格时支持精确三角面裁剪 + Obj2Tiles 重切；路径对齐 manager.go 的 3d_tiles/model/tileset.json）
	meshDir := filepath.Join(taskDir, "3d_tiles", "model")
	meshBytes, _ := dirSizeAndFiles(meshDir)
	meshItem := CropExportItemStatus{Key: "mesh", Label: "倾斜模型 (3D Tiles)", OriginalBytes: meshBytes}
	switch {
	case !isRegularFile(filepath.Join(meshDir, "tileset.json")):
		meshItem.Status = "missing"
		meshItem.Reason = "无倾斜模型成果"
	case !hasSourceMesh:
		meshItem.Status = "unavailable"
		meshItem.Reason = "未保留源网格 odm_textured_model_geo.obj（新建任务开启「保留源网格」后可真裁剪导出；当前仅支持查看器 clip.json 预览或建模前导入 boundary.geojson）"
	case !hasObj2Tiles:
		meshItem.Status = "unavailable"
		meshItem.Reason = "未在引擎目录检测到 Python 或 Obj2Tiles.exe，无法重切 3D Tiles"
	default:
		meshItem.Status = "exact"
		meshItem.Reason = "基于源网格按多线框精确裁剪三角面（保留 UV）并按原任务 options.json 切片参数重切 3D Tiles"
		if len(spatialBoxes) > 0 {
			meshItem.Reason += fmt.Sprintf("（含 %d 个空间立体盒精确挖洞）", len(spatialBoxes))
		}
		plan.CanExportAny = true
	}
	plan.Items = append(plan.Items, meshItem)

	// 4. 点云（基于 odm_georeferenced_model.laz + pdal.exe + entwine.exe 精确裁剪与重切）
	pcDir := filepath.Join(taskDir, "entwine_pointcloud")
	pcBytes, _ := dirSizeAndFiles(pcDir)
	pcTilesDir := filepath.Join(taskDir, "3d_tiles", "pointcloud")
	pcTilesBytes, _ := dirSizeAndFiles(pcTilesDir)
	lazBytes := int64(0)
	if hasSourceLAZ {
		if st, serr := os.Stat(sourceLAZ); serr == nil {
			lazBytes = st.Size()
		}
	}
	pcTotalBytes := pcBytes + pcTilesBytes + lazBytes
	pcItem := CropExportItemStatus{Key: "pointcloud", Label: "点云 (LAZ / EPT / 3D Tiles)", OriginalBytes: pcTotalBytes}
	switch {
	case !hasSourceLAZ && pcBytes == 0 && pcTilesBytes == 0:
		pcItem.Status = "missing"
		pcItem.Reason = "无点云成果"
	case !hasSourceLAZ:
		pcItem.Status = "unavailable"
		pcItem.Reason = "未找到源点云 odm_georeferencing/odm_georeferenced_model.laz"
	case !hasPCTools:
		pcItem.Status = "unavailable"
		pcItem.Reason = "未在引擎目录检测到 Python / pdal.exe / entwine.exe"
	default:
		pcItem.Status = "exact"
		pcItem.Reason = "基于源点云 LAZ 逐点精确裁剪（支持凹多边形与多框挖洞）并重建 EPT 与 3D Tiles 点云"
		if len(spatialBoxes) > 0 {
			pcItem.Reason += fmt.Sprintf("（含 %d 个空间立体盒精确挖洞）", len(spatialBoxes))
		}
		plan.CanExportAny = true
	}
	plan.Items = append(plan.Items, pcItem)

	// 5. 对比原版当前 clip.json 与最新历史裁剪副本（防重复误点，保留补导/重导出口）
	populateDuplicateCropStatus(taskDir, &plan)

	return plan, nil
}

func fileSHA256Trimmed(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(bytes.TrimSpace(raw))
	return hex.EncodeToString(sum[:])
}

func detectExportedCropKeys(cropDir string) []string {
	var keys []string
	if isRegularFile(filepath.Join(cropDir, "splat_tiles", "tileset.json")) {
		keys = append(keys, "splat")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_orthophoto", "odm_orthophoto.tif")) {
		keys = append(keys, "dom")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_dem", "dsm.tif")) {
		keys = append(keys, "dsm")
	}
	if isRegularFile(filepath.Join(cropDir, "odm_dem", "dtm.tif")) {
		keys = append(keys, "dtm")
	}
	if isRegularFile(filepath.Join(cropDir, "3d_tiles", "model", "tileset.json")) {
		keys = append(keys, "mesh")
	}
	if isRegularFile(filepath.Join(cropDir, "3d_tiles", "pointcloud", "tileset.json")) ||
		isRegularFile(filepath.Join(cropDir, "odm_georeferencing", "odm_georeferenced_model.laz")) {
		keys = append(keys, "pointcloud")
	}
	return keys
}

func populateDuplicateCropStatus(taskDir string, plan *CropExportPlan) {
	if plan == nil || !plan.HasClip {
		return
	}
	history, err := listCropExportsInDir(taskDir, "")
	if err != nil || len(history) == 0 {
		return
	}
	latest := history[0]
	plan.LatestCropDir = latest.DirName
	plan.LatestCropLabel = latest.ShortLabel
	plan.LatestDoneKeys = detectExportedCropKeys(latest.FullPath)

	curHash := fileSHA256Trimmed(filepath.Join(taskDir, "clip.json"))
	latestHash := fileSHA256Trimmed(filepath.Join(latest.FullPath, "clip.json"))
	if curHash != "" && curHash == latestHash {
		plan.ClipMatchesLatest = true
	}
	if st, serr := os.Stat(filepath.Join(taskDir, "splat_source.ply")); serr == nil {
		if st.ModTime().UnixMilli() > latest.ModTimeMs {
			plan.SourceSplatNewer = true
		}
	}
}

// ListTaskCropExports 扫描任务目录同级下的历史真裁剪副本（<baseName>-cropped / <baseName>-cropped-*），按修改时间倒序返回。
func (a *App) ListTaskCropExports(taskID string) ([]CropExportHistoryEntry, error) {
	rec, taskDir, err := a.resolveTaskDir(taskID)
	if err != nil {
		return nil, err
	}
	return listCropExportsInDir(taskDir, rec.ActiveCropDir)
}

func isValidCroppedSiblingName(baseName, dirName string) bool {
	if baseName == "" || dirName == "" || dirName == "." || dirName == ".." {
		return false
	}
	if strings.ContainsAny(dirName, `/\:*?"<>|`) || strings.ContainsRune(dirName, '\x00') {
		return false
	}
	lowerName := strings.ToLower(dirName)
	if strings.HasSuffix(lowerName, ".tmp") {
		return false
	}
	lowerBase := strings.ToLower(baseName)
	exactPrefix := lowerBase + "-cropped"
	return lowerName == exactPrefix || (strings.HasPrefix(lowerName, exactPrefix+"-") && len(lowerName) > len(exactPrefix)+1)
}

func countDoneInReadme(readmePath string) int {
	raw, err := os.ReadFile(readmePath)
	if err != nil {
		return 0
	}
	count := 0
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.Contains(line, "[done]") {
			count++
		}
	}
	return count
}

func listCropExportsInDir(taskDir, activeCropDir string) ([]CropExportHistoryEntry, error) {
	parent := filepath.Dir(taskDir)
	baseName := filepath.Base(taskDir)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, fmt.Errorf("扫描裁剪副本目录失败: %w", err)
	}
	prefix := baseName + "-"
	out := make([]CropExportHistoryEntry, 0)
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		name := ent.Name()
		if !isValidCroppedSiblingName(baseName, name) {
			continue
		}
		fullPath := filepath.Join(parent, name)
		info, ierr := ent.Info()
		if ierr != nil {
			continue
		}
		bytes, files := dirSizeAndFiles(fullPath)
		shortLabel := name
		if len(name) > len(prefix) && strings.EqualFold(name[:len(prefix)], prefix) {
			shortLabel = name[len(prefix):]
		}
		out = append(out, CropExportHistoryEntry{
			DirName:       name,
			FullPath:      fullPath,
			ShortLabel:    shortLabel,
			ModTimeMs:     info.ModTime().UnixMilli(),
			ExportedBytes: bytes,
			FileCount:     files,
			DoneCount:     countDoneInReadme(filepath.Join(fullPath, "README_cropped.txt")),
			Has3DTiles:    isRegularFile(filepath.Join(fullPath, "3d_tiles", "model", "tileset.json")),
			HasSplat:      isRegularFile(filepath.Join(fullPath, "splat_tiles", "tileset.json")),
			HasPointCloud: isRegularFile(filepath.Join(fullPath, "3d_tiles", "pointcloud", "tileset.json")),
			HasOrthoTiles: hasAnyZoomDir(filepath.Join(fullPath, "orthophoto_tiles")),
			HasDsmTiles:   isRegularFile(filepath.Join(fullPath, "terrain_tiles", "dsm", "layer.json")),
			HasDtmTiles:   isRegularFile(filepath.Join(fullPath, "terrain_tiles", "dtm", "layer.json")),
			IsActive:      activeCropDir != "" && name == activeCropDir,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ModTimeMs != out[j].ModTimeMs {
			return out[i].ModTimeMs > out[j].ModTimeMs
		}
		return out[i].DirName > out[j].DirName
	})
	return out, nil
}

// SetTaskActiveCropExport 设置或清除任务默认预览/打开的真裁剪副本（dirName 为空表示恢复原版）。
func (a *App) SetTaskActiveCropExport(taskID, dirName string) (tasks.TaskRecord, error) {
	_, taskDir, err := a.resolveTaskDir(taskID)
	if err != nil {
		return tasks.TaskRecord{}, err
	}
	cleanName := strings.TrimSpace(dirName)
	if cleanName == "" {
		return a.tasks.SetActiveCropDir(taskID, "")
	}
	a.mu.Lock()
	dataDir := a.paths.DataDir
	a.mu.Unlock()
	if err := validateActiveCropExportDir(dataDir, taskDir, cleanName); err != nil {
		return tasks.TaskRecord{}, err
	}
	return a.tasks.SetActiveCropDir(taskID, cleanName)
}

func validateActiveCropExportDir(dataDir, taskDir, dirName string) error {
	cleanName := strings.TrimSpace(dirName)
	if !isValidCroppedSiblingName(filepath.Base(taskDir), cleanName) {
		return errors.New("非法的裁剪副本目录名")
	}
	cleanDataDir := filepath.Clean(dataDir)
	if cleanDataDir == "" || cleanDataDir == "." {
		return errors.New("数据目录未初始化")
	}
	target := filepath.Clean(filepath.Join(cleanDataDir, cleanName))
	if filepath.Dir(target) != cleanDataDir || filepath.Base(target) != cleanName {
		return errors.New("裁剪副本路径超出允许范围")
	}
	if !strings.EqualFold(filepath.Clean(filepath.Dir(taskDir)), cleanDataDir) {
		return errors.New("任务目录与数据目录不一致")
	}
	info, err := os.Stat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("裁剪副本目录不存在：%s", cleanName)
		}
		return fmt.Errorf("无法访问裁剪副本目录: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("目标路径不是目录：%s", cleanName)
	}
	return nil
}

// CancelTaskCropExport 取消正在进行的真裁剪导出并清理临时目录。
func (a *App) CancelTaskCropExport(taskID string) {
	a.mu.Lock()
	fn := a.cropExportCancels[taskID]
	a.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// ExportTaskCropped 在独立同级目录生成真裁剪副本（原子写，原任务目录只读不改，失败/取消不留半成品）。
// selectedKeys 指定要导出的产物 key 列表（如 ["mesh","dom"]）；为空时返回错误防止误跑全包。
func (a *App) ExportTaskCropped(taskID, outName string, selectedKeys []string) (CropExportResult, error) {
	t0 := time.Now()
	plan, err := a.PreviewTaskCropExport(taskID, outName)
	if err != nil {
		return CropExportResult{}, err
	}
	if !plan.HasClip {
		msg := plan.DisabledReason
		if msg == "" {
			msg = "未找到裁剪配置文件 clip.json"
		}
		return CropExportResult{}, errors.New(msg)
	}
	if !plan.CanExportAny {
		return CropExportResult{}, errors.New("当前没有可执行真裁剪的成果（请保留源网格、splat_source.ply 或生成 DOM/DEM/点云 后再导出）")
	}
	selectedSet := make(map[string]bool, len(selectedKeys))
	for _, k := range selectedKeys {
		if tk := strings.TrimSpace(k); tk != "" {
			selectedSet[tk] = true
		}
	}
	if len(selectedSet) == 0 {
		return CropExportResult{}, errors.New("请至少勾选 1 项要导出的产物")
	}

	var exactTotal, exactIdx int
	for _, item := range plan.Items {
		if item.Status == "exact" && selectedSet[item.Key] {
			exactTotal++
		}
	}
	if exactTotal == 0 {
		return CropExportResult{}, errors.New("所选产物均不可执行真裁剪，请重新勾选")
	}

	taskDir := plan.TaskDir
	outDir := plan.OutDir
	if _, serr := os.Stat(outDir); serr == nil {
		return CropExportResult{}, fmt.Errorf("导出目录已存在：%s（请更换名称，避免覆盖）", outDir)
	}

	requiredBytes := estimateCropRequiredBytes(plan, selectedSet)
	if err := updater.CheckDiskSpace(filepath.Dir(outDir), requiredBytes); err != nil {
		return CropExportResult{}, err
	}

	cf, clipRaw, err := loadSavedClipFile(taskDir)
	if err != nil {
		return CropExportResult{}, err
	}
	keeps, cuts, spatialBoxes := classifyClipShapes(cf)

	a.mu.Lock()
	if a.cropExportCancels == nil {
		a.cropExportCancels = make(map[string]context.CancelFunc)
	}
	if _, running := a.cropExportCancels[taskID]; running {
		a.mu.Unlock()
		return CropExportResult{}, errors.New("该任务正在导出真裁剪副本")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cropExportCancels[taskID] = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		delete(a.cropExportCancels, taskID)
		a.mu.Unlock()
	}()

	stageDir := outDir + ".tmp"
	_ = os.RemoveAll(stageDir)
	if err := os.MkdirAll(stageDir, 0o755); err != nil {
		return CropExportResult{}, fmt.Errorf("创建临时导出目录失败: %w", err)
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stageDir)
		}
	}()

	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 开始导出真裁剪副本（多核加速）→ %s", outDir))

	// 保存 clip.json 与可选保留/挖洞 GeoJSON
	if err := os.WriteFile(filepath.Join(stageDir, "clip.json"), clipRaw, 0o644); err != nil {
		return CropExportResult{}, fmt.Errorf("写入 clip.json 失败: %w", err)
	}
	var keepCutlinePath string
	if len(keeps) > 0 {
		if gj, gerr := buildMultiPolygonGeoJSON(keeps); gerr == nil {
			keepCutlinePath = filepath.Join(stageDir, "boundary.geojson")
			if werr := os.WriteFile(keepCutlinePath, []byte(gj), 0o644); werr != nil {
				return CropExportResult{}, fmt.Errorf("写入 boundary.geojson 失败: %w", werr)
			}
		}
	}
	var cutsGeoJSONPath string
	if len(cuts) > 0 {
		if gj, gerr := buildMultiPolygonGeoJSON(cuts); gerr == nil {
			cutsGeoJSONPath = filepath.Join(stageDir, ".cuts_tmp.geojson")
			if werr := os.WriteFile(cutsGeoJSONPath, []byte(gj), 0o644); werr != nil {
				return CropExportResult{}, fmt.Errorf("写入临时挖洞文件失败: %w", werr)
			}
		}
	}

	res := CropExportResult{
		OutputDir: outDir,
		Items:     make([]CropExportItemStatus, 0, len(plan.Items)),
	}

	tc := a.GetSplatToolchainStatus()
	gdalWarp := a.findGdalWarpExe()
	gdalRasterize := a.findGdalRasterizeExe()
	a.mu.Lock()
	enginesDir := a.paths.EnginesDir
	activeEngine := a.cfg.ActiveEngine
	workDir := a.paths.WorkDir
	a.mu.Unlock()
	srcHasOrthoTiles := hasAnyZoomDir(filepath.Join(taskDir, "orthophoto_tiles"))

	for _, item := range plan.Items {
		if ctx.Err() != nil {
			a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
			return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
		}
		res.OriginalBytes += item.OriginalBytes
		outItem := item
		if item.Status != "exact" {
			if item.Status == "unavailable" || item.Status == "unsupported" {
				outItem.Status = "skipped"
			}
			res.Items = append(res.Items, outItem)
			continue
		}
		if !selectedSet[item.Key] {
			outItem.Status = "skipped"
			outItem.Reason = "未勾选导出"
			res.Items = append(res.Items, outItem)
			continue
		}

		exactIdx++
		a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] [%d/%d] 正在裁剪 %s（原 %.1f MB）...",
			exactIdx, exactTotal, item.Label, float64(item.OriginalBytes)/(1024*1024)))

		switch item.Key {
		case "splat":
			bytes, files, serr := exportCroppedSplat(ctx, taskDir, stageDir, tc.GotilerPath, cf, keeps, cuts, spatialBoxes)
			if serr != nil {
				if ctx.Err() != nil {
					a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
					return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
				}
				outItem.Status = "failed"
				outItem.Reason = serr.Error()
				a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 高斯泼溅真裁剪失败：%v", serr))
			} else {
				outItem.Status = "done"
				outItem.ExportedBytes = bytes
				outItem.FileCount = files
				outItem.Reason = fmt.Sprintf("已完成精确裁剪（%.1f MB → %.1f MB，%d 个文件）",
					float64(item.OriginalBytes)/(1024*1024), float64(bytes)/(1024*1024), files)
				a.tasks.AppendTaskLog(taskID, "[AeroMesh] 高斯泼溅真裁剪完成："+outItem.Reason)
			}

		case "dom", "dsm", "dtm":
			relSrc := filepath.Join("odm_orthophoto", "odm_orthophoto.tif")
			if item.Key == "dsm" {
				relSrc = filepath.Join("odm_dem", "dsm.tif")
			} else if item.Key == "dtm" {
				relSrc = filepath.Join("odm_dem", "dtm.tif")
			}
			srcTif := filepath.Join(taskDir, relSrc)
			dstTif := filepath.Join(stageDir, relSrc)
			logPrefix := fmt.Sprintf("[GDAL %s] ", strings.ToUpper(item.Key))
			if err := os.MkdirAll(filepath.Dir(dstTif), 0o755); err != nil {
				outItem.Status = "failed"
				outItem.Reason = err.Error()
			} else if cerr := runGdalCropGeoTIFF(ctx, gdalWarp, gdalRasterize, item.Key == "dom", srcTif, dstTif, keepCutlinePath, cutsGeoJSONPath, func(line string) {
				a.tasks.AppendTaskLog(taskID, logPrefix+line)
			}); cerr != nil {
				if ctx.Err() != nil {
					a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
					return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
				}
				outItem.Status = "failed"
				outItem.Reason = cerr.Error()
				a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] %s 裁剪失败：%v", item.Label, cerr))
			} else if st, serr := os.Stat(dstTif); serr == nil {
				outItem.Status = "done"
				outItem.ExportedBytes = st.Size()
				outItem.FileCount = 1
				outItem.Reason = fmt.Sprintf("已完成 GeoTIFF 裁剪（%.1f MB → %.1f MB）",
					float64(item.OriginalBytes)/(1024*1024), float64(st.Size())/(1024*1024))
				if item.Key == "dom" && srcHasOrthoTiles {
					dstOrthoTiles := filepath.Join(stageDir, "orthophoto_tiles")
					a.tasks.AppendTaskLog(taskID, "[AeroMesh] 正在重建裁剪后的正射瓦片 orthophoto_tiles...")
					tileCount, terr := rebuildOrthophotoTiles(ctx, enginesDir, activeEngine, filepath.Join(taskDir, "orthophoto_tiles"), dstTif, dstOrthoTiles, func(line string) {
						a.tasks.AppendTaskLog(taskID, "[GDAL2TILES] "+line)
					})
					if terr != nil {
						if ctx.Err() != nil {
							a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
							return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
						}
						outItem.Reason += fmt.Sprintf("；orthophoto_tiles 重建失败: %v", terr)
						a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 警告：orthophoto_tiles 重建失败：%v", terr))
					} else {
						tb, tf := dirSizeAndFiles(dstOrthoTiles)
						outItem.ExportedBytes += tb
						outItem.FileCount += tf
						outItem.Reason += fmt.Sprintf("，已重建 orthophoto_tiles（%d 张）", tileCount)
						a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] orthophoto_tiles 重建完成（%d 张，%.1f MB）", tileCount, float64(tb)/(1024*1024)))
					}
				}
				a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] %s 完成：%s", item.Label, outItem.Reason))
			}

		case "mesh":
			outMeshDir := filepath.Join(stageDir, "3d_tiles", "model")
			clipPath := filepath.Join(stageDir, "clip.json")
			if cerr := meshcrop.CropAndTileMesh(ctx, meshcrop.CropOptions{
				TaskDir:    taskDir,
				ClipJSON:   clipPath,
				OutDir:     outMeshDir,
				StageDir:   stageDir,
				WorkDir:    a.paths.WorkDir,
				EnginesDir: a.paths.EnginesDir,
				OnLog: func(line string) {
					a.tasks.AppendTaskLog(taskID, "[MESH] "+line)
				},
			}); cerr != nil {
				if ctx.Err() != nil {
					a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
					return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
				}
				outItem.Status = "failed"
				outItem.Reason = cerr.Error()
				a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 倾斜模型真裁剪失败：%v", cerr))
			} else {
				bytes, files := dirSizeAndFiles(outMeshDir)
				outItem.Status = "done"
				outItem.ExportedBytes = bytes
				outItem.FileCount = files
				outItem.Reason = fmt.Sprintf("已完成源网格裁剪与 3D Tiles 重切（%.1f MB → %.1f MB，%d 个文件）",
					float64(item.OriginalBytes)/(1024*1024), float64(bytes)/(1024*1024), files)
				a.tasks.AppendTaskLog(taskID, "[AeroMesh] 倾斜模型真裁剪完成："+outItem.Reason)
			}

		case "pointcloud":
			clipPath := filepath.Join(stageDir, "clip.json")
			hasEPT := isRegularFile(filepath.Join(taskDir, "entwine_pointcloud", "ept.json"))
			hasPCTiles := isRegularFile(filepath.Join(taskDir, "3d_tiles", "pointcloud", "tileset.json"))
			if cerr := pccrop.CropAndTilePointCloud(ctx, pccrop.CropOptions{
				TaskDir:    taskDir,
				ClipJSON:   clipPath,
				StageDir:   stageDir,
				WorkDir:    a.paths.WorkDir,
				EnginesDir: a.paths.EnginesDir,
				BuildEPT:   hasEPT,
				BuildTiles: hasPCTiles,
				OnLog: func(line string) {
					a.tasks.AppendTaskLog(taskID, "[PC] "+line)
				},
			}); cerr != nil {
				if ctx.Err() != nil {
					a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
					return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
				}
				outItem.Status = "failed"
				outItem.Reason = cerr.Error()
				a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 点云真裁剪失败：%v", cerr))
			} else {
				var totalBytes int64
				var totalFiles int
				b1, f1 := dirSizeAndFiles(filepath.Join(stageDir, "odm_georeferencing"))
				b2, f2 := dirSizeAndFiles(filepath.Join(stageDir, "entwine_pointcloud"))
				b3, f3 := dirSizeAndFiles(filepath.Join(stageDir, "3d_tiles", "pointcloud"))
				totalBytes = b1 + b2 + b3
				totalFiles = f1 + f2 + f3
				outItem.Status = "done"
				outItem.ExportedBytes = totalBytes
				outItem.FileCount = totalFiles
				outItem.Reason = fmt.Sprintf("已完成点云真裁剪与重切（%.1f MB → %.1f MB，%d 个文件）",
					float64(item.OriginalBytes)/(1024*1024), float64(totalBytes)/(1024*1024), totalFiles)
				a.tasks.AppendTaskLog(taskID, "[AeroMesh] 点云真裁剪完成："+outItem.Reason)
			}
		}
		res.Items = append(res.Items, outItem)
	}

	if ctx.Err() != nil {
		return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
	}

	// 若源任务存在 Quantized-Mesh 地形瓦片且本次导出了对应 DEM，复用 terrain.GenerateForTask 重建。
	if terrainNotes, terr := rebuildTerrainTilesIfNeeded(ctx, enginesDir, activeEngine, workDir, taskDir, stageDir, func(line string) {
		a.tasks.AppendTaskLog(taskID, "[TERRAIN] "+line)
	}); terr != nil {
		if ctx.Err() != nil {
			a.tasks.AppendTaskLog(taskID, "[AeroMesh] 已取消真裁剪导出，正在清理临时目录...")
			return CropExportResult{}, errors.New("已取消真裁剪导出（临时目录已清理）")
		}
		a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 警告：terrain_tiles 重建失败：%v", terr))
	} else if len(terrainNotes) > 0 {
		for _, note := range terrainNotes {
			a.tasks.AppendTaskLog(taskID, "[AeroMesh] "+note)
		}
		for i := range res.Items {
			key := res.Items[i].Key
			if (key == "dsm" || key == "dtm") && res.Items[i].Status == "done" {
				tdir := filepath.Join(stageDir, "terrain_tiles", key)
				if isRegularFile(filepath.Join(tdir, "layer.json")) {
					tb, tf := dirSizeAndFiles(tdir)
					res.Items[i].ExportedBytes += tb
					res.Items[i].FileCount += tf
					res.Items[i].Reason += fmt.Sprintf("，已重建 terrain_tiles/%s（%d 个文件）", key, tf)
				}
			}
		}
	}

	var doneCount int
	for _, it := range res.Items {
		if it.Status == "done" {
			doneCount++
		}
	}
	if doneCount == 0 {
		return CropExportResult{}, errors.New("所有可裁剪项均执行失败，已自动清理临时目录")
	}

	// 原子提交前清理临时挖洞 GeoJSON，避免残留在正式 -cropped 目录中
	if cutsGeoJSONPath != "" {
		_ = os.Remove(cutsGeoJSONPath)
	}

	// 写入说明文件 README_cropped.txt
	var sb strings.Builder
	sb.WriteString("AeroMesh 真裁剪导出副本说明\n")
	sb.WriteString("================================\n")
	fmt.Fprintf(&sb, "源任务目录：%s（只读未修改）\n", taskDir)
	fmt.Fprintf(&sb, "导出时间：%s\n", time.Now().Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&sb, "线框统计：保留框 %d 个，平面挖洞框 %d 个，空间立体盒 %d 个\n\n", len(keeps), len(cuts), len(spatialBoxes))
	for _, it := range res.Items {
		fmt.Fprintf(&sb, "- %s [%s]: %s\n", it.Label, it.Status, it.Reason)
	}
	_ = os.WriteFile(filepath.Join(stageDir, "README_cropped.txt"), []byte(sb.String()), 0o644)

	totalBytes, fileCount := dirSizeAndFiles(stageDir)
	res.ExportedBytes = totalBytes
	res.FileCount = fileCount
	res.ElapsedSec = time.Since(t0).Seconds()

	if err := os.Rename(stageDir, outDir); err != nil {
		return CropExportResult{}, fmt.Errorf("原子提交导出目录失败: %w", err)
	}
	committed = true
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 真裁剪副本导出完成：%s（%d 个文件，%.1f MB，耗时 %.1fs）",
		outDir, res.FileCount, float64(res.ExportedBytes)/(1024*1024), res.ElapsedSec))
	return res, nil
}

type splatOBB struct {
	CenterENU   [3]float64
	HalfExtents [3]float64
	CosNegYaw   float64
	SinNegYaw   float64
}

func buildSplatOBBs(lla splat.ReferenceLLA, spatialBoxes []clipItem) []splatOBB {
	out := make([]splatOBB, 0, len(spatialBoxes))
	for _, sh := range spatialBoxes {
		if !isValidClipOBB(sh.Box) {
			continue
		}
		center := splat.WGS84ToENU(lla, splat.ReferenceLLA{
			Longitude: sh.Box.CenterLonLatHeight[0],
			Latitude:  sh.Box.CenterLonLatHeight[1],
			Altitude:  sh.Box.CenterLonLatHeight[2],
		})
		out = append(out, splatOBB{
			CenterENU:   center,
			HalfExtents: [3]float64{sh.Box.HalfExtents[0], sh.Box.HalfExtents[1], sh.Box.HalfExtents[2]},
			CosNegYaw:   math.Cos(-sh.Box.YawRad),
			SinNegYaw:   math.Sin(-sh.Box.YawRad),
		})
	}
	return out
}

func pointInsideOBB(x, y, z float64, obb splatOBB) bool {
	dx := x - obb.CenterENU[0]
	dy := y - obb.CenterENU[1]
	dz := z - obb.CenterENU[2]
	lx := obb.CosNegYaw*dx - obb.SinNegYaw*dy
	ly := obb.SinNegYaw*dx + obb.CosNegYaw*dy
	return math.Abs(lx) <= obb.HalfExtents[0] &&
		math.Abs(ly) <= obb.HalfExtents[1] &&
		math.Abs(dz) <= obb.HalfExtents[2]
}

func pointInsideAnyOBB(x, y, z float64, obbs []splatOBB) bool {
	for _, obb := range obbs {
		if pointInsideOBB(x, y, z, obb) {
			return true
		}
	}
	return false
}

func plyScalarSize(typ string) (int, bool) {
	switch typ {
	case "char", "int8", "uchar", "uint8":
		return 1, true
	case "short", "int16", "ushort", "uint16":
		return 2, true
	case "int", "int32", "uint", "uint32", "float", "float32":
		return 4, true
	case "double", "float64":
		return 8, true
	default:
		return 0, false
	}
}

func readPLYScalarFloat64(rec []byte, offset int, typ string) (float64, error) {
	switch typ {
	case "float", "float32":
		return float64(math.Float32frombits(binary.LittleEndian.Uint32(rec[offset : offset+4]))), nil
	case "double", "float64":
		return math.Float64frombits(binary.LittleEndian.Uint64(rec[offset : offset+8])), nil
	case "char", "int8":
		return float64(int8(rec[offset])), nil
	case "uchar", "uint8":
		return float64(rec[offset]), nil
	case "short", "int16":
		return float64(int16(binary.LittleEndian.Uint16(rec[offset : offset+2]))), nil
	case "ushort", "uint16":
		return float64(binary.LittleEndian.Uint16(rec[offset : offset+2])), nil
	case "int", "int32":
		return float64(int32(binary.LittleEndian.Uint32(rec[offset : offset+4]))), nil
	case "uint", "uint32":
		return float64(binary.LittleEndian.Uint32(rec[offset : offset+4])), nil
	default:
		return 0, fmt.Errorf("不支持的 PLY 属性类型: %s", typ)
	}
}

type splatPrism struct {
	ENUPoly [][2]float64
	ZMinENU float64
	ZMaxENU float64
}

func buildSplatPrisms(lla splat.ReferenceLLA, spatialItems []clipItem) []splatPrism {
	out := make([]splatPrism, 0)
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
		out = append(out, splatPrism{ENUPoly: poly, ZMinENU: zMin, ZMaxENU: zMax})
	}
	return out
}

func pointInENUPoly(x, y float64, poly [][2]float64) bool {
	inside := false
	j := len(poly) - 1
	for i := 0; i < len(poly); i++ {
		xi, yi := poly[i][0], poly[i][1]
		xj, yj := poly[j][0], poly[j][1]
		if ((yi > y) != (yj > y)) && (x < (xj-xi)*(y-yi)/(yj-yi+1e-12)+xi) {
			inside = !inside
		}
		j = i
	}
	return inside
}

func pointInsideAnyPrism(x, y, z float64, prisms []splatPrism) bool {
	for _, pr := range prisms {
		if z < pr.ZMinENU || z > pr.ZMaxENU {
			continue
		}
		if pointInENUPoly(x, y, pr.ENUPoly) {
			return true
		}
	}
	return false
}

func filterPLYBySpatialOBBs(srcPath, dstPath string, obbs []splatOBB) (int64, error) {
	return filterPLYBySpatialVolumes(srcPath, dstPath, obbs, nil)
}

func filterPLYBySpatialVolumes(srcPath, dstPath string, obbs []splatOBB, prisms []splatPrism) (int64, error) {
	in, err := os.Open(srcPath)
	if err != nil {
		return 0, err
	}
	defer in.Close()

	r := bufio.NewReaderSize(in, 256*1024)
	var headerLines []string
	vertexLineIdx := -1
	var vertexCount int64
	isBinaryLE := false
	inVertex := false
	headerDone := false
	stride := 0
	offsets := [3]int{-1, -1, -1}
	types := [3]string{}

	for {
		line, rerr := r.ReadString('\n')
		trimmed := strings.TrimSpace(line)
		headerLines = append(headerLines, trimmed)
		fields := strings.Fields(trimmed)
		if len(fields) >= 2 {
			switch fields[0] {
			case "format":
				if fields[1] == "binary_little_endian" {
					isBinaryLE = true
				}
			case "element":
				if fields[1] == "vertex" && len(fields) >= 3 {
					inVertex = true
					vertexLineIdx = len(headerLines) - 1
					n, perr := strconv.ParseInt(fields[2], 10, 64)
					if perr != nil || n < 0 {
						return 0, fmt.Errorf("无效的 PLY 顶点数量: %s", trimmed)
					}
					vertexCount = n
				} else {
					inVertex = false
				}
			case "property":
				if inVertex && len(fields) >= 3 {
					if fields[1] == "list" {
						return 0, errors.New("不支持带 list 属性的 Gaussian PLY 顶点")
					}
					sz, ok := plyScalarSize(fields[1])
					if !ok {
						return 0, fmt.Errorf("不支持的 PLY 属性类型: %s", fields[1])
					}
					switch fields[2] {
					case "x":
						offsets[0], types[0] = stride, fields[1]
					case "y":
						offsets[1], types[1] = stride, fields[1]
					case "z":
						offsets[2], types[2] = stride, fields[1]
					}
					stride += sz
				}
			}
		}
		if trimmed == "end_header" {
			headerDone = true
			break
		}
		if rerr != nil {
			break
		}
	}
	if !headerDone || !isBinaryLE || vertexLineIdx < 0 || stride <= 0 || offsets[0] < 0 || offsets[1] < 0 || offsets[2] < 0 {
		return 0, errors.New("无法解析 binary_little_endian Gaussian PLY 头部")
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
	buf := make([]byte, stride*batchVerts)
	remaining := vertexCount
	var kept int64
	for remaining > 0 {
		n := batchVerts
		if int64(n) > remaining {
			n = int(remaining)
		}
		chunk := buf[:n*stride]
		if _, err := io.ReadFull(r, chunk); err != nil {
			return 0, fmt.Errorf("读取 PLY 顶点数据失败: %w", err)
		}
		for i := 0; i < n; i++ {
			rec := chunk[i*stride : (i+1)*stride]
			x, err := readPLYScalarFloat64(rec, offsets[0], types[0])
			if err != nil {
				return 0, err
			}
			y, err := readPLYScalarFloat64(rec, offsets[1], types[1])
			if err != nil {
				return 0, err
			}
			z, err := readPLYScalarFloat64(rec, offsets[2], types[2])
			if err != nil {
				return 0, err
			}
			if !pointInsideAnyOBB(x, y, z, obbs) && !pointInsideAnyPrism(x, y, z, prisms) {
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
	headerLines[vertexLineIdx] = fmt.Sprintf("element vertex %d", kept)
	if _, err := io.WriteString(out, strings.Join(headerLines, "\n")+"\n"); err != nil {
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
		obbKept, err := filterPLYBySpatialVolumes(curPLY, filteredPLY, spatialOBBs, spatialPrisms)
		if err != nil {
			return 0, 0, fmt.Errorf("空间立体几何过滤高斯 PLY 失败: %w", err)
		}
		keptCount = obbKept
	}
	if keptCount == 0 {
		return 0, 0, errors.New("裁剪后剩余 0 个高斯点，请检查裁剪框位置与高度范围")
	}

	outTiles := filepath.Join(stageDir, "splat_tiles")
	shDegree := detectPLYSHDegree(filteredPLY)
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

// estimateCropRequiredBytes 根据所选 exact 成果原体积估算导出所需空间（1.5x + 512MB 余量）。
func estimateCropRequiredBytes(plan CropExportPlan, selectedSet map[string]bool) int64 {
	const safetyBytes int64 = 512 * 1024 * 1024
	var sum int64
	for _, item := range plan.Items {
		if item.Status == "exact" && selectedSet[item.Key] && item.OriginalBytes > 0 {
			sum += item.OriginalBytes
		}
	}
	return int64(math.Ceil(float64(sum)*1.5)) + safetyBytes
}

// detectPLYSHDegree 读取 PLY ASCII 头部的 f_rest_* 属性数量，换算球谐阶数（0~3）。
// 0→SH0，9→SH1，24→SH2，45→SH3，公式：deg = sqrt(restCount/3 + 1) - 1。
func detectPLYSHDegree(plyPath string) int {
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

// buildGdalEnv 基于 GDAL 可执行文件目录推导 data/proj 与 data/gdal，干净覆盖 env 中的 PROJ_DATA/PROJ_LIB/GDAL_DATA。
func buildGdalEnv(exe string, baseEnv []string) []string {
	exeDir := filepath.Dir(exe)
	overrides := make(map[string]string, 3)

	projDir := filepath.Join(exeDir, "data", "proj")
	if st, err := os.Stat(projDir); err == nil && st.IsDir() {
		overrides["PROJ_DATA"] = projDir
		overrides["PROJ_LIB"] = projDir
	}
	gdalDir := filepath.Join(exeDir, "data", "gdal")
	if st, err := os.Stat(gdalDir); err == nil && st.IsDir() {
		overrides["GDAL_DATA"] = gdalDir
	}

	env := make([]string, 0, len(baseEnv)+len(overrides))
	for _, entry := range baseEnv {
		eq := strings.IndexByte(entry, '=')
		if eq <= 0 {
			env = append(env, entry)
			continue
		}
		keyUpper := strings.ToUpper(entry[:eq])
		if _, replaced := overrides[keyUpper]; replaced {
			continue
		}
		env = append(env, entry)
	}
	for _, k := range []string{"PROJ_DATA", "PROJ_LIB", "GDAL_DATA"} {
		if v, ok := overrides[k]; ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func runGdalCropGeoTIFF(ctx context.Context, gdalWarpExe, gdalRasterizeExe string, isRGB bool, srcTif, dstTif, keepGeoJSON, cutsGeoJSON string, onLog func(string)) error {
	args := []string{
		"-overwrite",
		"-multi",
		"-wo", "NUM_THREADS=ALL_CPUS",
	}
	if keepGeoJSON != "" {
		args = append(args, "-cutline", keepGeoJSON, "-crop_to_cutline")
	}
	if isRGB {
		args = append(args, "-dstalpha")
	} else {
		args = append(args, "-dstnodata", "-9999")
	}
	args = append(args,
		"-of", "GTiff",
		"-co", "COMPRESS=DEFLATE",
		"-co", "ZLEVEL=3",
		"-co", "TILED=YES",
		"-co", "NUM_THREADS=ALL_CPUS",
		srcTif, dstTif,
	)

	if onLog != nil {
		onLog("开始 gdalwarp 多核重压缩...")
	}
	if err := runGdalCommandStream(ctx, gdalWarpExe, args, onLog); err != nil {
		return fmt.Errorf("gdalwarp 失败: %w", err)
	}

	if cutsGeoJSON != "" {
		if gdalRasterizeExe == "" {
			return errors.New("缺少 gdal_rasterize.exe，无法执行挖洞")
		}
		var rargs []string
		if isRGB {
			// gdalwarp -dstalpha 后，RGB 影像第 4 波段为 Alpha 通道
			rargs = []string{"-b", "4", "-burn", "0", cutsGeoJSON, dstTif}
		} else {
			rargs = []string{"-b", "1", "-burn", "-9999", cutsGeoJSON, dstTif}
		}
		if onLog != nil {
			onLog("开始 gdal_rasterize 挖洞处理...")
		}
		if err := runGdalCommandStream(ctx, gdalRasterizeExe, rargs, onLog); err != nil {
			return fmt.Errorf("gdal_rasterize 挖洞失败: %w", err)
		}
	}
	return nil
}

func runGdalCommandStream(ctx context.Context, exe string, args []string, onLog func(string)) error {
	return runGdalCommandStreamWithEnv(ctx, exe, args, buildGdalEnv(exe, os.Environ()), onLog)
}

func runGdalCommandStreamWithEnv(ctx context.Context, exe string, args []string, env []string, onLog func(string)) error {
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Env = env
	hideSplatSubprocess(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	var mu sync.Mutex
	var lastLines []string
	emit := func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		mu.Lock()
		if len(lastLines) < 8 {
			lastLines = append(lastLines, trimmed)
		} else {
			copy(lastLines, lastLines[1:])
			lastLines[len(lastLines)-1] = trimmed
		}
		mu.Unlock()
		if onLog != nil {
			onLog(trimmed)
		}
	}

	var wg sync.WaitGroup
	streamReader := func(r io.Reader) {
		defer wg.Done()
		buf := make([]byte, 512)
		var pending strings.Builder
		var progressPct string
		flushProgress := func(chunk string) {
			// GDAL 进度输出形如 "0...10...20...100 - done."（无换行）
			clean := strings.TrimSpace(chunk)
			if clean == "" {
				return
			}
			if strings.Contains(clean, "done.") || len(clean) >= 16 || strings.Contains(clean, "ERROR") || strings.Contains(clean, "Warning") {
				emit(clean)
				progressPct = ""
				return
			}
			if clean != progressPct {
				progressPct = clean
				emit("进度 " + clean)
			}
		}
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				pending.Write(buf[:n])
				s := pending.String()
				for {
					idx := strings.IndexAny(s, "\r\n")
					if idx >= 0 {
						emit(s[:idx])
						s = s[idx+1:]
						continue
					}
					// 对无换行的 GDAL "..." 进度块按段即时刷新
					if dotIdx := strings.LastIndex(s, "..."); dotIdx >= 0 && len(s) >= 4 {
						flushProgress(s[:dotIdx+3])
						s = s[dotIdx+3:]
						continue
					}
					break
				}
				pending.Reset()
				pending.WriteString(s)
			}
			if rerr != nil {
				if pending.Len() > 0 {
					emit(pending.String())
				}
				return
			}
		}
	}

	wg.Add(2)
	go streamReader(stdout)
	go streamReader(stderr)
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		mu.Lock()
		tail := strings.Join(lastLines, " | ")
		mu.Unlock()
		if tail != "" {
			return fmt.Errorf("%s", tail)
		}
		return err
	}
	return nil
}

func copyFileAtomic(srcPath, dstPath string) error {
	in, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer in.Close()

	dir := filepath.Dir(dstPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".copy-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = tmp.Close()
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := io.Copy(tmp, in); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dstPath); err != nil {
		return err
	}
	success = true
	return nil
}

func detectZoomRange(dir string) (int, int, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, false
	}
	var zooms []int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if z, convErr := strconv.Atoi(e.Name()); convErr == nil && z >= 0 && z <= 30 {
			zooms = append(zooms, z)
		}
	}
	if len(zooms) == 0 {
		return 0, 0, false
	}
	sort.Ints(zooms)
	return zooms[0], zooms[len(zooms)-1], true
}

func hasAnyZoomDir(dir string) bool {
	_, _, ok := detectZoomRange(dir)
	return ok
}

func cropWorkerCount() int {
	n := runtime.NumCPU()
	if n < 1 {
		return 1
	}
	if n > 8 {
		return 8
	}
	return n
}

func rebuildOrthophotoTiles(
	ctx context.Context,
	enginesDir, activeEngine, srcOrthoTilesDir, dstTif, dstTilesDir string,
	onLog func(string),
) (int, error) {
	engineRoot := engine.DiscoverEngineRoot(enginesDir, activeEngine)
	if engineRoot == "" {
		return 0, errors.New("未检测到可用的便携引擎目录")
	}
	pyExe := filepath.Join(engineRoot, "odx", "venv", "Scripts", "python.exe")
	scriptPath := filepath.Join(engineRoot, "odx", "venv", "Lib", "site-packages", "osgeo_utils", "gdal2tiles.py")
	osgeoDir := filepath.Join(engineRoot, "odx", "venv", "Lib", "site-packages", "osgeo")
	if !isRegularFile(pyExe) || !isRegularFile(scriptPath) {
		return 0, errors.New("未在引擎目录检测到 python.exe 或 gdal2tiles.py")
	}
	_ = os.RemoveAll(dstTilesDir)
	args := []string{
		scriptPath,
		"--xyz",
		"-w", "none",
		"--exclude",
		fmt.Sprintf("--processes=%d", cropWorkerCount()),
	}
	if minZ, maxZ, ok := detectZoomRange(srcOrthoTilesDir); ok {
		args = append(args, "-z", fmt.Sprintf("%d-%d", minZ, maxZ))
	}
	args = append(args, dstTif, dstTilesDir)

	env := append(buildGdalEnv(filepath.Join(osgeoDir, "gdalwarp.exe"), os.Environ()), "PYTHONUTF8=1")
	if err := runGdalCommandStreamWithEnv(ctx, pyExe, args, env, onLog); err != nil {
		return 0, err
	}
	if !hasAnyZoomDir(dstTilesDir) {
		return 0, errors.New("gdal2tiles 未生成有效的 XYZ 瓦片目录")
	}
	_, pngCount := dirSizeAndFiles(dstTilesDir)
	return pngCount, nil
}

func rebuildTerrainTilesIfNeeded(
	ctx context.Context,
	enginesDir, activeEngine, workDir, taskDir, stageDir string,
	onLog func(string),
) ([]string, error) {
	var kinds []terrain.DemKind
	for _, k := range []terrain.DemKind{terrain.KindDTM, terrain.KindDSM} {
		srcLayer := filepath.Join(taskDir, "terrain_tiles", string(k), "layer.json")
		dstTif := filepath.Join(stageDir, "odm_dem", string(k)+".tif")
		if isRegularFile(srcLayer) && isRegularFile(dstTif) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		return nil, nil
	}
	engineRoot := engine.DiscoverEngineRoot(enginesDir, activeEngine)
	if engineRoot == "" {
		return nil, errors.New("未检测到可用的便携引擎目录")
	}

	terrainStage := filepath.Join(stageDir, ".terrain_build_tmp")
	_ = os.RemoveAll(terrainStage)
	demStage := filepath.Join(terrainStage, "odm_dem")
	if err := os.MkdirAll(demStage, 0o755); err != nil {
		return nil, fmt.Errorf("创建临时地形切片目录失败: %w", err)
	}
	defer os.RemoveAll(terrainStage)

	for _, k := range kinds {
		src := filepath.Join(stageDir, "odm_dem", string(k)+".tif")
		dst := filepath.Join(demStage, string(k)+".tif")
		if err := os.Link(src, dst); err != nil {
			if cerr := copyFileAtomic(src, dst); cerr != nil {
				return nil, fmt.Errorf("准备 %s 切片输入失败: %w", strings.ToUpper(string(k)), cerr)
			}
		}
	}

	res, err := terrain.GenerateForTask(ctx, engineRoot, terrainStage, terrain.GenerateOptions{
		WorkDir: workDir,
		Workers: cropWorkerCount(),
		Force:   true,
		Log:     onLog,
	})
	if err != nil {
		return nil, err
	}

	outRoot := filepath.Join(stageDir, "terrain_tiles")
	if err := os.MkdirAll(outRoot, 0o755); err != nil {
		return nil, err
	}
	var notes []string
	for _, k := range kinds {
		srcDir := filepath.Join(terrainStage, "terrain_tiles", string(k))
		dstDir := filepath.Join(outRoot, string(k))
		if !isRegularFile(filepath.Join(srcDir, "layer.json")) {
			continue
		}
		_ = os.RemoveAll(dstDir)
		if err := os.Rename(srcDir, dstDir); err != nil {
			return nil, fmt.Errorf("提交 terrain_tiles/%s 失败: %w", k, err)
		}
		if k == terrain.KindDTM && res.DTM != nil {
			notes = append(notes, fmt.Sprintf("terrain_tiles/dtm 重建完成（%d 块）", res.DTM.TileCount))
		} else if k == terrain.KindDSM && res.DSM != nil {
			notes = append(notes, fmt.Sprintf("terrain_tiles/dsm 重建完成（%d 块）", res.DSM.TileCount))
		}
	}
	return notes, nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}

func dirSizeAndFiles(dir string) (int64, int) {
	var total int64
	var count int
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
			count++
		}
		return nil
	})
	return total, count
}
