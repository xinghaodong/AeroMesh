// 文件说明：AeroMesh 桌面端高斯泼溅（3DGS）调度控制器。
// 核心职责：
// 1. 自动探测本机 Brush（优先 brush.exe，兼容 brush_app.exe）与 gotiler.exe 工具路径及 NVIDIA GPU 状态；
// 2. 编排完整链路：OpenSfM reconstruction.json → COLMAP sparse/0（FULL_OPENCV）→ Brush 训练（实时推送日志与支持取消）→ gotiler SPZ 3D Tiles 1.1（精确 ENU→ECEF 配准 + geometricError 兜底）；
// 3. 严格限制仅未分块且具备 opensfm 元数据的任务运行，结束后自动清理临时目录并刷新产物状态。

package main

import (
	"aeromesh/internal/splat"
	"aeromesh/internal/tasks"
	"aeromesh/internal/updater"
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// SplatToolchainStatus 描述本机高斯泼溅工具链与显卡可用性。
type SplatToolchainStatus struct {
	Ready              bool    `json:"ready"`
	Source             string  `json:"source,omitempty"` // "managed" | "local" | ""
	InstallDir         string  `json:"installDir,omitempty"`
	InstalledVersion   string  `json:"installedVersion,omitempty"`
	InstalledSHA256    string  `json:"installedSha256,omitempty"`
	InstalledSizeBytes int64   `json:"installedSizeBytes,omitempty"`
	BrushPath          string  `json:"brushPath,omitempty"`
	GotilerPath        string  `json:"gotilerPath,omitempty"`
	HasGPU             bool    `json:"hasGpu"`
	GPUName            string  `json:"gpuName,omitempty"`
	VRAMGB             float64 `json:"vramGb,omitempty"`
	Message            string  `json:"message,omitempty"`
}

// SplatRunOptions 控制桌面端启动高斯泼溅训练与切片的参数。
type SplatRunOptions struct {
	TotalSteps    int    `json:"totalSteps"`
	MaxResolution int    `json:"maxResolution"`
	SHDegree      int    `json:"shDegree"`
	MaxSplats     int    `json:"maxSplats"`
	FilterPreset  string `json:"filterPreset"`  // "standard" | "tight"
	KeepSourcePLY bool   `json:"keepSourcePly"` // 是否在任务目录保留 splat_source.ply（约 300~500MB，便于后续真裁剪重切）
	Force         bool   `json:"force"`
}

func (a *App) splatInstallDir() string {
	a.mu.Lock()
	engDir := a.paths.EnginesDir
	workDir := a.paths.WorkDir
	a.mu.Unlock()
	if strings.TrimSpace(engDir) != "" {
		return filepath.Join(filepath.Dir(filepath.Clean(engDir)), "splat")
	}
	return filepath.Join(filepath.Dir(filepath.Clean(workDir)), "splat")
}

// GetSplatToolchainStatus 探测本机高斯扩展包（优先托管单版本目录，再回退本机 tools 目录）及 GPU 状态。
func (a *App) GetSplatToolchainStatus() SplatToolchainStatus {
	a.mu.Lock()
	workDir := a.paths.WorkDir
	hw := a.hw
	a.mu.Unlock()
	splatDir := a.splatInstallDir()

	st := SplatToolchainStatus{
		InstallDir: splatDir,
		HasGPU:     hw.HasGPU,
		GPUName:    hw.GPUName,
		VRAMGB:     hw.GPUVRAMGB,
	}

	if info, ok := updater.ReadInstalledSplatPack(splatDir); ok {
		st.Ready = true
		st.Source = "managed"
		st.InstalledVersion = info.Version
		st.InstalledSHA256 = info.SHA256
		st.InstalledSizeBytes = info.SizeBytes
		st.BrushPath = info.BrushPath
		st.GotilerPath = info.GotilerPath
		return st
	}

	brushExe := findSplatBinary(workDir, []string{"brush-main", "brush"}, []string{"brush.exe", "brush_app.exe", "brush"})
	gotilerExe := findSplatBinary(workDir, []string{"gotiler-v3.2.0", "gotiler"}, []string{"gotiler.exe", "gotiler"})
	st.BrushPath = brushExe
	st.GotilerPath = gotilerExe
	switch {
	case brushExe == "" && gotilerExe == "":
		st.Message = "未安装高斯扩展包（可在「引擎中心」在线下载或离线导入 .zip）"
	case brushExe == "":
		st.Message = "未检测到 brush.exe（可在「引擎中心」安装高斯扩展包）"
	case gotilerExe == "":
		st.Message = "未检测到 gotiler.exe（可在「引擎中心」安装高斯扩展包）"
	default:
		st.Ready = true
		st.Source = "local"
	}
	return st
}

// FetchSplatManifest 拉取远端 splat-manifest.json 清单。
func (a *App) FetchSplatManifest(manifestURL string) (updater.SplatManifest, error) {
	url := strings.TrimSpace(manifestURL)
	if url == "" {
		url = updater.DefaultSplatManifestURL
	}
	if url == "" {
		return updater.SplatManifest{}, errors.New("当前为离线版，未配置在线清单地址，请使用离线导入")
	}
	return updater.FetchSplatManifest(context.Background(), url)
}

// StartSplatPackOnlineInstall 异步下载并安装单版本高斯扩展包（支持断点续传与 SHA-256 校验）。
func (a *App) StartSplatPackOnlineInstall(manifestURL string) error {
	release := a.beginSharedOp()
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	url := strings.TrimSpace(manifestURL)
	if url == "" {
		url = updater.DefaultSplatManifestURL
	}
	if url == "" {
		return errors.New("当前为离线版，未配置在线清单地址，请使用离线导入")
	}
	a.mu.Lock()
	if a.splatInstallCancel != nil {
		a.mu.Unlock()
		return errors.New("高斯扩展包正在安装中")
	}
	if len(a.splatCancels) > 0 {
		a.mu.Unlock()
		return errors.New("当前有正在运行的高斯泼溅任务，请先等待完成或取消")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.splatInstallCancel = cancel
	a.mu.Unlock()

	splatDir := a.splatInstallDir()
	downloadsDir := filepath.Join(a.snapshotPaths().WorkDir, "downloads")

	handedOff = true
	go func() {
		defer release()
		defer func() {
			cancel()
			a.mu.Lock()
			a.splatInstallCancel = nil
			a.mu.Unlock()
		}()

		manifest, err := updater.FetchSplatManifest(ctx, url)
		if err != nil {
			a.emitEvent("splat-updater:error", err.Error())
			return
		}
		destZip := filepath.Join(downloadsDir, fmt.Sprintf("aeromesh-splat-%s.zip", sanitizePackName(manifest.Version)))
		err = updater.DownloadWithResume(ctx, manifest.Version, manifest.URLs, destZip, manifest.Size, func(p updater.DownloadProgress) {
			a.emitEvent("splat-updater:progress", p)
		})
		if err != nil {
			if errors.Is(err, context.Canceled) {
				a.emitEvent("splat-updater:error", "已暂停下载（保留断点，可随时续传）")
				return
			}
			a.emitEvent("splat-updater:error", err.Error())
			return
		}

		info, err := updater.InstallSplatPackFromZip(ctx, destZip, splatDir, manifest.Version, manifest.SHA256, func(p updater.DownloadProgress) {
			a.emitEvent("splat-updater:progress", p)
		})
		if err != nil {
			a.emitEvent("splat-updater:error", err.Error())
			return
		}
		_ = os.Remove(destZip)
		a.emitEvent("splat-updater:done", info)
	}()
	return nil
}

// CancelSplatPackInstall 取消正在进行的在线下载/安装（保留断点文件）。
func (a *App) CancelSplatPackInstall() {
	a.mu.Lock()
	fn := a.splatInstallCancel
	a.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// ImportLocalSplatPack 从本地 .zip 离线导入并安装高斯扩展包（适用于无外网服务器）。
func (a *App) ImportLocalSplatPack(zipPath string) error {
	release := a.beginSharedOp()
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	cleanZip := strings.TrimSpace(zipPath)
	if cleanZip == "" {
		return errors.New("请选择高斯扩展包 .zip 文件")
	}
	if _, err := os.Stat(cleanZip); err != nil {
		return fmt.Errorf("压缩包不存在: %w", err)
	}
	a.mu.Lock()
	if a.splatInstallCancel != nil {
		a.mu.Unlock()
		return errors.New("高斯扩展包正在安装中")
	}
	if len(a.splatCancels) > 0 {
		a.mu.Unlock()
		return errors.New("当前有正在运行的高斯泼溅任务，请先等待完成或取消")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.splatInstallCancel = cancel
	a.mu.Unlock()

	splatDir := a.splatInstallDir()
	ver := strings.TrimSuffix(filepath.Base(cleanZip), filepath.Ext(cleanZip))

	handedOff = true
	go func() {
		defer release()
		defer func() {
			cancel()
			a.mu.Lock()
			a.splatInstallCancel = nil
			a.mu.Unlock()
		}()

		info, err := updater.InstallSplatPackFromZip(ctx, cleanZip, splatDir, ver, "", func(p updater.DownloadProgress) {
			a.emitEvent("splat-updater:progress", p)
		})
		if err != nil {
			a.emitEvent("splat-updater:error", err.Error())
			return
		}
		a.emitEvent("splat-updater:done", info)
	}()
	return nil
}

// DeleteSplatPack 删除托管安装目录中的单版本高斯扩展包。
func (a *App) DeleteSplatPack() error {
	a.mu.Lock()
	if a.splatInstallCancel != nil {
		a.mu.Unlock()
		return errors.New("高斯扩展包正在安装中，请稍候")
	}
	if len(a.splatCancels) > 0 {
		a.mu.Unlock()
		return errors.New("当前有正在运行的高斯泼溅任务，无法删除扩展包")
	}
	a.mu.Unlock()
	return updater.RemoveInstalledSplatPack(a.splatInstallDir())
}

func sanitizePackName(v string) string {
	repl := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_")
	return repl.Replace(strings.TrimSpace(v))
}

// CancelTaskSplat 取消正在运行的高斯泼溅生成任务。
func (a *App) CancelTaskSplat(taskID string) {
	a.mu.Lock()
	fn := a.splatCancels[taskID]
	a.mu.Unlock()
	if fn != nil {
		a.tasks.AppendTaskLog(taskID, "[AeroMesh] 正在取消高斯泼溅任务...")
		fn()
		return
	}
	if rec, ok := a.tasks.Get(taskID); ok && rec.SplatRunning {
		a.tasks.SetSplatState(taskID, false, "已取消（复位残留状态）")
		a.tasks.AppendTaskLog(taskID, "[AeroMesh] 未找到活动的高斯进程，已复位残留的运行状态")
	}
}

func isOpenSfMOnlyTask(rec tasks.TaskRecord) bool {
	if rec.CustomOptions == nil {
		return false
	}
	raw, ok := rec.CustomOptions["end-with"]
	if !ok || raw == nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw)), "opensfm")
}

// maybeAutoStartSplat 在「仅跑空三 (end-with=opensfm)」任务刚完成时自动衔接启动高斯泼溅生成。
func (a *App) maybeAutoStartSplat(rec tasks.TaskRecord) {
	if rec.Status != tasks.StateCompleted || !isOpenSfMOnlyTask(rec) {
		return
	}
	if rec.IsSplit || !rec.HasOpenSfM || rec.HasSplat || rec.SplatRunning {
		return
	}
	tc := a.GetSplatToolchainStatus()
	if !tc.Ready {
		a.tasks.AppendTaskLog(rec.ID, "[AeroMesh] 空三已完成，但未检测到高斯扩展包，安装后可手动点击「生成高斯泼溅」")
		return
	}
	opts := SplatRunOptions{
		TotalSteps:    5000,
		MaxResolution: 1280,
		SHDegree:      0,
	}
	if tc.HasGPU {
		opts.TotalSteps = 10000
		opts.MaxResolution = 1600
		opts.SHDegree = 3
	}
	a.tasks.AppendTaskLog(rec.ID, "[AeroMesh] 检测到「仅跑空三」模式已完成，正在自动衔接生成高斯泼溅...")
	if err := a.GenerateTaskSplat(rec.ID, opts); err != nil {
		a.tasks.AppendTaskLog(rec.ID, fmt.Sprintf("[AeroMesh] 未自动启动高斯泼溅：%v（可稍后手动点击「生成高斯泼溅」）", err))
	}
}

// GenerateTaskSplat 异步基于任务已保留的 opensfm 元数据与原始照片生成 3D Tiles 1.1 高斯泼溅瓦片。
func (a *App) GenerateTaskSplat(taskID string, opts SplatRunOptions) error {
	release := a.beginSharedOp()
	defer release()
	rec, ok := a.tasks.Get(taskID)
	if !ok {
		return errors.New("任务不存在")
	}
	if rec.IsSplit {
		return errors.New("当前一期仅支持未分块任务生成高斯泼溅")
	}
	if !rec.HasOpenSfM {
		return errors.New("缺少 opensfm/reconstruction.json 或 reference_lla.json，请先完成空三或完整建模")
	}
	if strings.TrimSpace(rec.PhotoDir) == "" {
		return errors.New("任务未记录原始照片目录 (photoDir)")
	}
	if a.tasks.HasRunningTask() {
		return errors.New("当前有建模任务正在运行，请等待完成后再生成高斯泼溅，避免争抢资源")
	}

	tc := a.GetSplatToolchainStatus()
	if !tc.Ready {
		return errors.New(tc.Message)
	}

	taskDir := rec.OutputDir
	if taskDir == "" && rec.NodeUUID != "" {
		taskDir = filepath.Join(a.snapshotDataDir(), rec.NodeUUID)
	}
	if taskDir == "" {
		return errors.New("任务成果目录不存在")
	}

	totalSteps := opts.TotalSteps
	if totalSteps <= 0 {
		totalSteps = 10000
	}
	maxRes := opts.MaxResolution
	if maxRes <= 0 {
		maxRes = 1600
	}
	shDegree := opts.SHDegree
	if shDegree < 0 || shDegree > 3 {
		shDegree = 3
	}
	maxSplats := opts.MaxSplats
	if maxSplats <= 0 {
		if tc.HasGPU {
			maxSplats = 2000000
		} else {
			maxSplats = 800000
		}
	}

	filterPreset := strings.ToLower(strings.TrimSpace(opts.FilterPreset))
	if filterPreset != splat.FilterPresetTight {
		filterPreset = splat.FilterPresetStandard
	}

	a.mu.Lock()
	if err := a.beginTaskOpLocked(taskID, taskOpSplat); err != nil {
		a.mu.Unlock()
		return err
	}
	if _, running := a.splatCancels[taskID]; running {
		delete(a.taskOps, taskID)
		a.mu.Unlock()
		return errors.New("该任务正在生成高斯泼溅")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.splatCancels[taskID] = cancel
	a.mu.Unlock()

	a.tasks.SetSplatState(taskID, true, "")
	if !tc.HasGPU {
		a.tasks.AppendTaskLog(taskID, "[AeroMesh] 提示：未检测到 NVIDIA 独显，将通过 Vulkan/核显运行（耗时较长，建议小场景预览）")
	}
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 开始生成高斯泼溅（steps=%d, maxRes=%d, maxSplats=%d, sh=%d, filter=%s, keepSourcePly=%v，仅供可视化展示、不可量测）", totalSteps, maxRes, maxSplats, shDegree, filterPreset, opts.KeepSourcePLY))

	go func() {
		defer func() {
			cancel()
			a.mu.Lock()
			delete(a.splatCancels, taskID)
			if cur, ok := a.taskOps[taskID]; ok && cur == taskOpSplat {
				delete(a.taskOps, taskID)
			}
			a.mu.Unlock()
		}()

		err := a.runSplatPipeline(ctx, taskID, taskDir, rec.PhotoDir, tc, totalSteps, maxRes, shDegree, maxSplats, filterPreset, opts.KeepSourcePLY)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				a.tasks.AppendTaskLog(taskID, "[AeroMesh] 高斯泼溅任务已取消。")
				a.tasks.SetSplatState(taskID, false, "已取消")
				return
			}
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 高斯泼溅生成失败: %v", err))
			a.tasks.SetSplatState(taskID, false, err.Error())
			return
		}
		a.tasks.AppendTaskLog(taskID, "[AeroMesh] 高斯泼溅 3D Tiles 1.1 生成完成！可点击「浏览器三维预览」查看。")
		a.tasks.SetSplatState(taskID, false, "")
	}()
	return nil
}

