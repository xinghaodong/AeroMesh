// 文件说明：ODX 重建进度与阶段状态机（支持普通单块与大场景分块 split-merge 双路径）。
// 核心职责：
// 1. 解析 ODX 标准日志与 127.0.0.1:6367 UDP 进度包，识别当前中文处理阶段；
// 2. 在分块模式下严格隔离父进程与子块进程进度，按子块总数加权映射至整体进度（0-15% 前序对齐 / 15-85% 逐块重建 / 85-99% 合并收尾），
//    避免子块 1 跑到 96%/98% 后把整体进度条彻底锁死；
// 3. 当分块总数不可解析时标记 ProgressIndeterminate=true，禁止伪造整体百分比。

package engine

import (
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// ProgressUpdate describes a structured progress and stage snapshot for a running ODX task.
type ProgressUpdate struct {
	Percent               float64
	Stage                 string
	IsSplit               bool
	SubmodelIndex         int
	SubmodelTotal         int
	SubmodelProgress      float64
	ProgressIndeterminate bool
}

var (
	reSplitCount         = regexp.MustCompile(`(?i)dataset has been split into\s+(\d+)\s+submodels`)
	reProcessingSubmodel = regexp.MustCompile(`(?i)processing\s+(submodel_\d+)`)
	reSubmodelSkip       = regexp.MustCompile(`(?i)submodel\s+\S+\s+does not have an aligned reconstruction.*skipping`)
)

// ProgressTracker tracks stage labels and overall/submodel progress for a single ODX run.
type ProgressTracker struct {
	mu            sync.Mutex
	isSplit       bool
	inSubmodel    bool
	inMerge       bool
	submodelIndex int
	submodelTotal int
	subPct        float64
	overallPct    float64
	stage         string
	indeterminate bool
}

// NewProgressTracker creates a fresh tracker for a single ODX task execution.
func NewProgressTracker() *ProgressTracker {
	return &ProgressTracker{
		stage: "启动重建引擎",
	}
}

// ObserveLog parses an ODX stdout/stderr log line and returns an updated snapshot if progress or stage changed.
func (t *ProgressTracker) ObserveLog(line string) (ProgressUpdate, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return ProgressUpdate{}, false
	}
	lower := strings.ToLower(trimmed)

	t.mu.Lock()
	defer t.mu.Unlock()

	prev := t.snapshotLocked()

	// 1. Detect split-merge lifecycle transitions from odx/stages/splitmerge.py
	if m := reSplitCount.FindStringSubmatch(trimmed); len(m) == 2 {
		if n, err := strconv.Atoi(m[1]); err == nil && n > 0 {
			t.isSplit = true
			t.submodelTotal = n
			t.indeterminate = false
			t.stage = "子块稀疏重建"
			if t.overallPct < 6 {
				t.overallPct = 6
			}
			return t.diffLocked(prev)
		}
	}

	if reSubmodelSkip.MatchString(trimmed) {
		t.isSplit = true
		if t.submodelTotal > 1 {
			t.submodelTotal--
		}
		return t.diffLocked(prev)
	}

	if reProcessingSubmodel.MatchString(trimmed) {
		t.isSplit = true
		t.inSubmodel = true
		t.inMerge = false
		t.submodelIndex++
		t.subPct = 0
		t.stage = "初始化子块重建"
		if t.submodelTotal > 0 {
			if t.submodelIndex > t.submodelTotal {
				t.submodelTotal = t.submodelIndex
			}
			t.indeterminate = false
			t.recomputeSplitSubmodelLocked()
		} else {
			t.indeterminate = true
		}
		return t.diffLocked(prev)
	}

	// Inside a submodel, ODMApp always runs no-op split & merge stages before opensfm.
	// Only treat "No more stages to run" as the end of the current submodel, and only enter
	// parent ODMMergeStage when NOT inside a submodel.
	if t.inSubmodel && strings.Contains(lower, "no more stages to run") {
		t.subPct = 100
		if t.submodelTotal > 0 && !t.indeterminate {
			t.recomputeSplitSubmodelLocked()
		}
		t.inSubmodel = false
		t.stage = "子块重建完成"
		return t.diffLocked(prev)
	}

	if t.isSplit && !t.inSubmodel && strings.Contains(lower, "running merge stage") {
		t.inMerge = true
		t.indeterminate = false
		t.submodelIndex = 0
		t.subPct = 0
		t.stage = "合并分块成果"
		if t.overallPct < 85 {
			t.overallPct = 85
		}
		return t.diffLocked(prev)
	}

	// 2. Phase-specific stage parsing
	switch {
	case t.inMerge:
		if label, pct, ok := matchMergeStage(lower); ok {
			t.stage = label
			if pct > t.overallPct {
				t.overallPct = pct
			}
		}

	case t.inSubmodel:
		if label, pct, ok := matchSubmodelStage(lower); ok {
			t.stage = label
			if pct > t.subPct {
				t.subPct = pct
			}
			if t.submodelTotal > 0 && !t.indeterminate {
				t.recomputeSplitSubmodelLocked()
			}
		}

	case t.isSplit:
		// Pre-submodel phase of split mode: dataset + feature matching + sparse recon + align (0%..15%)
		if label, pct, ok := matchSplitPreStage(lower); ok {
			t.stage = label
			if pct > t.overallPct {
				t.overallPct = pct
			}
		}

	default:
		// Standard non-split pipeline
		if label, pct, ok := matchNormalStage(lower); ok {
			t.stage = label
			if pct > t.overallPct {
				t.overallPct = pct
			}
		}
	}

	return t.diffLocked(prev)
}

