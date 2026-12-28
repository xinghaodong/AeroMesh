// Package estimator provides pure-function modeling time, RAM, VRAM, and disk output
// estimation for AeroMesh reconstruction jobs, with optional calibration from local task history.
package estimator

import (
	"aeromesh/internal/config"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// ModelVersion identifies the calibrated coefficient table revision.
const ModelVersion = "2026.12-v5"

// keepSourceMeshOptionKey matches tasks.KeepSourceMeshOptionKey without introducing a package cycle.
const keepSourceMeshOptionKey = "aeromesh-keep-source-mesh"

// Input describes a candidate reconstruction task before submission.
type Input struct {
	PhotoCount    int            `json:"photoCount"`
	Preset        string         `json:"preset"`
	CustomOptions map[string]any `json:"customOptions,omitempty"`
	ParallelTasks int            `json:"parallelTasks,omitempty"`
}

// HistorySample captures a completed local task with valid running duration for calibration.
type HistorySample struct {
	PhotoCount    int
	Preset        string
	CustomOptions map[string]any
	ActualMinutes float64
}

// TaskEstimate is the structured resource & duration forecast shown in the new-task drawer.
type TaskEstimate struct {
	ModelVersion      string   `json:"modelVersion"`
	PhotoCount        int      `json:"photoCount"`
	MinMinutes        int      `json:"minMinutes"`
	MaxMinutes        int      `json:"maxMinutes"`
	DurationText      string   `json:"durationText"`
	RamPeakMinGB      float64  `json:"ramPeakMinGb"`
	RamPeakMaxGB      float64  `json:"ramPeakMaxGb"`
	HostRamGB         float64  `json:"hostRamGb"`
	HostCommitLimitGB float64  `json:"hostCommitLimitGb,omitempty"`
	HostPageFileGB    float64  `json:"hostPageFileGb,omitempty"`
	HostCommitAvailGB float64  `json:"hostCommitAvailGb,omitempty"`
	ParallelTasks     int      `json:"parallelTasks,omitempty"`
	HostGPU           string   `json:"hostGpu,omitempty"`
	HostVRAMGB        float64  `json:"hostVramGb,omitempty"`
	RamRisk           string   `json:"ramRisk"` // "safe" | "warn" | "danger"
	RamRiskLabel      string   `json:"ramRiskLabel"`
	VramAdvice        string   `json:"vramAdvice"`
	DiskMinGB         float64  `json:"diskMinGb"`
	DiskMaxGB         float64  `json:"diskMaxGb"`
	PeakDiskMinGB     float64  `json:"peakDiskMinGb"`
	PeakDiskMaxGB     float64  `json:"peakDiskMaxGb"`
	ExpectedOutputs   []string `json:"expectedOutputs"`
	SplitActive            bool     `json:"splitActive"`
	EstimatedSubmodel      int      `json:"estimatedSubmodels"`
	RecommendSplit         bool     `json:"recommendSplit"`
	RecommendedSplit       int      `json:"recommendedSplit,omitempty"`
	SafeChunkSize          int      `json:"safeChunkSize,omitempty"`
	RecommendedSplitReason string   `json:"recommendedSplitReason,omitempty"`
	CalibratedSamples      int      `json:"calibratedSamples"`
	CalibrationFactor      float64  `json:"calibrationFactor"`
	Advice                 string   `json:"advice,omitempty"`
}

type resolvedParams struct {
	preset          string
	pcQuality       string
	featureQuality  string
	meshOctreeDepth int
	meshSize        int
	tilesMaxTex     int
	tilesLeaf       float64
	tilesMaxFinest  int
	orthoResCm      float64
	demResCm        float64
	splitEnabled    bool
	splitThreshold  int
	splitOverlap    int
	hasOrthoAndDem  bool
	skip3DModel     bool
	keepSourceMesh  bool
}

func resolveParams(in Input) resolvedParams {
	p := strings.ToLower(strings.TrimSpace(in.Preset))
	if p != "fast" && p != "standard" && p != "fine" {
		p = "standard"
	}

	res := resolvedParams{preset: p}
	switch p {
	case "fast":
		res.featureQuality = "low"
		res.pcQuality = "lowest"
		res.meshOctreeDepth = 9
		res.meshSize = 150000
		res.tilesMaxTex = 1024
		res.tilesLeaf = 64
		res.tilesMaxFinest = 6
		res.orthoResCm = 5
		res.demResCm = 5
		res.hasOrthoAndDem = false
	case "fine":
		res.featureQuality = "high"
		res.pcQuality = "medium"
		res.meshOctreeDepth = 11
		res.meshSize = 500000
		res.tilesMaxTex = 2048
		res.tilesLeaf = 16
		res.tilesMaxFinest = 8
		res.orthoResCm = 5
		res.demResCm = 5
		res.hasOrthoAndDem = true
	default:
		res.featureQuality = "medium"
		res.pcQuality = "low"
		res.meshOctreeDepth = 10
		res.meshSize = 300000
		res.tilesMaxTex = 2048
		res.tilesLeaf = 32
		res.tilesMaxFinest = 8
		res.orthoResCm = 5
		res.demResCm = 5
		res.hasOrthoAndDem = true
	}

	opts := in.CustomOptions
	if opts == nil {
		return res
	}

	if v := optString(opts, "pc-quality"); v != "" {
		res.pcQuality = strings.ToLower(v)
	}
	if v := optString(opts, "feature-quality"); v != "" {
		res.featureQuality = strings.ToLower(v)
	}
	if v, ok := optInt(opts, "mesh-octree-depth"); ok && v >= 6 && v <= 14 {
		res.meshOctreeDepth = v
	}
	if v, ok := optInt(opts, "mesh-size"); ok && v >= 10000 {
		res.meshSize = v
	}
	if v, ok := optInt(opts, "3d-tiles-max-texture-size"); ok && v >= 256 {
		res.tilesMaxTex = v
	}
	if v, ok := optFloat(opts, "3d-tiles-leaf"); ok && v >= 2 {
		res.tilesLeaf = v
	}
	if v, ok := optInt(opts, "3d-tiles-max-finest"); ok && v >= 1 && v <= 16 {
		res.tilesMaxFinest = v
	}
	if v, ok := optFloat(opts, "orthophoto-resolution"); ok && v >= 0.5 {
		res.orthoResCm = v
	}
	if v, ok := optFloat(opts, "dem-resolution"); ok && v >= 0.5 {
		res.demResCm = v
	}
	if v, ok := optInt(opts, "split"); ok && v > 0 && v < 999999 {
		res.splitEnabled = true
		res.splitThreshold = v
	}
	if v, ok := optInt(opts, "split-overlap"); ok && v > 0 {
		res.splitOverlap = v
	}
	if optBool(opts, "dsm") || optBool(opts, "dtm") || optHas(opts, "orthophoto-resolution") || optHas(opts, "dem-resolution") {
		res.hasOrthoAndDem = true
	}
	if optBool(opts, "skip-orthophoto") && !optBool(opts, "dsm") && !optBool(opts, "dtm") && p == "fast" {
		res.hasOrthoAndDem = false
	}
	res.skip3DModel = optBool(opts, "skip-3dmodel")
	res.keepSourceMesh = optBool(opts, keepSourceMeshOptionKey)

	return res
}

func pcQualityFactors(q string) (timeMul, ramMul, diskMul float64) {
	switch q {
	case "lowest":
		// Keep lowest fast for GPU hosts (320px depthmaps); CPU-only 2-pass penalty is applied in baseEstimate.
		return 0.50, 0.52, 0.55
	case "low":
		return 1.00, 1.00, 1.00
	case "medium":
		return 1.80, 1.22, 1.55
	case "high":
		return 3.00, 1.65, 2.30
	case "ultra":
		return 4.80, 2.25, 3.40
	default:
		return 1.00, 1.00, 1.00
	}
}

func featureQualityFactors(q string) (timeMul, ramMul float64) {
	switch q {
	case "lowest":
		return 0.55, 0.85
	case "low":
		return 0.72, 0.94
	case "medium":
		return 1.00, 1.00
	case "high":
		return 1.35, 1.12
	case "ultra":
		return 1.80, 1.28
	default:
		return 1.00, 1.00
	}
}

func estimateStageRAM(photos float64, rp resolvedParams, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul float64, submodel bool) float64 {
	sfmRAM := 2.2 + 7.2*math.Pow(photos/463.0, 0.95)*featRAM
	mvsBase, mvsScale, mvsExp := 2.8, 24.5, 0.92
	if submodel {
		mvsBase, mvsScale, mvsExp = 2.4, 14.5, 0.90
	}
	mvsRAM := (mvsBase + mvsScale*math.Pow(photos/463.0, mvsExp)) * pcRAM * octreeRAM * meshRAMFactor
	texreconRAM := (2.0 + 25.0*math.Pow(photos/974.0, 1.05)*math.Pow(float64(rp.meshSize)/150000.0, 0.12)) * texRAMMul
	// Keep 3D Tiles and ortho/DEM multipliers scoped to their own stages so they cannot inflate upstream MVS RAM.
	tilesRAM := (1.5 + 4.5*math.Pow(photos/463.0, 0.85)) * tilesRAMMul
	peak := math.Max(math.Max(sfmRAM, mvsRAM), math.Max(texreconRAM, tilesRAM))
	if rp.hasOrthoAndDem {
		orthoRAM := (1.5 + 6.0*math.Pow(photos/463.0, 0.85)) * orthoRAMMul
		peak = math.Max(peak, orthoRAM)
	}
	return peak
}

func estimateSubmodelRAM(subPhotos float64, rp resolvedParams, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul float64) float64 {
	return estimateStageRAM(subPhotos, rp, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul, true)
}

func computeRAMMultipliers(rp resolvedParams) (featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul float64) {
	_, pcRAM, _ = pcQualityFactors(rp.pcQuality)
	_, featRAM = featureQualityFactors(rp.featureQuality)
	octreeRAM = math.Pow(1.08, float64(rp.meshOctreeDepth-10))
	meshRAMFactor = clamp(math.Pow(float64(rp.meshSize)/300000.0, 0.10), 0.90, 1.30)

	texRatio := float64(rp.tilesMaxTex) / 2048.0
	texRAMMul = clamp(math.Pow(texRatio, 0.10), 0.93, 1.22)
	leafRatio := 32.0 / math.Max(2.0, rp.tilesLeaf)
	leafRAMMul := clamp(math.Pow(leafRatio, 0.06), 0.95, 1.14)
	finestDelta := float64(rp.tilesMaxFinest - 8)
	finestRAMMul := clamp(math.Pow(1.02, finestDelta), 0.94, 1.12)
	tilesRAMMul = clamp(texRAMMul*leafRAMMul*finestRAMMul, 0.88, 1.35)

	if !rp.hasOrthoAndDem {
		orthoRAMMul = 0.95
	} else {
		orthoRatio := 5.0 / math.Max(0.5, rp.orthoResCm)
		demRatio := 5.0 / math.Max(0.5, rp.demResCm)
		orthoRAMMul = clamp(math.Pow(orthoRatio, 0.10)*math.Pow(demRatio, 0.06), 0.92, 1.30)
	}
	return featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul
}

func estimateSubmodelCount(photoCount, splitThreshold int) int {
	if photoCount <= 0 || splitThreshold <= 0 {
		return 1
	}
	// Match OpenSfM create_submodels.py: K = ceil(num_images / submodel_size).
	// Overlap (split-overlap) adds neighbor photos to each cluster without changing K.
	submodels := int(math.Ceil(float64(photoCount) / float64(splitThreshold)))
	if submodels < 2 {
		return 2
	}
	return submodels
}

// recommendSplitPlan derives a safe per-chunk photo cap from the RAM budget and current quality tier,
// then balances chunk sizes across photoCount using OpenSfM's K = ceil(N / split) rule.
// It depends ONLY on nonSplitRamMaxGB (never on the caller's current split value), so the output is
// strictly idempotent and cannot oscillate when the UI auto-applies recommendedSplit.
func recommendSplitPlan(photoCount int, ramBudgetGB float64, nonSplitRamMaxGB float64, rp resolvedParams) (needSplit bool, recSplit int, safeChunk int, reason string) {
	if photoCount <= 0 {
		return false, 0, 0, ""
	}
	const (
		minChunk = 150
		maxChunk = 1500
	)
	if ramBudgetGB <= 0 {
		safeChunk = 350
	} else {
		featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul := computeRAMMultipliers(rp)
		targetRAM := ramBudgetGB * 0.72
		safeChunk = minChunk
		for s := minChunk; s <= maxChunk; s += 50 {
			subRAM := estimateSubmodelRAM(float64(s)*1.15, rp, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul)
			if subRAM <= targetRAM {
				safeChunk = s
			} else {
				break
			}
		}
	}

	nonSplitTight := ramBudgetGB > 0 && nonSplitRamMaxGB > ramBudgetGB*0.88
	if photoCount <= safeChunk && !nonSplitTight {
		return false, safeChunk, safeChunk, fmt.Sprintf("内存充足（单块安全上限约 %d 张），可不分块直跑", safeChunk)
	}

	chunks := int(math.Ceil(float64(photoCount) / float64(safeChunk)))
	if chunks < 2 {
		chunks = 2
	}
	recSplit = int(math.Ceil(float64(photoCount)/float64(chunks)/10.0)) * 10
	if recSplit < minChunk {
		recSplit = minChunk
	}
	if recSplit > safeChunk {
		recSplit = safeChunk
	}
	estSubmodels := estimateSubmodelCount(photoCount, recSplit)
	return true, recSplit, safeChunk, fmt.Sprintf("建议按约 %d 张分块（预计 %d 块，均衡防爆内存）", recSplit, estSubmodels)
}

func estimateNonSplitRAMMax(photoCount int, rp resolvedParams) float64 {
	if photoCount <= 0 {
		return 0
	}
	featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul := computeRAMMultipliers(rp)
	nonSplitRAM := estimateStageRAM(float64(photoCount), rp, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul, false)
	ramMin := round1(math.Max(1.5, nonSplitRAM*0.85))
	return round1(math.Max(ramMin+0.5, nonSplitRAM*1.12))
}

func baseEstimate(in Input, hw config.HardwareProfile, effectiveThreads int) (minutes, ramPeakGB, diskGB float64, splitActive bool, submodels int, rp resolvedParams) {
	rp = resolveParams(in)
	n := float64(in.PhotoCount)
	if n < 1 {
		return 0, 0, 0, false, 1, rp
	}

	pcTime, _, pcDisk := pcQualityFactors(rp.pcQuality)
	featTime, _ := featureQualityFactors(rp.featureQuality)
	featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul := computeRAMMultipliers(rp)
	octreeTime := math.Pow(1.16, float64(rp.meshOctreeDepth-10))
	meshTimeFactor := clamp(math.Pow(float64(rp.meshSize)/300000.0, 0.15), 0.85, 1.35)
	meshDiskFactor := clamp(math.Pow(float64(rp.meshSize)/300000.0, 0.22), 0.85, 1.65)

	// 3D Tiles parameters (anchored at standard preset: texture=2048, leaf=32m, maxFinest=8 -> 1.0x)
	texRatio := float64(rp.tilesMaxTex) / 2048.0
	texTimeMul := clamp(math.Pow(texRatio, 0.28), 0.80, 1.45)
	texDiskMul := clamp(math.Pow(texRatio, 0.45), 0.72, 1.90)

	leafRatio := 32.0 / math.Max(2.0, rp.tilesLeaf)
	leafTimeMul := clamp(math.Pow(leafRatio, 0.18), 0.85, 1.38)
	leafDiskMul := clamp(math.Pow(leafRatio, 0.22), 0.84, 1.45)

	finestDelta := float64(rp.tilesMaxFinest - 8)
	finestTimeMul := clamp(math.Pow(1.05, finestDelta), 0.85, 1.30)
	finestDiskMul := clamp(math.Pow(1.06, finestDelta), 0.85, 1.35)

	tilesTimeMul := texTimeMul * leafTimeMul * finestTimeMul
	tilesDiskMul := texDiskMul * leafDiskMul * finestDiskMul

	orthoResTimeMul := 1.0
	orthoDiskMul := 1.0
	if !rp.hasOrthoAndDem {
		orthoResTimeMul = 0.0
		orthoDiskMul = 0.0
	} else {
		orthoRatio := 5.0 / math.Max(0.5, rp.orthoResCm)
		demRatio := 5.0 / math.Max(0.5, rp.demResCm)
		orthoResTimeMul = clamp(math.Pow(orthoRatio, 0.28)*math.Pow(demRatio, 0.12), 0.80, 1.85)
		orthoDiskMul = clamp(math.Pow(orthoRatio, 0.35)*math.Pow(demRatio, 0.15), 0.70, 2.20)
	}

	// Stage-based additive duration model (GPU acceleration applies primarily to SfM/MVS, not CPU tiling/ortho):
	//   - 463 photos standard CPU-only (16t): point estimate ~68m (non-split) / ~89m (split=250).
	//   - 511 photos fine RTX 3060 (12t, non-split): covers ~123m actual (incl. mild pagefile overhead).
	//   - 974 photos fast CPU-only (15t): point estimate ~117.9m (97~144m); RTX 3060 stays <= 80m.
	gf := gpuTimeFactor(hw)
	sfmGPUFactor := 1.0 - 0.55*(1.0-gf)
	mvsGPUFactor := gf

	sfmMin := 14.61 * math.Pow(n/463.0, 1.18) * featTime * sfmGPUFactor
	mvsScale := 0.85 + 0.15*octreeTime*meshTimeFactor
	cpuLowestPenalty := 1.0
	if !hw.HasGPU && rp.pcQuality == "lowest" {
		// On CPU-only hosts, OpenMVS 2-pass geometric consistency dominates runtime even at lowest.
		// Do not apply this penalty to CUDA GPU hosts, where 320px depthmaps run quickly.
		cpuLowestPenalty = 2.10
	}
	mvsMin := 30.54 * math.Pow(n/463.0, 1.18) * pcTime * mvsScale * cpuLowestPenalty * mvsGPUFactor
	// In 974-photo run, 3D texrecon (~10m) vs Obj2Tiles (~14.9m) splits ~40% / 60%.
	tilesScale := 0.40 + 0.60*meshTimeFactor*tilesTimeMul
	tilesMin := 7.97 * math.Pow(n/463.0, 1.12) * tilesScale
	orthoMin := 13.28 * math.Pow(n/463.0, 1.05) * orthoResTimeMul
	rawTime := 1.6 + sfmMin + mvsMin + tilesMin + orthoMin

	threads := effectiveThreads
	if threads <= 0 {
		threads = hw.CPUCores
	}
	if threads < 2 {
		threads = 2
	}
	threadFactor := clamp(math.Pow(16.0/float64(threads), 0.35), 0.75, 1.65)
	minutes = rawTime * threadFactor

	nonSplitRAM := estimateStageRAM(n, rp, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul, false)

	splitActive = rp.splitEnabled && rp.splitThreshold > 0 && in.PhotoCount > rp.splitThreshold
	submodels = 1
	if splitActive {
		submodels = estimateSubmodelCount(in.PhotoCount, rp.splitThreshold)
		// Anchor: 463 photos, standard, split=250 -> ~89 min (~1.31x), ~12-15 GB RAM
		splitTimeMul := 1.22 + 0.18*float64(submodels-1)/float64(submodels)
		minutes *= splitTimeMul

		subPhotos := math.Min(n, float64(rp.splitThreshold)*1.15)
		subRAM := estimateSubmodelRAM(subPhotos, rp, featRAM, pcRAM, octreeRAM, meshRAMFactor, texRAMMul, tilesRAMMul, orthoRAMMul)
		// Anchor: 463 photos, fine (pc-quality=medium), split=250 -> merged classification peaks ~19.9 GB
		mergeCloudRAM := 2.5 + 11.7*(n/463.0)*pcRAM
		ramPeakGB = math.Max(subRAM, mergeCloudRAM)
	} else {
		ramPeakGB = nonSplitRAM
	}

	// Deliverable disk uses additive per-artifact components so pc-quality only scales pointcloud output
	// instead of multiplying 3D Tiles, DOM, DSM, and DTM together.
	// Calibrated on 511-photo fine run with keepSourceMesh (actual 5.35 GB).
	splitDiskMul := 1.0
	if splitActive {
		splitDiskMul = 1.50
	}
	meshTilesDiskGB := n * 0.0040 * meshDiskFactor * tilesDiskMul
	pointCloudDiskGB := n * 0.0016 * pcDisk
	orthoDemDiskGB := n * 0.0015 * orthoDiskMul
	diskGB = (0.20 + meshTilesDiskGB + pointCloudDiskGB + orthoDemDiskGB) * splitDiskMul
	return minutes, ramPeakGB, diskGB, splitActive, submodels, rp
}

// Estimate computes duration, peak RAM, VRAM advice, expected outputs, and disk footprint.
func Estimate(in Input, hw config.HardwareProfile, effectiveThreads int, history []HistorySample) TaskEstimate {
	if in.PhotoCount <= 0 {
		return TaskEstimate{
			ModelVersion:      ModelVersion,
			HostRamGB:         hw.TotalRAMGB,
			RamRisk:           "safe",
			RamRiskLabel:      "待选择照片",
			DurationText:      "-",
			CalibrationFactor: 1.0,
		}
	}

	baseMin, ramPeak, baseDiskGB, splitActive, submodels, rp := baseEstimate(in, hw, effectiveThreads)

	// Local history calibration using completed tasks with matching preset or pc-quality.
	var ratios []float64
	for _, h := range history {
		if h.PhotoCount <= 0 || h.ActualMinutes <= 0.2 {
			continue
		}
		hRP := resolveParams(Input{PhotoCount: h.PhotoCount, Preset: h.Preset, CustomOptions: h.CustomOptions})
		if hRP.preset != rp.preset && hRP.pcQuality != rp.pcQuality {
			continue
		}
		predMin, _, _, _, _, _ := baseEstimate(
			Input{PhotoCount: h.PhotoCount, Preset: h.Preset, CustomOptions: h.CustomOptions},
			hw,
			effectiveThreads,
		)
		if predMin <= 0.1 {
			continue
		}
		r := h.ActualMinutes / predMin
		if r >= 0.25 && r <= 4.0 {
			ratios = append(ratios, r)
		}
	}

	calFactor := 1.0
	if len(ratios) > 0 {
		sort.Float64s(ratios)
		mid := len(ratios) / 2
		median := ratios[mid]
		if len(ratios)%2 == 0 {
			median = 0.5 * (ratios[mid-1] + ratios[mid])
		}
		weight := math.Min(1.0, float64(len(ratios))/3.0)
		calFactor = clamp(1.0+weight*(median-1.0), 0.5, 2.0)
		baseMin *= calFactor
	}

	minM := int(math.Max(1, math.Floor(baseMin*0.82)))
	maxM := int(math.Max(float64(minM+1), math.Ceil(baseMin*1.22)))

	ramMin := round1(math.Max(1.5, ramPeak*0.85))
	ramMax := round1(math.Max(ramMin+0.5, ramPeak*1.12))

	// Keep-source-mesh retains odm_texturing (~16~18% of base deliverable footprint, e.g. d68a7a77: 862.5MB / 5.2GB).
	// Peak workspace disk uses pre-retention baseDiskGB because odm_texturing is always produced during modeling.
	deliverableDiskGB := baseDiskGB
	if rp.keepSourceMesh && !rp.skip3DModel {
		deliverableDiskGB *= 1.18
	}
	diskMin := round1(math.Max(0.2, deliverableDiskGB*0.75))
	diskMax := round1(math.Max(diskMin+0.2, deliverableDiskGB*1.35))

	// Peak workspace disk includes undistorted images (~0.015 GB/photo) and depthmaps (~0.006 GB/photo scaled by pc-quality)
	// plus deliverable outputs. Anchor calibrated from 974-photo fast run (~24.3 GB before meshing/tiling).
	_, _, pcDiskForPeak := pcQualityFactors(rp.pcQuality)
	peakExtraGB := float64(in.PhotoCount) * (0.015 + 0.006*math.Max(0.6, pcDiskForPeak))
	if splitActive {
		peakExtraGB *= 1.15
	}
	peakDiskGB := baseDiskGB + peakExtraGB
	peakDiskMin := round1(math.Max(diskMin, peakDiskGB*0.85))
	peakDiskMax := round1(math.Max(math.Max(peakDiskMin+0.3, diskMax), peakDiskGB*1.20))

	parallelTasks := in.ParallelTasks
	if parallelTasks < 1 {
		parallelTasks = 1
	}

	ramBudgetForSplit := hw.TotalRAMGB
	if ramBudgetForSplit > 0 {
		ramBudgetForSplit = ramBudgetForSplit / float64(parallelTasks)
	}
	nonSplitRamMax := estimateNonSplitRAMMax(in.PhotoCount, rp)
	recNeedSplit, recSplitSize, safeChunkSize, recSplitReason := recommendSplitPlan(in.PhotoCount, ramBudgetForSplit, nonSplitRamMax, rp)
	splitTip := fmt.Sprintf("split=%d", recSplitSize)
	if recSplitSize <= 0 {
		splitTip = "大场景分块"
	}

	ramRisk := "safe"
	ramRiskLabel := "内存充裕"
	advice := ""
	if hw.TotalRAMGB > 0 {
		ramBudget := hw.TotalRAMGB / float64(parallelTasks)
		ratio := ramMax / ramBudget
		hasCommitLimit := hw.CommitLimitGB > hw.TotalRAMGB
		commitBudget := 0.0
		if hasCommitLimit {
			commitBudget = hw.CommitLimitGB / float64(parallelTasks)
		}
		budgetScope := fmt.Sprintf("本机 %.1f GB 物理内存", hw.TotalRAMGB)
		if parallelTasks > 1 {
			budgetScope = fmt.Sprintf("%d 并发单任务物理预算 %.1f GB（总 %.1f GB）", parallelTasks, ramBudget, hw.TotalRAMGB)
		}
		withinPagefileFallback := false
		if ratio > 1.05 {
			if hasCommitLimit {
				withinPagefileFallback = ramMax <= commitBudget*0.92 && ratio <= 1.35
			} else {
				withinPagefileFallback = ratio <= 1.25
			}
		}

		switch {
		case ratio > 1.05 && !withinPagefileFallback:
			ramRisk = "danger"
			ramRiskLabel = "爆内存高风险"
			ramCompare := fmt.Sprintf("预计峰值 %.1f GB 已明显超出%s", ramMax, budgetScope)
			if parallelTasks > 1 {
				advice = fmt.Sprintf("%s，建议将「同时运行任务数 (-q)」改回 1 或开启分块（%s）防并发 OOM。", ramCompare, splitTip)
			} else if !splitActive && in.PhotoCount >= 180 {
				if rp.pcQuality != "low" && rp.pcQuality != "lowest" {
					advice = fmt.Sprintf("%s，建议开启分块（%s）并将点云质量降至 low 防 OOM。", ramCompare, splitTip)
				} else {
					advice = fmt.Sprintf("%s，建议开启「大场景分块（%s）」防 OOM。", ramCompare, splitTip)
				}
			} else if rp.pcQuality != "low" && rp.pcQuality != "lowest" {
				advice = fmt.Sprintf("%s（%s 点云合并分类阶段吃内存），建议将点云质量降至 low。", ramCompare, rp.pcQuality)
			} else {
				advice = fmt.Sprintf("%s，建议关闭其他大内存程序或调小分片阈值。", ramCompare)
			}
		case withinPagefileFallback:
			ramRisk = "warn"
			ramRiskLabel = "需虚拟内存兜底"
			commitNote := "系统虚拟内存可兜底但可能变慢"
			if hasCommitLimit {
				commitNote = fmt.Sprintf("处于提交上限 %.1f GB 内，将使用虚拟内存兜底并可能变慢", commitBudget)
			}
			if parallelTasks > 1 {
				advice = fmt.Sprintf("预计峰值 %.1f GB 略超%s（%s），可开启分块（%s）或将并发数改回 1。", ramMax, budgetScope, commitNote, splitTip)
			} else if !splitActive && in.PhotoCount >= 180 {
				advice = fmt.Sprintf("预计峰值 %.1f GB 略超%s（%s），建议按约 %d 张分块或关闭大内存程序。", ramMax, budgetScope, commitNote, recSplitSize)
			} else {
				advice = fmt.Sprintf("预计峰值 %.1f GB 略超%s（%s），建议建模期间关闭浏览器/其他大内存程序。", ramMax, budgetScope, commitNote)
			}
		case ratio >= 0.72:
			ramRisk = "warn"
			ramRiskLabel = "内存偏紧"
			ramCompare := fmt.Sprintf("预计峰值 %.1f GB 接近%s", ramMax, budgetScope)
			if parallelTasks > 1 {
				advice = fmt.Sprintf("%s，同时跑多任务时建议开启分块或将并发数改回 1。", ramCompare)
			} else if !splitActive && in.PhotoCount >= 180 {
				advice = fmt.Sprintf("%s（系统虚拟内存可兜底，一般不会直接崩溃），可开启分块或关闭大内存程序留出余量。", ramCompare)
			} else {
				advice = fmt.Sprintf("%s，建议建模期间关闭浏览器/其他大内存程序。", ramCompare)
			}
		}
	}

	needVramMin, needVramLabel := requiredVRAM(rp.pcQuality)
	hostGPU := formatHostGPU(hw)
	var vramAdvice string
	if hw.HasGPU {
		switch {
		case hw.GPUVRAMGB >= needVramMin:
			vramAdvice = fmt.Sprintf("建议 %s · 本机 %.0f GB 充裕", needVramLabel, hw.GPUVRAMGB)
		case hw.GPUVRAMGB > 0:
			vramAdvice = fmt.Sprintf("建议 %s · 本机 %.0f GB 偏紧", needVramLabel, hw.GPUVRAMGB)
		default:
			vramAdvice = fmt.Sprintf("建议 %s（已启用 CUDA 加速）", needVramLabel)
		}
	} else {
		vramAdvice = "未检测到 NVIDIA 显卡（纯 CPU 模式）"
	}

	outputs := []string{"3D Tiles (KTX2)"}
	if rp.hasOrthoAndDem {
		outputs = append(outputs, "DSM", "DTM", "正射 DOM")
	}
	if rp.keepSourceMesh && !rp.skip3DModel {
		outputs = append(outputs, "源网格 OBJ")
	}

	return TaskEstimate{
		ModelVersion:           ModelVersion,
		PhotoCount:             in.PhotoCount,
		MinMinutes:             minM,
		MaxMinutes:             maxM,
		DurationText:           formatMinutesRange(minM, maxM),
		RamPeakMinGB:           ramMin,
		RamPeakMaxGB:           ramMax,
		HostRamGB:              hw.TotalRAMGB,
		HostCommitLimitGB:      hw.CommitLimitGB,
		HostPageFileGB:         hw.PageFileGB,
		HostCommitAvailGB:      hw.CommitAvailGB,
		ParallelTasks:          parallelTasks,
		HostGPU:                hostGPU,
		HostVRAMGB:             hw.GPUVRAMGB,
		RamRisk:                ramRisk,
		RamRiskLabel:           ramRiskLabel,
		VramAdvice:             vramAdvice,
		DiskMinGB:              diskMin,
		DiskMaxGB:              diskMax,
		PeakDiskMinGB:          peakDiskMin,
		PeakDiskMaxGB:          peakDiskMax,
		ExpectedOutputs:        outputs,
		SplitActive:            splitActive,
		EstimatedSubmodel:      submodels,
		RecommendSplit:         recNeedSplit,
		RecommendedSplit:       recSplitSize,
		SafeChunkSize:          safeChunkSize,
		RecommendedSplitReason: recSplitReason,
		CalibratedSamples:      len(ratios),
		CalibrationFactor:      math.Round(calFactor*100) / 100,
		Advice:                 advice,
	}
}

func gpuTimeFactor(hw config.HardwareProfile) float64 {
	// 463-photo baseline (68m non-split / 89m split) was calibrated on a 16-thread CPU-only laptop.
	if !hw.HasGPU {
		return 1.0
	}
	upper := strings.ToUpper(hw.GPUName)
	if hw.GPUVRAMGB >= 20 ||
		strings.Contains(upper, "4090") ||
		strings.Contains(upper, "4080") ||
		strings.Contains(upper, "5090") ||
		strings.Contains(upper, "5080") ||
		strings.Contains(upper, "3090") ||
		strings.Contains(upper, "A100") ||
		strings.Contains(upper, "H100") ||
		strings.Contains(upper, "L40") ||
		strings.Contains(upper, "A6000") {
		return 0.58
	}
	if hw.GPUVRAMGB > 0 && hw.GPUVRAMGB < 6 {
		return 0.85
	}
	return 0.72
}

func requiredVRAM(pcQuality string) (float64, string) {
	switch pcQuality {
	case "lowest":
		return 4, "4~6 GB"
	case "medium":
		return 8, "8~12 GB"
	case "high", "ultra":
		return 12, "12~16 GB+"
	default:
		return 6, "6~8 GB"
	}
}

func formatHostGPU(hw config.HardwareProfile) string {
	if !hw.HasGPU {
		return ""
	}
	name := strings.TrimSpace(strings.TrimPrefix(hw.GPUName, "NVIDIA GeForce "))
	name = strings.TrimSpace(strings.TrimPrefix(name, "NVIDIA "))
	if name == "" {
		name = "NVIDIA GPU"
	}
	if hw.GPUCount > 1 {
		return fmt.Sprintf("%dx %s (%.0f GB)", hw.GPUCount, name, hw.GPUVRAMGB)
	}
	if hw.GPUVRAMGB > 0 {
		return fmt.Sprintf("%s (%.0f GB)", name, hw.GPUVRAMGB)
	}
	return name
}

func formatMinutesRange(minM, maxM int) string {
	return fmt.Sprintf("%s ~ %s", formatMinutes(minM), formatMinutes(maxM))
}

func formatMinutes(m int) string {
	if m < 60 {
		return fmt.Sprintf("%d 分钟", m)
	}
	h := m / 60
	rem := m % 60
	if rem == 0 {
		return fmt.Sprintf("%d 小时", h)
	}
	return fmt.Sprintf("%d 小时 %d 分", h, rem)
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func optHas(opts map[string]any, key string) bool {
	_, ok := opts[key]
	return ok
}

func optString(opts map[string]any, key string) string {
	v, ok := opts[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func optInt(opts map[string]any, key string) (int, bool) {
	v, ok := opts[key]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(math.Round(t)), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(t))
		return n, err == nil
	default:
		return 0, false
	}
}

func optFloat(opts map[string]any, key string) (float64, bool) {
	v, ok := opts[key]
	if !ok || v == nil {
		return 0, false
	}
	switch t := v.(type) {
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func optBool(opts map[string]any, key string) bool {
	v, ok := opts[key]
	if !ok || v == nil {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		s := strings.ToLower(strings.TrimSpace(t))
		return s == "true" || s == "1" || s == "yes"
	case float64:
		return t != 0
	case int:
		return t != 0
	default:
		return false
	}
}