func (a *App) runSplatPipeline(
	ctx context.Context,
	taskID, taskDir, photoDir string,
	tc SplatToolchainStatus,
	totalSteps, maxRes, shDegree, maxSplats int,
	filterPreset string,
	keepSourcePLY bool,
) error {
	recPath := filepath.Join(taskDir, "opensfm", "reconstruction.json")
	llaPath := filepath.Join(taskDir, "opensfm", "reference_lla.json")
	lla, err := splat.LoadReferenceLLA(llaPath)
	if err != nil {
		return fmt.Errorf("读取 reference_lla.json 失败: %w", err)
	}

	workRoot := filepath.Join(taskDir, ".splat_work")
	_ = os.RemoveAll(workRoot)
	defer os.RemoveAll(workRoot)

	datasetDir := filepath.Join(workRoot, "dataset")
	sparseDir := filepath.Join(datasetDir, "sparse", "0")
	imagesDir := filepath.Join(datasetDir, "images")
	exportDir := filepath.Join(workRoot, "export")
	stageTilesDir := filepath.Join(workRoot, "splat_tiles")
	finalTilesDir := filepath.Join(taskDir, "splat_tiles")

	// 1. 转换 reconstruction.json → COLMAP sparse/0/*.txt
	a.tasks.AppendTaskLog(taskID, "[AeroMesh] [1/3] 正在转换 OpenSfM 空三结果为 COLMAP 格式（保留 FULL_OPENCV 畸变）...")
	recs, err := splat.LoadReconstructions(recPath)
	if err != nil {
		return err
	}
	idx, rec, err := splat.SelectLargestReconstruction(recs)
	if err != nil {
		return err
	}
	if err := stageSplatImages(ctx, rec, photoDir, imagesDir); err != nil {
		return fmt.Errorf("准备原始照片失败: %w", err)
	}
	stats, err := splat.WriteColmapText(rec, sparseDir, splat.ConvertOptions{})
	if err != nil {
		return fmt.Errorf("导出 COLMAP 文件失败: %w", err)
	}
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 已转换分量 #%d：%d 张影像，%d 个稀疏点，模型=%v", idx, stats.ImageCount, stats.PointCount, stats.CameraModels))

	// 2. 启动 Brush 训练并实时回传日志
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] [2/3] 正在调用 Brush 训练（%s）...", filepath.Base(tc.BrushPath)))
	cmd, err := splat.BuildBrushCommand(ctx, splat.BrushOptions{
		BrushExe:      tc.BrushPath,
		DatasetDir:    datasetDir,
		ExportDir:     exportDir,
		WorkDir:       workRoot,
		TotalSteps:    totalSteps,
		MaxSplats:     maxSplats,
		ExportEvery:   totalSteps,
		MaxResolution: maxRes,
		SHDegree:      shDegree,
	})
	if err != nil {
		return err
	}
	hideSplatSubprocess(cmd)

	if err := runCmdStreamLogs(cmd, func(line string) {
		a.tasks.AppendTaskLog(taskID, "[Brush] "+line)
	}); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("Brush 训练失败: %w", err)
	}

	plyPath, err := findLatestExportPLY(exportDir)
	if err != nil {
		return err
	}

	tileInputPLY := plyPath
	if sceneBounds, ok := splat.ComputeReconstructionBounds(rec); ok {
		filterOpts, filterNote, oerr := splat.ResolveSplatClipOptions(plyPath, sceneBounds, filterPreset)
		if oerr != nil {
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 警告：计算裁剪参数失败（回退 standard）：%v", oerr))
			filterOpts = splat.BuildSplatClipOptions(sceneBounds)
			filterNote = splat.FilterPresetStandard
		}
		filteredPLY := filepath.Join(exportDir, "filtered.ply")
		fstats, ferr := splat.FilterPLYOutliers(plyPath, filteredPLY, filterOpts)
		if ferr != nil {
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 警告：飞点裁剪失败，回退原始 PLY：%v", ferr))
		} else if fstats.Kept == 0 {
			a.tasks.AppendTaskLog(taskID, "[AeroMesh] 警告：飞点裁剪后剩余 0 个高斯，回退原始 PLY")
		} else {
			dropped := fstats.Total - fstats.Kept
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] [%s] 已裁剪飞点/雾块高斯 %d 个（保留 %d / %d；越界=%d 透明=%d 超大=%d 无效=%d）",
				filterNote, dropped, fstats.Kept, fstats.Total, fstats.DroppedOutside, fstats.DroppedOpacity, fstats.DroppedScale, fstats.DroppedInvalid))
			tileInputPLY = filteredPLY
		}
	}

	if keepSourcePLY {
		dstSource := filepath.Join(taskDir, "splat_source.ply")
		if cerr := copyFileAtomic(tileInputPLY, dstSource); cerr != nil {
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 警告：保留高斯源 PLY 失败：%v", cerr))
		} else if info, serr := os.Stat(dstSource); serr == nil {
			label := "高斯源 PLY"
			if tileInputPLY != plyPath {
				label = "去噪后的高斯源 PLY"
			}
			a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 已保留%s：splat_source.ply（%.1f MB，便于后续按画框真裁剪重切）", label, float64(info.Size())/(1024*1024)))
		}
	}

	// 3. 调用 gotiler 切片 + 精确 ENU→ECEF 配准 + geometricError 兜底
	a.tasks.AppendTaskLog(taskID, "[AeroMesh] [3/3] 正在调用 gotiler 生成 SPZ 压缩 3D Tiles 1.1 并回写地理配准...")
	bbox, err := splat.TileSplats(ctx, splat.GoTilerOptions{
		GotilerExe:   tc.GotilerPath,
		InputPLY:     tileInputPLY,
		OutputDir:    stageTilesDir,
		MaxSHDegree:  shDegree,
		InputUpAxis:  "z",
		ReferenceLLA: &lla,
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return err
	}
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 瓦片转换完成：%d 个高斯，锚点 lat=%.6f lon=%.6f alt=%.1f", bbox.Count, lla.Latitude, lla.Longitude, lla.Altitude))

	// 原子替换最终 splat_tiles 目录
	backupDir := filepath.Join(taskDir, ".splat_tiles_old")
	_ = os.RemoveAll(backupDir)
	if _, serr := os.Stat(finalTilesDir); serr == nil {
		if err := os.Rename(finalTilesDir, backupDir); err != nil {
			return fmt.Errorf("备份旧 splat_tiles 失败: %w", err)
		}
	}
	if err := os.Rename(stageTilesDir, finalTilesDir); err != nil {
		_ = os.Rename(backupDir, finalTilesDir)
		return fmt.Errorf("写入最终 splat_tiles 失败: %w", err)
	}
	_ = os.RemoveAll(backupDir)
	return nil
}

