// 文件说明：OpenMVS 稠密点云重建阶段轻量目录轮询器。
// 核心职责：
// 1. 在不修改主阶段标题「稠密点云重建」的前提下，每 5 秒只读扫描 depthmaps/ 与 openmvs/ 目录；
// 2. 自动识别第 1 轮深度图估算（*.dmap）、第 1/2 轮几何一致性优化（*.geo.dmap 归零重算）以及点云融合/过滤阶段；
// 3. 兼容普通单块与 split-merge 分块子模型目录，几乎零 CPU 与 I/O 开销。

package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type depthmapProbe struct {
	taskDir       string
	fallbackTotal int

	lastSubDir  string
	cachedTotal int
	prevGeo     int
	geoPass     int
	seenGeoHigh bool
}

func newDepthmapProbe(taskDir string, fallbackTotal int) *depthmapProbe {
	return &depthmapProbe{
		taskDir:       taskDir,
		fallbackTotal: fallbackTotal,
	}
}

func (p *depthmapProbe) resetSubState() {
	p.cachedTotal = 0
	p.prevGeo = 0
	p.geoPass = 0
	p.seenGeoHigh = false
}

// Poll inspects OpenMVS intermediate files and returns a concise human-readable sub-stage label.
// Returns "" when dense depthmap estimation has not started yet.
func (p *depthmapProbe) Poll(isSplit bool, submodelIndex int) string {
	baseDir := p.taskDir
	if isSplit && submodelIndex > 0 {
		subDir := filepath.Join(p.taskDir, "submodels", fmt.Sprintf("submodel_%04d", submodelIndex-1))
		if isDir(subDir) {
			baseDir = subDir
		}
	}
	if baseDir != p.lastSubDir {
		p.lastSubDir = baseDir
		p.resetSubState()
	}

	openmvsDir := filepath.Join(baseDir, "opensfm", "undistorted", "openmvs")
	if !isDir(openmvsDir) {
		return ""
	}

	// Fast path: check output markers first
	if isFile(filepath.Join(openmvsDir, "scene_dense_dense_filtered.ply")) {
		return "点云过滤完成，准备生成网格"
	}
	if isFile(filepath.Join(openmvsDir, "scene_dense.ply")) {
		return "点云融合完成，正在过滤噪点"
	}

	dmDir := filepath.Join(openmvsDir, "depthmaps")
	entries, err := os.ReadDir(dmDir)
	if err != nil {
		return ""
	}

	plain := 0
	geo := 0
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		name := strings.ToLower(ent.Name())
		if !strings.HasSuffix(name, ".dmap") {
			continue
		}
		if strings.HasSuffix(name, ".geo.dmap") {
			geo++
		} else {
			plain++
		}
	}
	if plain == 0 && geo == 0 {
		return ""
	}

	total := p.resolveTotal(baseDir)
	if total < plain {
		total = plain
	}

	// Detect transition into a new geometric consistency iteration (OpenMVS clears *.geo.dmap between passes).
	if geo > 0 {
		if p.geoPass == 0 {
			p.geoPass = 1
		} else if total > 0 && p.prevGeo >= maxInt(10, total/2) && geo < p.prevGeo/2 {
			p.geoPass++
		}
		if total > 0 && geo >= maxInt(10, total/2) {
			p.seenGeoHigh = true
		}
		p.prevGeo = geo
		if total > 0 {
			return fmt.Sprintf("深度图 1/2: %d/%d · 几何优化第 %d 轮: %d/%d", plain, total, p.geoPass, geo, total)
		}
		return fmt.Sprintf("深度图已估算 %d 张 · 几何优化第 %d 轮: %d 张", plain, p.geoPass, geo)
	}

	// All geo.dmap were cleared after reaching high water mark -> OpenMVS is fusing the point cloud.
	if p.seenGeoHigh {
		p.prevGeo = 0
		return "几何优化完成，正在融合稠密点云"
	}

	p.prevGeo = 0
	if total > 0 {
		return fmt.Sprintf("深度图估算 1/2: %d/%d", plain, total)
	}
	return fmt.Sprintf("深度图估算中: %d 张", plain)
}

func (p *depthmapProbe) resolveTotal(baseDir string) int {
	if p.cachedTotal > 0 {
		return p.cachedTotal
	}
	imgDir := filepath.Join(baseDir, "opensfm", "undistorted", "images")
	if entries, err := os.ReadDir(imgDir); err == nil {
		count := 0
		for _, ent := range entries {
			if !ent.IsDir() {
				count++
			}
		}
		if count > 0 {
			p.cachedTotal = count
			return count
		}
	}
	if baseDir == p.taskDir && p.fallbackTotal > 0 {
		p.cachedTotal = p.fallbackTotal
		return p.cachedTotal
	}
	return 0
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
