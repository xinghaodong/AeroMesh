// 文件说明：AeroMesh 第 3 节「真裁剪导出副本（-cropped）」后端协调器（薄编排层）。
// 核心职责：
// 1. 对外暴露 Wails 绑定方法（PreviewTaskCropExport / ListTaskCropExports / SetTaskActiveCropExport / CancelTaskCropExport / ExportTaskCropped）；
// 2. 严格只读原任务成果目录，在独立同级目录（如 <taskDir>-cropped）的临时目录 .tmp 中构建；
// 3. 按领域委托子模块：几何解析见 crop_geometry.go，历史/去重见 crop_history.go，高斯过滤见 crop_splat.go + internal/splat，
//    GDAL 与正射/地形重切见 crop_gdal.go，倾斜网格见 internal/meshcrop，点云见 internal/pccrop；
// 4. 全程原子替换，失败或取消时自动清理临时目录，绝不留下半成品。

package main

import (
	"aeromesh/internal/meshcrop"
	"aeromesh/internal/pccrop"
	"aeromesh/internal/tasks"
	"aeromesh/internal/updater"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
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

func (a *App) resolveTaskDir(taskID string) (tasks.TaskRecord, string, error) {
	rec, ok := a.tasks.Get(taskID)
	if !ok {
		return tasks.TaskRecord{}, "", errors.New("任务不存在")
	}
	tdir := rec.OutputDir
	if tdir == "" && rec.NodeUUID != "" {
		tdir = filepath.Join(a.snapshotDataDir(), rec.NodeUUID)
	}
	if strings.TrimSpace(tdir) == "" {
		return rec, "", errors.New("任务成果目录不存在")
	}
	if _, err := os.Stat(tdir); err != nil {
		return rec, "", fmt.Errorf("无法访问任务成果目录: %w", err)
	}
	return rec, filepath.Clean(tdir), nil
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
	pathsSnap := a.snapshotPaths()
	meshTools := meshcrop.FindEngineTools(pathsSnap.EnginesDir)
	hasObj2Tiles := meshTools.PythonExe != "" && meshTools.Obj2TilesExe != ""
	sourceLAZ := pccrop.FindSourceLAZ(taskDir)
	hasSourceLAZ := sourceLAZ != ""
	pcTools := pccrop.FindEngineTools(pathsSnap.EnginesDir)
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
		TaskID:             taskID,
		TaskDir:            taskDir,
		HasClip:            true,
		SuggestedOutName:   suggested,
		OutDir:             outDir,
		OutDirExists:       outDirExists,
		KeepCount:          len(keeps),
		CutCount:           len(cuts),
		SpatialBoxCount:    len(spatialBoxes),
		KeepAreaSqM:        keepArea,
		KeepAreaMu:         keepArea / (2000.0 / 3.0),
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
				item.Reason = fmt.Sprintf("仅含 %d 个空间立体盒：立体盒只作用于三维成果（倾斜模型 / 点云 / 高斯），2.5D 栅格不参与裁剪（源文件仍在原任务目录，未复制到导出副本）", len(spatialBoxes))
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

// ListTaskCropExports 扫描任务目录同级下的历史真裁剪副本（<baseName>-cropped / <baseName>-cropped-*），按修改时间倒序返回。
func (a *App) ListTaskCropExports(taskID string) ([]CropExportHistoryEntry, error) {
	rec, taskDir, err := a.resolveTaskDir(taskID)
	if err != nil {
		return nil, err
	}
	return listCropExportsInDir(taskDir, rec.ActiveCropDir)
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
	release := a.beginSharedOp()
	defer release()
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
	if err := a.beginTaskOpLocked(taskID, taskOpCropExport); err != nil {
		a.mu.Unlock()
		return CropExportResult{}, err
	}
	if _, running := a.cropExportCancels[taskID]; running {
		a.mu.Unlock()
		a.endTaskOp(taskID, taskOpCropExport)
		return CropExportResult{}, errors.New("该任务正在导出真裁剪副本")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cropExportCancels[taskID] = cancel
	a.mu.Unlock()
	defer func() {
		cancel()
		a.mu.Lock()
		delete(a.cropExportCancels, taskID)
		if cur, ok := a.taskOps[taskID]; ok && cur == taskOpCropExport {
			delete(a.taskOps, taskID)
		}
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
		gj, gerr := buildMultiPolygonGeoJSON(keeps)
		if gerr != nil {
			return CropExportResult{}, fmt.Errorf("生成保留框 boundary.geojson 失败: %w", gerr)
		}
		keepCutlinePath = filepath.Join(stageDir, "boundary.geojson")
		if werr := os.WriteFile(keepCutlinePath, []byte(gj), 0o644); werr != nil {
			return CropExportResult{}, fmt.Errorf("写入 boundary.geojson 失败: %w", werr)
		}
	}
	var cutsGeoJSONPath string
	if len(cuts) > 0 {
		gj, gerr := buildMultiPolygonGeoJSON(cuts)
		if gerr != nil {
			return CropExportResult{}, fmt.Errorf("生成挖洞框几何文件失败: %w", gerr)
		}
		cutsGeoJSONPath = filepath.Join(stageDir, ".cuts_tmp.geojson")
		if werr := os.WriteFile(cutsGeoJSONPath, []byte(gj), 0o644); werr != nil {
			return CropExportResult{}, fmt.Errorf("写入临时挖洞文件失败: %w", werr)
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
				WorkDir:    workDir,
				EnginesDir: enginesDir,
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
				WorkDir:    workDir,
				EnginesDir: enginesDir,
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
				b1, f1 := dirSizeAndFiles(filepath.Join(stageDir, "odm_georeferencing"))
				b2, f2 := dirSizeAndFiles(filepath.Join(stageDir, "entwine_pointcloud"))
				b3, f3 := dirSizeAndFiles(filepath.Join(stageDir, "3d_tiles", "pointcloud"))
				totalBytes := b1 + b2 + b3
				totalFiles := f1 + f2 + f3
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