func stageSplatImages(ctx context.Context, rec splat.Reconstruction, photoDir, imagesDir string) error {
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		return err
	}
	index := make(map[string]string, len(rec.Shots))
	err := filepath.WalkDir(photoDir, func(path string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		lower := strings.ToLower(d.Name())
		if _, exists := index[lower]; !exists {
			index[lower] = path
		}
		return nil
	})
	if err != nil {
		return err
	}

	keys := make([]string, 0, len(rec.Shots))
	for k := range rec.Shots {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var missing []string
	for _, shotName := range keys {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		base := filepath.Base(filepath.FromSlash(shotName))
		if base == "" || base == "." || base == ".." || strings.ContainsAny(base, ":/\\") {
			return fmt.Errorf("reconstruction.json 中存在非法影像文件名: %q", shotName)
		}
		src, ok := index[strings.ToLower(base)]
		if !ok {
			missing = append(missing, shotName)
			continue
		}
		dst := filepath.Join(imagesDir, base)
		if _, serr := os.Stat(dst); serr == nil {
			return fmt.Errorf("目标照片文件已存在，拒绝覆盖: %s", base)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.Link(src, dst); err != nil {
			if cerr := copyFileSimple(src, dst); cerr != nil {
				return fmt.Errorf("导入照片 %s 失败: %w", shotName, cerr)
			}
		}
	}
	if len(missing) > 0 {
		sample := missing
		if len(sample) > 3 {
			sample = sample[:3]
		}
		return fmt.Errorf("原始照片目录中缺少 %d 张已注册影像（如 %s）", len(missing), strings.Join(sample, ", "))
	}
	return nil
}

func copyFileSimple(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func runCmdStreamLogs(cmd *exec.Cmd, onLine func(string)) error {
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

	var wg sync.WaitGroup
	scan := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			ln := strings.TrimSpace(sc.Text())
			if ln != "" && onLine != nil {
				onLine(ln)
			}
		}
	}
	wg.Add(2)
	go scan(stdout)
	go scan(stderr)
	wg.Wait()
	return cmd.Wait()
}