// ObserveUDP incorporates a parent-process UDP progress broadcast (PGUP/<pid>/<taskUUID>/<pct>).
func (t *ProgressTracker) ObserveUDP(pct float64) (ProgressUpdate, bool) {
	if math.IsNaN(pct) || math.IsInf(pct, 0) {
		return ProgressUpdate{}, false
	}
	if pct < 0 {
		pct = 0
	} else if pct > 99 {
		// Hold at 99% until ODX exits cleanly and post-merge finishes.
		pct = 99
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	prev := t.snapshotLocked()

	if !t.isSplit {
		if pct > t.overallPct {
			t.overallPct = pct
		}
		return t.diffLocked(prev)
	}

	switch {
	case !t.inSubmodel && !t.inMerge:
		// Parent ODMSplitStage reports 0..55% before submodel toolchain loop -> map linearly to 0..15%.
		mapped := math.Min(pct, 55.0) / 55.0 * 15.0
		if mapped > t.overallPct {
			t.overallPct = mapped
		}
	case t.inSubmodel:
		// Parent stays at 55% during submodel loop; submodel progress is driven by ObserveLog.
		return ProgressUpdate{}, false
	case t.inMerge:
		// Parent ODMMergeStage runs 75..100% -> map to 85..98%.
		if pct >= 75 {
			mapped := 85.0 + (math.Min(pct, 100.0)-75.0)/25.0*13.0
			if mapped > 98 {
				mapped = 98
			}
			if mapped > t.overallPct {
				t.overallPct = mapped
			}
		}
	}

	return t.diffLocked(prev)
}

func (t *ProgressTracker) recomputeSplitSubmodelLocked() {
	if t.submodelTotal <= 0 || t.submodelIndex <= 0 {
		return
	}
	done := float64(t.submodelIndex - 1)
	weighted := 15.0 + 70.0*(done+t.subPct/100.0)/float64(t.submodelTotal)
	if weighted > 85 {
		weighted = 85
	}
	if weighted > t.overallPct {
		t.overallPct = weighted
	}
}

func (t *ProgressTracker) snapshotLocked() ProgressUpdate {
	return ProgressUpdate{
		Percent:               math.Round(t.overallPct*10) / 10,
		Stage:                 t.stage,
		IsSplit:               t.isSplit,
		SubmodelIndex:         t.submodelIndex,
		SubmodelTotal:         t.submodelTotal,
		SubmodelProgress:      math.Round(t.subPct*10) / 10,
		ProgressIndeterminate: t.indeterminate,
	}
}

func (t *ProgressTracker) diffLocked(prev ProgressUpdate) (ProgressUpdate, bool) {
	cur := t.snapshotLocked()
	changed := cur.Percent != prev.Percent ||
		cur.Stage != prev.Stage ||
		cur.IsSplit != prev.IsSplit ||
		cur.SubmodelIndex != prev.SubmodelIndex ||
		cur.SubmodelTotal != prev.SubmodelTotal ||
		cur.SubmodelProgress != prev.SubmodelProgress ||
		cur.ProgressIndeterminate != prev.ProgressIndeterminate
	return cur, changed
}

func matchNormalStage(lower string) (string, float64, bool) {
	switch {
	case strings.Contains(lower, "running dataset stage"):
		return "加载航拍数据集", 3, true
	case strings.Contains(lower, "running split stage"):
		return "检查场景规模与分块策略", 6, true
	case strings.Contains(lower, "running opensfm stage"):
		return "特征提取与空三解算", 15, true
	case strings.Contains(lower, "running openmvs stage"):
		return "稠密点云重建", 35, true
	case strings.Contains(lower, "running odm_filterpoints"):
		return "点云去噪与地面分类", 50, true
	case strings.Contains(lower, "running odm_meshing"):
		return "三维网格构建", 60, true
	case strings.Contains(lower, "running mvs_texturing"):
		return "三维模型纹理贴图", 72, true
	case strings.Contains(lower, "running odm_georeferencing"):
		return "地理配准与坐标转换", 82, true
	case strings.Contains(lower, "running odm_dem"):
		return "生成高程模型 (DSM/DTM)", 88, true
	case strings.Contains(lower, "running odm_orthophoto"):
		return "生成正射影像 (DOM)", 93, true
	case strings.Contains(lower, "generating static tiles for"):
		return "切分正射二维瓦片", 95, true
	case strings.Contains(lower, "running odm_report"):
		return "生成质检报告", 96, true
	case strings.Contains(lower, "running odm_postprocess"):
		return "后处理与 3D Tiles 切片", 98, true
	case strings.Contains(lower, "obj2tiles") || strings.Contains(lower, "building 3d tiles") || strings.Contains(lower, "generating 3d tiles"):
		return "切分 3D Tiles 瓦片", 98.5, true
	default:
		return "", 0, false
	}
}

func matchSplitPreStage(lower string) (string, float64, bool) {
	switch {
	case strings.Contains(lower, "running dataset stage"):
		return "加载航拍数据集", 2, true
	case strings.Contains(lower, "running split stage"):
		return "特征匹配与分块划分", 4, true
	case strings.Contains(lower, "reconstructing ") && strings.Contains(lower, "submodel_"):
		return "子块稀疏重建", 9, true
	case strings.Contains(lower, "aligning") || strings.Contains(lower, "align_reconstructions"):
		return "子块坐标对齐", 13, true
	default:
		return "", 0, false
	}
}

func matchSubmodelStage(lower string) (string, float64, bool) {
	switch {
	case strings.Contains(lower, "running dataset stage"):
		return "加载子块数据", 4, true
	case strings.Contains(lower, "running opensfm stage"):
		return "特征提取与空三解算", 12, true
	case strings.Contains(lower, "running openmvs stage"):
		return "稠密点云重建", 35, true
	case strings.Contains(lower, "running odm_filterpoints"):
		return "点云去噪与地面分类", 48, true
	case strings.Contains(lower, "running odm_meshing"):
		return "三维网格构建", 58, true
	case strings.Contains(lower, "running mvs_texturing"):
		return "三维模型纹理贴图", 70, true
	case strings.Contains(lower, "running odm_georeferencing"):
		return "地理配准与坐标转换", 78, true
	case strings.Contains(lower, "running odm_dem"):
		return "生成高程模型 (DSM/DTM)", 86, true
	case strings.Contains(lower, "running odm_orthophoto"):
		return "生成正射影像 (DOM)", 93, true
	case strings.Contains(lower, "running odm_report"):
		return "生成子块报告", 96, true
	case strings.Contains(lower, "running odm_postprocess"):
		return "子块后处理与 3D Tiles 切片", 98, true
	case strings.Contains(lower, "obj2tiles") || strings.Contains(lower, "building 3d tiles") || strings.Contains(lower, "generating 3d tiles"):
		return "切分子块 3D Tiles", 98, true
	default:
		return "", 0, false
	}
}

func matchMergeStage(lower string) (string, float64, bool) {
	switch {
	case strings.Contains(lower, "entwine"):
		return "构建点云切片 (EPT/3D Tiles)", 87.5, true
	case strings.Contains(lower, "merging point cloud") || strings.Contains(lower, "odm_georeferenced_model.laz"):
		return "合并分块点云", 86, true
	case strings.Contains(lower, "valid orthophotos") || strings.Contains(lower, "merging orthophoto"):
		return "合并正射影像 (DOM)", 89, true
	case strings.Contains(lower, "generating static tiles for"):
		return "切分正射二维瓦片", 92, true
	case strings.Contains(lower, "merging dsms"):
		return "合并数字表面模型 (DSM)", 94, true
	case strings.Contains(lower, "merging dtms"):
		return "合并数字地形模型 (DTM)", 96, true
	case strings.Contains(lower, "shots.geojson") || strings.Contains(lower, "merging cameras"):
		return "合并质检报告与相机参数", 97.5, true
	case strings.Contains(lower, "running odm_postprocess"):
		return "后处理与 3D Tiles 切片", 98, true
	case strings.Contains(lower, "obj2tiles") || strings.Contains(lower, "building 3d tiles") || strings.Contains(lower, "generating 3d tiles"):
		return "切分 3D Tiles 瓦片", 98.5, true
	default:
		return "", 0, false
	}
}

func estimateStageProgress(line string) float64 {
	_, pct, ok := matchNormalStage(strings.ToLower(line))
	if !ok {
		return 0
	}
	return pct
}
