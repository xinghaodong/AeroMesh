// 文件说明：GDAL 工具探测、环境变量注入、GeoTIFF 裁剪（gdalwarp/gdal_rasterize）以及正射/地形瓦片重建。

package main

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/terrain"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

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
	// 已知限制（2B1 暂缓，见 docs/security-hardening.md）：Windows 下 CommandContext 仅终止直接子进程，
	// 其派生的孙进程可能残留并继续占用 CPU / 写入临时目录，后续统一迁移到 internal/proc 进程树托管。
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