var exportPLYPattern = regexp.MustCompile(`(\d+)\.ply$`)

func findLatestExportPLY(exportDir string) (string, error) {
	entries, err := os.ReadDir(exportDir)
	if err != nil {
		return "", fmt.Errorf("读取 Brush 导出目录失败: %w", err)
	}
	type candidate struct {
		path string
		iter int
	}
	var cands []candidate
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".ply") {
			continue
		}
		iter := -1
		if m := exportPLYPattern.FindStringSubmatch(e.Name()); len(m) == 2 {
			if n, err := strconv.Atoi(m[1]); err == nil {
				iter = n
			}
		}
		cands = append(cands, candidate{path: filepath.Join(exportDir, e.Name()), iter: iter})
	}
	if len(cands) == 0 {
		return "", errors.New("Brush 运行结束但未导出任何 .ply 文件")
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].iter != cands[j].iter {
			return cands[i].iter > cands[j].iter
		}
		return cands[i].path > cands[j].path
	})
	return cands[0].path, nil
}

func findSplatBinary(workDir string, subdirs, exeNames []string) string {
	var roots []string
	if strings.TrimSpace(workDir) != "" {
		roots = append(roots, filepath.Join(workDir, "tools"), filepath.Join(filepath.Dir(workDir), "tools"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		roots = append(roots, filepath.Join(filepath.Dir(exe), "tools"))
	}
	roots = append(roots, `D:\AeroMesh\tools`)

	for _, root := range roots {
		for _, sub := range subdirs {
			for _, name := range exeNames {
				cand := filepath.Join(root, sub, name)
				if info, err := os.Stat(cand); err == nil && !info.IsDir() {
					return cand
				}
			}
		}
		for _, name := range exeNames {
			cand := filepath.Join(root, name)
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	for _, name := range exeNames {
		if p, err := exec.LookPath(name); err == nil && p != "" {
			return p
		}
	}
	return ""
}
