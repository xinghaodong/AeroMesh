// 文件说明：任务成功后中间缓存白名单自动清理器。
// 核心职责：
// 1. 仅在重建成功（且分块 3D Tiles 合并完成后）删除非交付物中间目录（opensfm/、odm_meshing/、odm_texturing/、images/ 副本、submodels/ 等）；
// 2. 严格按白名单保留 3D Tiles、DSM/DTM、正射 DOM、地形切片、报告、点云索引与任务日志，保证后续“生成地形切片”完全可用；
// 3. 失败或取消的任务绝不触发清理，方便用户排查错误与复查现场。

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
	"options.json":    {},
	"benchmark.txt":   {},
	"cameras.json":    {},
	"images.json":     {},
	"img_list.txt":    {},
	"log.json":        {},
	"task_output.txt": {},
}

// CleanupResult summarizes disk space reclaimed by CleanupIntermediateArtifacts.
type CleanupResult struct {
	RemovedEntries []string
	ReclaimedBytes int64
}

// CleanupIntermediateArtifacts removes non-whitelisted direct entries inside taskDir.
// Call ONLY after a task completes successfully and any submodel 3D Tiles have been merged.
func CleanupIntermediateArtifacts(taskDir string) (CleanupResult, error) {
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
		if _, keep := taskArtifactWhitelist[strings.ToLower(name)]; keep {
			continue
		}
		target := filepath.Join(clean, name)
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
