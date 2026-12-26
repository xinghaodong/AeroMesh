// 文件说明：任务成功后中间缓存白名单自动清理器。
// 核心职责：
// 1. 仅在重建成功（且分块 3D Tiles 合并完成后）删除非交付物中间目录（odm_meshing/、odm_texturing/、images/ 副本、submodels/ 等）；
// 2. 对 opensfm/ 仅保留后续高斯泼溅所需的三个轻量元数据文件（reconstruction.json、reference_lla.json、reconstruction.topocentric.json），
//    清理 undistorted/、features/、matches/、tracks.csv 等超大中间产物；若三个文件均不存在则删除空 opensfm/ 目录；
// 3. 严格按白名单保留 3D Tiles、DSM/DTM、正射 DOM、地形切片、报告、点云索引与任务日志，保证后续“生成地形切片”完全可用；
// 4. 失败或取消的任务绝不触发清理，方便用户排查错误与复查现场。

package tasks

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var taskArtifactWhitelist = map[string]struct{}{
	// 交付成果目录
	"3d_tiles":           {},
	"splat_tiles":        {},
	"splat_source.ply":   {},
	"odm_orthophoto":     {},
	"orthophoto_tiles":   {},
	"odm_dem":            {},
	"dsm_tiles":          {},
	"dtm_tiles":          {},
	"terrain_tiles":      {},
	"odm_report":         {},
	"entwine_pointcloud": {},
	"odm_georeferencing": {},
	// 元数据与日志
	"options.json":     {},
	"benchmark.txt":    {},
	"cameras.json":     {},
	"images.json":      {},
	"img_list.txt":     {},
	"log.json":         {},
	"task_output.txt":  {},
	"boundary.geojson": {},
	"clip.json":        {},
}

// opensfmKeepFiles 仅保留高斯泼溅（3DGS）所需的轻量元数据，避免留存数 GB 的 undistorted/ 等缓存。
var opensfmKeepFiles = map[string]struct{}{
	"reconstruction.json":            {},
	"reference_lla.json":             {},
	"reconstruction.topocentric.json": {},
}

// CleanupResult summarizes disk space reclaimed by CleanupIntermediateArtifacts.
type CleanupResult struct {
	RemovedEntries []string
	ReclaimedBytes int64
}

// CleanupOptions 控制中间缓存清理的可选保留策略。
type CleanupOptions struct {
	KeepSourceMesh bool // 为 true 时保留 odm_texturing / odm_25dtexturing，支持事后真裁剪重切 3D Tiles
}

// CleanupIntermediateArtifacts removes non-whitelisted direct entries inside taskDir.
// Call ONLY after a task completes successfully and any submodel 3D Tiles have been merged.
func CleanupIntermediateArtifacts(taskDir string, opts CleanupOptions) (CleanupResult, error) {
	var res CleanupResult
	clean := filepath.Clean(taskDir)
	if clean == "" || clean == "." || clean == string(filepath.Separator) || clean == filepath.VolumeName(clean)+string(filepath.Separator) {
		return res, fmt.Errorf("拒绝清理非法任务目录: %s", taskDir)
	}

	entries, err := os.ReadDir(clean)
	if err != nil {
		return res, err
	}

	var firstErr error
	for _, ent := range entries {
		name := ent.Name()
		lower := strings.ToLower(name)
		if _, keep := taskArtifactWhitelist[lower]; keep {
			continue
		}
		if opts.KeepSourceMesh && (lower == "odm_texturing" || lower == "odm_25dtexturing") {
			continue
		}
		target := filepath.Join(clean, name)
		if ent.IsDir() && lower == "opensfm" {
			subRes, serr := cleanupOpenSfMDir(target)
			if serr != nil && firstErr == nil {
				firstErr = serr
			}
			res.RemovedEntries = append(res.RemovedEntries, subRes.RemovedEntries...)
			res.ReclaimedBytes += subRes.ReclaimedBytes
			continue
		}
		sz := entrySizeBytes(target, ent.IsDir())
		if rerr := os.RemoveAll(target); rerr != nil {
			if firstErr == nil {
				firstErr = rerr
			}
			continue
		}
		res.RemovedEntries = append(res.RemovedEntries, name)
		res.ReclaimedBytes += sz
	}
	return res, firstErr
}

func cleanupOpenSfMDir(opensfmDir string) (CleanupResult, error) {
	var res CleanupResult
	entries, err := os.ReadDir(opensfmDir)
	if err != nil {
		return res, err
	}

	var keptAny bool
	var firstErr error
	var removedNames []string
	var reclaimed int64
	for _, ent := range entries {
		name := ent.Name()
		if !ent.IsDir() {
			if _, keep := opensfmKeepFiles[strings.ToLower(name)]; keep {
				keptAny = true
				continue
			}
		}
		target := filepath.Join(opensfmDir, name)
		sz := entrySizeBytes(target, ent.IsDir())
		if rerr := os.RemoveAll(target); rerr != nil {
			if firstErr == nil {
				firstErr = rerr
			}
			keptAny = true
			continue
		}
		removedNames = append(removedNames, "opensfm/"+name)
		reclaimed += sz
	}

	if !keptAny && firstErr == nil {
		// 未保留任何白名单文件时直接移除空 opensfm/ 目录，避免残留空壳。
		if rerr := os.Remove(opensfmDir); rerr != nil {
			return CleanupResult{RemovedEntries: removedNames, ReclaimedBytes: reclaimed}, rerr
		}
		return CleanupResult{RemovedEntries: []string{"opensfm"}, ReclaimedBytes: reclaimed}, nil
	}
	return CleanupResult{RemovedEntries: removedNames, ReclaimedBytes: reclaimed}, firstErr
}

func entrySizeBytes(path string, isDir bool) int64 {
	if !isDir {
		if info, err := os.Stat(path); err == nil {
			return info.Size()
		}
		return 0
	}
	var total int64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}

func formatBytesGB(b int64) string {
	const mb = 1024 * 1024
	const gb = 1024 * mb
	if b >= gb {
		return fmt.Sprintf("%.2f GB", float64(b)/float64(gb))
	}
	if b >= mb {
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	}
	return fmt.Sprintf("%d KB", (b+1023)/1024)
}
