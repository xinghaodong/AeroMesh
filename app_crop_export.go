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
	"aeromesh/internal/meshcrop"
	"aeromesh/internal/pccrop"
	"aeromesh/internal/splat"
	"aeromesh/internal/tasks"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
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
	CanExportAny     bool                   `json:"canExportAny"`
	Items            []CropExportItemStatus `json:"items"`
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

type savedClipFile struct {
	Version                int        `json:"version"`
	UUID                   string     `json:"uuid"`
	ZRangeRelativeToOrigin []float64  `json:"zRangeRelativeToOrigin"`
	OriginLonLatHeight     []float64  `json:"originLonLatHeight"`
	Shapes                 []clipItem `json:"shapes"`
}

type clipItem struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Kind         string      `json:"kind"`
	Mode         string      `json:"mode"` // "keep_inside" | "cut_inside"
	Visible      *bool       `json:"visible"`
	WGS84Polygon [][]float64 `json:"wgs84Polygon"`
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

func (a *App) findGdalTool(exeName string) string {
	a.mu.Lock()
	engDir := a.paths.EnginesDir
	a.mu.Unlock()
	if strings.TrimSpace(engDir) == "" {
		return ""
	}
	if entries, err := os.ReadDir(engDir); err == nil {
		for _, ent := range entries {
			if !ent.IsDir() {
				continue
			}
			c := filepath.Join(engDir, ent.Name(), "odx", "venv", "Lib", "site-packages", "osgeo", exeName)
			if st, serr := os.Stat(c); serr == nil && !st.IsDir() {
				return c
			}
		}
	}
	return ""
}

func (a *App) findGdalWarpExe() string {
	return a.findGdalTool("gdalwarp.exe")
}

func (a *App) findGdalRasterizeExe() string {
	return a.findGdalTool("gdal_rasterize.exe")
}

func activeClipShapes(cf savedClipFile) (keeps []clipItem, cuts []clipItem) {
	for _, sh := range cf.Shapes {
		if sh.Visible != nil && !*sh.Visible {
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
	keeps, cuts := activeClipShapes(cf)
	if len(keeps) == 0 && len(cuts) == 0 {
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
		splatItem.Reason = "基于 splat_source.ply 按多线框 + 高度范围精确过滤并重切 SPZ"
		plan.CanExportAny = true
	}
	plan.Items = append(plan.Items, splatItem)

	// 2. 正射 DOM / DSM / DTM GeoTIFF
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
		plan.CanExportAny = true
	}
	plan.Items = append(plan.Items, pcItem)

	return plan, nil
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

	taskDir := plan.TaskDir
	outDir := plan.OutDir
	if _, serr := os.Stat(outDir); serr == nil {
		return CropExportResult{}, fmt.Errorf("导出目录已存在：%s（请更换名称，避免覆盖）", outDir)
	}

	cf, clipRaw, err := loadSavedClipFile(taskDir)
	if err != nil {
		return CropExportResult{}, err
	}
	keeps, cuts := activeClipShapes(cf)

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

	var exactTotal, exactIdx int
	for _, item := range plan.Items {
		if item.Status == "exact" && selectedSet[item.Key] {
			exactTotal++
		}
	}
	if exactTotal == 0 {
		return CropExportResult{}, errors.New("所选产物均不可执行真裁剪，请重新勾选")
	}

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
			bytes, files, serr := exportCroppedSplat(ctx, taskDir, stageDir, tc.GotilerPath, cf, keeps, cuts)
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
	fmt.Fprintf(&sb, "线框统计：保留框 %d 个，挖洞框 %d 个\n\n", len(keeps), len(cuts))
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

func exportCroppedSplat(
	ctx context.Context,
	taskDir, stageDir, gotilerExe string,
	cf savedClipFile,
	keeps, cuts []clipItem,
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
	if len(regions) == 0 {
		return 0, 0, errors.New("没有可转换的有效裁剪多边形")
	}

	var zRange *[2]float64
	if len(cf.ZRangeRelativeToOrigin) == 2 && len(cf.OriginLonLatHeight) == 3 {
		originAlt := cf.OriginLonLatHeight[2] - lla.Altitude
		zr := [2]float64{originAlt + cf.ZRangeRelativeToOrigin[0], originAlt + cf.ZRangeRelativeToOrigin[1]}
		zRange = &zr
	}

	filteredPLY := filepath.Join(stageDir, ".splat_crop_tmp.ply")
	defer os.Remove(filteredPLY)
	fstats, err := splat.FilterPLYOutliers(srcPLY, filteredPLY, splat.PLYFilterOptions{
		MultiPolygon: &splat.MultiPolygonClip{
			Regions: regions,
			ZRange:  zRange,
		},
	})
	if err != nil {
		return 0, 0, fmt.Errorf("多线框过滤高斯 PLY 失败: %w", err)
	}
	if fstats.Kept == 0 {
		return 0, 0, errors.New("裁剪后剩余 0 个高斯点，请检查裁剪框位置与高度范围")
	}

	outTiles := filepath.Join(stageDir, "splat_tiles")
	if _, err := splat.TileSplats(ctx, splat.GoTilerOptions{
		GotilerExe:   gotilerExe,
		InputPLY:     filteredPLY,
		OutputDir:    outTiles,
		MaxSHDegree:  3,
		InputUpAxis:  "z",
		ReferenceLLA: &lla,
	}); err != nil {
		return 0, 0, fmt.Errorf("gotiler 重切 SPZ 失败: %w", err)
	}

	bytes, files := dirSizeAndFiles(outTiles)
	return bytes, files, nil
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
	cmd := exec.CommandContext(ctx, exe, args...)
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
