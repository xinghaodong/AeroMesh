package estimator

import (
	"aeromesh/internal/config"
	"strings"
	"testing"
)

func TestEstimateAnchors463Photos(t *testing.T) {
	// Baseline machine: 16-thread 32GB CPU-only laptop (no NVIDIA GPU)
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     false,
	}

	// Anchor 1: 463 photos, standard (pc-quality=low), non-split -> ~68 min, ~27.3 GB RAM (warn on 32GB, not red)
	nonSplit := Estimate(Input{
		PhotoCount: 463,
		Preset:     "standard",
	}, hw, 15, nil)
	if nonSplit.MinMinutes > 68 || nonSplit.MaxMinutes < 68 {
		t.Fatalf("expected non-split 463 duration range to cover ~68m, got %d~%d", nonSplit.MinMinutes, nonSplit.MaxMinutes)
	}
	if nonSplit.RamPeakMaxGB < 26.0 || nonSplit.RamPeakMaxGB > 34.0 {
		t.Fatalf("expected non-split 463 RAM peak near 27.3GB, got %.1f~%.1f", nonSplit.RamPeakMinGB, nonSplit.RamPeakMaxGB)
	}
	if nonSplit.RamRisk != "warn" {
		t.Fatalf("expected warn RAM risk on 32GB host when approaching limit (%.1f GB), got %s", nonSplit.RamPeakMaxGB, nonSplit.RamRisk)
	}

	// Anchor 2: 463 photos, standard, split=250 -> ~89 min, ~12 GB RAM (safe)
	splitLow := Estimate(Input{
		PhotoCount: 463,
		Preset:     "standard",
		CustomOptions: map[string]any{
			"split":         250,
			"split-overlap": 150,
		},
	}, hw, 15, nil)
	if !splitLow.SplitActive || splitLow.EstimatedSubmodel < 2 {
		t.Fatalf("expected splitActive=true and >=2 submodels, got %+v", splitLow)
	}
	if splitLow.MinMinutes > 89 || splitLow.MaxMinutes < 89 {
		t.Fatalf("expected split 463 duration range to cover ~89m, got %d~%d", splitLow.MinMinutes, splitLow.MaxMinutes)
	}
	if splitLow.RamPeakMaxGB >= nonSplit.RamPeakMinGB {
		t.Fatalf("expected split RAM (%.1f) to be substantially lower than non-split (%.1f)", splitLow.RamPeakMaxGB, nonSplit.RamPeakMinGB)
	}
	if splitLow.RamRisk != "safe" {
		t.Fatalf("expected safe RAM risk for 463 standard split on 32GB, got %s (max=%.1f)", splitLow.RamRisk, splitLow.RamPeakMaxGB)
	}

	// Anchor 3: 463 photos, fine (pc-quality=medium), non-split on 32GB -> danger (far exceeds 32GB)
	fineNonSplit := Estimate(Input{
		PhotoCount: 463,
		Preset:     "fine",
	}, hw, 15, nil)
	if fineNonSplit.RamRisk != "danger" {
		t.Fatalf("expected danger RAM risk for 463 fine non-split on 32GB, got %s (max=%.1f)", fineNonSplit.RamRisk, fineNonSplit.RamPeakMaxGB)
	}

	// Anchor 4: Same 463 fine non-split on a 512GB + dual 4090 workstation -> safe & much faster!
	ws := config.HardwareProfile{
		CPUCores:   64,
		TotalRAMGB: 512.0,
		HasGPU:     true,
		GPUName:    "NVIDIA GeForce RTX 4090",
		GPUCount:   2,
		GPUVRAMGB:  24.0,
	}
	wsEst := Estimate(Input{PhotoCount: 463, Preset: "fine"}, ws, 24, nil)
	if wsEst.RamRisk != "safe" {
		t.Fatalf("expected safe RAM risk on 512GB workstation, got %s", wsEst.RamRisk)
	}
	if wsEst.MaxMinutes >= fineNonSplit.MaxMinutes {
		t.Fatalf("expected 4090 workstation (%dm) to be faster than CPU-only host (%dm)", wsEst.MaxMinutes, fineNonSplit.MaxMinutes)
	}

	// Anchor 5: Mid-range CUDA GPU should estimate faster than CPU-only
	gpuHost := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     true,
		GPUName:    "NVIDIA GeForce RTX 4060",
		GPUCount:   1,
		GPUVRAMGB:  8.0,
	}
	cpuEst := Estimate(Input{PhotoCount: 200, Preset: "standard"}, hw, 15, nil)
	gpuEst := Estimate(Input{PhotoCount: 200, Preset: "standard"}, gpuHost, 15, nil)
	if gpuEst.MaxMinutes >= cpuEst.MaxMinutes {
		t.Fatalf("expected CUDA GPU (%dm) to be faster than CPU-only (%dm)", gpuEst.MaxMinutes, cpuEst.MaxMinutes)
	}
}

func TestEstimate974FastTexturingRAMAndPeakDisk(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   18,
		TotalRAMGB: 31.3,
		HasGPU:     false,
	}
	nonSplit := Estimate(Input{PhotoCount: 974, Preset: "fast"}, hw, 15, nil)
	if nonSplit.RamRisk != "warn" {
		t.Fatalf("expected 974 fast non-split on 31.3GB to warn due to texrecon memory, got %s (%.1f~%.1f GB)",
			nonSplit.RamRisk, nonSplit.RamPeakMinGB, nonSplit.RamPeakMaxGB)
	}
	if nonSplit.MinMinutes < 90 || nonSplit.MinMinutes > 115 || nonSplit.MaxMinutes < 130 || nonSplit.MaxMinutes > 160 {
		t.Fatalf("expected 974 fast CPU-only duration near ~118m (96~144m), got %d~%dm",
			nonSplit.MinMinutes, nonSplit.MaxMinutes)
	}
	if nonSplit.PeakDiskMaxGB < 20.0 {
		t.Fatalf("expected 974 fast peak disk >= 20GB, got %.1f~%.1f GB", nonSplit.PeakDiskMinGB, nonSplit.PeakDiskMaxGB)
	}

	// Ensure CPU-only lowest penalty does NOT leak to CUDA GPU hosts (e.g. desktop RTX 3060 12GB).
	gpu3060 := config.HardwareProfile{
		CPUCores:   12,
		TotalRAMGB: 32.0,
		HasGPU:     true,
		GPUName:    "NVIDIA GeForce RTX 3060",
		GPUCount:   1,
		GPUVRAMGB:  12.0,
	}
	gpuEst := Estimate(Input{PhotoCount: 974, Preset: "fast"}, gpu3060, 12, nil)
	if gpuEst.MaxMinutes >= nonSplit.MinMinutes {
		t.Fatalf("expected RTX 3060 974 fast (%d~%dm) to be substantially faster than CPU-only laptop (%d~%dm)",
			gpuEst.MinMinutes, gpuEst.MaxMinutes, nonSplit.MinMinutes, nonSplit.MaxMinutes)
	}
	if gpuEst.MaxMinutes > 90 {
		t.Fatalf("expected RTX 3060 974 fast upper bound <= 90m (no CPU lowest penalty leak), got %d~%dm",
			gpuEst.MinMinutes, gpuEst.MaxMinutes)
	}

	withSplit := Estimate(Input{
		PhotoCount:    974,
		Preset:        "fast",
		CustomOptions: map[string]any{"split": 250, "split-overlap": 150},
	}, hw, 15, nil)
	if withSplit.RamPeakMaxGB >= nonSplit.RamPeakMinGB {
		t.Fatalf("expected split RAM (%.1f) to be substantially lower than non-split (%.1f)",
			withSplit.RamPeakMaxGB, nonSplit.RamPeakMinGB)
	}
}

func TestEstimateLocalHistoryCalibration(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     false,
	}
	in := Input{PhotoCount: 200, Preset: "standard"}

	base := Estimate(in, hw, 15, nil)
	samples := []HistorySample{
		{PhotoCount: 200, Preset: "standard", ActualMinutes: float64(base.MinMinutes+base.MaxMinutes) * 0.5 * 1.4},
		{PhotoCount: 200, Preset: "standard", ActualMinutes: float64(base.MinMinutes+base.MaxMinutes) * 0.5 * 1.45},
		{PhotoCount: 200, Preset: "standard", ActualMinutes: float64(base.MinMinutes+base.MaxMinutes) * 0.5 * 1.35},
	}
	cal := Estimate(in, hw, 15, samples)
	if cal.CalibratedSamples != 3 {
		t.Fatalf("expected 3 calibrated samples, got %d", cal.CalibratedSamples)
	}
	if cal.CalibrationFactor <= 1.25 || cal.MaxMinutes <= base.MaxMinutes {
		t.Fatalf("expected calibrated duration to scale up, base=%d~%d cal=%d~%d factor=%.2f",
			base.MinMinutes, base.MaxMinutes, cal.MinMinutes, cal.MaxMinutes, cal.CalibrationFactor)
	}
}

func TestEstimateMeshSizeImpactsRAMAndDisk(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     false,
	}
	base := Estimate(Input{
		PhotoCount:    200,
		Preset:        "standard",
		CustomOptions: map[string]any{"mesh-size": 300000},
	}, hw, 15, nil)
	largeMesh := Estimate(Input{
		PhotoCount:    200,
		Preset:        "standard",
		CustomOptions: map[string]any{"mesh-size": 1500000},
	}, hw, 15, nil)
	if largeMesh.RamPeakMaxGB <= base.RamPeakMaxGB {
		t.Fatalf("expected larger mesh-size to increase peak RAM: base=%.1f, large=%.1f", base.RamPeakMaxGB, largeMesh.RamPeakMaxGB)
	}
	if largeMesh.DiskMaxGB <= base.DiskMaxGB {
		t.Fatalf("expected larger mesh-size to increase disk footprint: base=%.1f, large=%.1f", base.DiskMaxGB, largeMesh.DiskMaxGB)
	}
	if largeMesh.MaxMinutes <= base.MaxMinutes {
		t.Fatalf("expected larger mesh-size to increase duration: base=%d, large=%d", base.MaxMinutes, largeMesh.MaxMinutes)
	}
}

func TestEstimateTilesAndOrthoParamsImpact(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     false,
	}

	// 3D Tiles leaf/finest and ortho/DEM resolution affect time & disk (and their own stages)
	// without inflating upstream OpenMVS peak RAM.
	fastBase := Estimate(Input{PhotoCount: 463, Preset: "fast"}, hw, 15, nil)
	tex4096 := Estimate(Input{
		PhotoCount:    463,
		Preset:        "fast",
		CustomOptions: map[string]any{"3d-tiles-max-texture-size": 4096},
	}, hw, 15, nil)
	if tex4096.MaxMinutes <= fastBase.MaxMinutes || tex4096.RamPeakMaxGB <= fastBase.RamPeakMaxGB || tex4096.DiskMaxGB <= fastBase.DiskMaxGB {
		t.Fatalf("expected 4096 texture to increase time/RAM/disk: base=%+v tex4096=%+v", fastBase, tex4096)
	}

	leaf32In := Input{
		PhotoCount:    463,
		Preset:        "fast",
		CustomOptions: map[string]any{"3d-tiles-leaf": 32},
	}
	leaf32 := Estimate(leaf32In, hw, 15, nil)
	baseRawMin, _, _, _, _, _ := baseEstimate(Input{PhotoCount: 463, Preset: "fast"}, hw, 15)
	leaf32RawMin, _, _, _, _, _ := baseEstimate(leaf32In, hw, 15)
	if leaf32RawMin <= baseRawMin || leaf32.DiskMaxGB <= fastBase.DiskMaxGB {
		t.Fatalf("expected 32m leaf to increase time/disk vs 64m: raw=%.2f->%.2f base=%+v leaf32=%+v", baseRawMin, leaf32RawMin, fastBase, leaf32)
	}
	if leaf32.RamPeakMaxGB != fastBase.RamPeakMaxGB {
		t.Fatalf("expected 32m leaf not to inflate upstream MVS RAM peak: base=%.1f leaf32=%.1f", fastBase.RamPeakMaxGB, leaf32.RamPeakMaxGB)
	}

	finest9In := Input{
		PhotoCount:    463,
		Preset:        "fast",
		CustomOptions: map[string]any{"3d-tiles-max-finest": 9},
	}
	finest9 := Estimate(finest9In, hw, 15, nil)
	finest9RawMin, _, _, _, _, _ := baseEstimate(finest9In, hw, 15)
	if finest9RawMin <= baseRawMin || finest9.DiskMaxGB <= fastBase.DiskMaxGB {
		t.Fatalf("expected higher max-finest to increase time/disk: raw=%.2f->%.2f base=%+v finest9=%+v", baseRawMin, finest9RawMin, fastBase, finest9)
	}
	if finest9.RamPeakMaxGB != fastBase.RamPeakMaxGB {
		t.Fatalf("expected max-finest not to inflate upstream MVS RAM peak: base=%.1f finest9=%.1f", fastBase.RamPeakMaxGB, finest9.RamPeakMaxGB)
	}

	stdBase := Estimate(Input{PhotoCount: 463, Preset: "standard"}, hw, 15, nil)
	ortho2cm := Estimate(Input{
		PhotoCount:    463,
		Preset:        "standard",
		CustomOptions: map[string]any{"orthophoto-resolution": 2, "dem-resolution": 2},
	}, hw, 15, nil)
	if ortho2cm.MaxMinutes <= stdBase.MaxMinutes || ortho2cm.DiskMaxGB <= stdBase.DiskMaxGB {
		t.Fatalf("expected 2cm ortho/DEM to increase time/disk vs 5cm: base=%+v ortho2cm=%+v", stdBase, ortho2cm)
	}
	if ortho2cm.RamPeakMaxGB != stdBase.RamPeakMaxGB {
		t.Fatalf("expected 2cm ortho/DEM not to inflate upstream MVS RAM peak: base=%.1f ortho2cm=%.1f", stdBase.RamPeakMaxGB, ortho2cm.RamPeakMaxGB)
	}
}

func TestEstimateFastLargeSceneNoOverDiscount(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 31.3,
		HasGPU:     false,
	}
	est := Estimate(Input{PhotoCount: 978, Preset: "fast"}, hw, 15, nil)
	if est.MinMinutes < 40 {
		t.Fatalf("expected 978-photo fast CPU estimate >= 40m (avoid multiplicative over-discount), got %d~%dm", est.MinMinutes, est.MaxMinutes)
	}
	if est.RamPeakMinGB < 13.5 {
		t.Fatalf("expected 978-photo fast RAM floor >= 13.5 GB, got %.1f~%.1f GB", est.RamPeakMinGB, est.RamPeakMaxGB)
	}
}

func TestEstimateParallelQueueRAMBudget(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   18,
		TotalRAMGB: 31.3,
		HasGPU:     false,
	}
	single := Estimate(Input{PhotoCount: 978, Preset: "fast", ParallelTasks: 1}, hw, 10, nil)
	dual := Estimate(Input{PhotoCount: 978, Preset: "fast", ParallelTasks: 2}, hw, 9, nil)
	// Calibrated on 974-photo fast run where texrecon alone hit 21.7 GB WS / 33.9 GB commit on 31.3 GB host.
	if single.RamRisk != "warn" {
		t.Fatalf("expected single-queue 978 fast on 31.3GB to be warn, got %s (max=%.1f)", single.RamRisk, single.RamPeakMaxGB)
	}
	if dual.RamRisk != "danger" {
		t.Fatalf("expected dual-queue 978 fast on 31.3GB (budget 15.65GB/task) to be danger, got %s (max=%.1f)", dual.RamRisk, dual.RamPeakMaxGB)
	}
}

func TestRecommendSplitPlanScalesWithRAMAndBalancesChunks(t *testing.T) {
	laptop := config.HardwareProfile{CPUCores: 16, TotalRAMGB: 32.0, HasGPU: false}
	server := config.HardwareProfile{CPUCores: 64, TotalRAMGB: 512.0, HasGPU: true, GPUName: "NVIDIA GeForce RTX 4090", GPUCount: 2, GPUVRAMGB: 24.0}

	// 600 fast photos on 32GB laptop fit comfortably in RAM (~15GB max), so no split is required.
	lapFast600 := Estimate(Input{PhotoCount: 600, Preset: "fast"}, laptop, 15, nil)
	if lapFast600.RecommendSplit {
		t.Fatalf("expected 600 fast on 32GB (peak %.1fGB) to not require split, got %+v", lapFast600.RamPeakMaxGB, lapFast600)
	}

	// 600 standard photos on 32GB laptop should split into 2 balanced submodels (rec=300, K=ceil(600/300)=2).
	lapStd600 := Estimate(Input{PhotoCount: 600, Preset: "standard"}, laptop, 15, nil)
	t.Logf("32GB std 600: need=%v rec=%d safe=%d peak=%.1fGB (%s)", lapStd600.RecommendSplit, lapStd600.RecommendedSplit, lapStd600.SafeChunkSize, lapStd600.RamPeakMaxGB, lapStd600.RecommendedSplitReason)
	if !lapStd600.RecommendSplit || lapStd600.RecommendedSplit != 300 {
		t.Fatalf("expected 600 standard on 32GB to recommend split=300, got need=%v rec=%d", lapStd600.RecommendSplit, lapStd600.RecommendedSplit)
	}
	lapStd600Applied := Estimate(Input{PhotoCount: 600, Preset: "standard", CustomOptions: map[string]any{"split": lapStd600.RecommendedSplit}}, laptop, 15, nil)
	if lapStd600Applied.EstimatedSubmodel != 2 {
		t.Fatalf("expected applied recommended split %d on 600 standard to produce 2 submodels, got %d", lapStd600.RecommendedSplit, lapStd600Applied.EstimatedSubmodel)
	}

	// 974 fast photos on 31.3GB laptop: rec=490 and K=ceil(974/490)=2 (not 3).
	lap31 := config.HardwareProfile{CPUCores: 18, TotalRAMGB: 31.3, HasGPU: false}
	lapFast974 := Estimate(Input{PhotoCount: 974, Preset: "fast"}, lap31, 15, nil)
	if lapFast974.RecommendedSplit != 490 {
		t.Fatalf("expected 974 fast on 31.3GB to recommend 490, got %d", lapFast974.RecommendedSplit)
	}
	lapFast974Applied := Estimate(Input{PhotoCount: 974, Preset: "fast", CustomOptions: map[string]any{"split": lapFast974.RecommendedSplit}}, lap31, 15, nil)
	if lapFast974Applied.EstimatedSubmodel != 2 {
		t.Fatalf("expected 974 fast on 31.3GB with recommended split %d to estimate 2 submodels, got %d", lapFast974.RecommendedSplit, lapFast974Applied.EstimatedSubmodel)
	}

	// 600 standard photos on 512GB server should NOT need splitting.
	srvStd600 := Estimate(Input{PhotoCount: 600, Preset: "standard"}, server, 24, nil)
	if srvStd600.RecommendSplit {
		t.Fatalf("expected 600 standard on 512GB server to not require split, got %+v", srvStd600)
	}

	// 6000 standard photos on 512GB server: safe=1500, K=4, rec=1500.
	srvStd6000 := Estimate(Input{PhotoCount: 6000, Preset: "standard"}, server, 24, nil)
	t.Logf("512GB std 6000: need=%v rec=%d safe=%d (%s)", srvStd6000.RecommendSplit, srvStd6000.RecommendedSplit, srvStd6000.SafeChunkSize, srvStd6000.RecommendedSplitReason)
	if !srvStd6000.RecommendSplit || srvStd6000.RecommendedSplit != 1500 {
		t.Fatalf("expected 6000 standard on 512GB to recommend 1500 (4 chunks), got rec=%d safe=%d (%s)",
			srvStd6000.RecommendedSplit, srvStd6000.SafeChunkSize, srvStd6000.RecommendedSplitReason)
	}
	srvStd6000Applied := Estimate(Input{PhotoCount: 6000, Preset: "standard", CustomOptions: map[string]any{"split": 1500}}, server, 24, nil)
	if srvStd6000Applied.EstimatedSubmodel != 4 {
		t.Fatalf("expected 6000 with split=1500 to estimate 4 submodels, got %d", srvStd6000Applied.EstimatedSubmodel)
	}

	// Higher quality tier (fine) on same 32GB host must yield a smaller safeChunkSize than fast.
	lapFine974 := Estimate(Input{PhotoCount: 974, Preset: "fine"}, laptop, 15, nil)
	t.Logf("32GB fast 600 safe=%d, std 600 safe=%d, fine 974 safe=%d", lapFast600.SafeChunkSize, lapStd600.SafeChunkSize, lapFine974.SafeChunkSize)
	if lapFine974.SafeChunkSize >= lapFast600.SafeChunkSize {
		t.Fatalf("expected fine safeChunkSize (%d) < fast safeChunkSize (%d) on 32GB", lapFine974.SafeChunkSize, lapFast600.SafeChunkSize)
	}

	// 463 standard photos on 32GB laptop warn on RAM without split, so recommendation must not claim "no split needed".
	lapStd463 := Estimate(Input{PhotoCount: 463, Preset: "standard"}, laptop, 15, nil)
	if !lapStd463.RecommendSplit || lapStd463.RecommendedSplit != 240 {
		t.Fatalf("expected 463 standard on 32GB (risk=%s) to recommend 2-chunk split (240), got need=%v rec=%d", lapStd463.RamRisk, lapStd463.RecommendSplit, lapStd463.RecommendedSplit)
	}
	lapStd463Applied := Estimate(Input{PhotoCount: 463, Preset: "standard", CustomOptions: map[string]any{"split": lapStd463.RecommendedSplit}}, laptop, 15, nil)
	if lapStd463Applied.EstimatedSubmodel != 2 {
		t.Fatalf("expected applied recommended split %d on 463 standard to produce 2 submodels, got %d", lapStd463.RecommendedSplit, lapStd463Applied.EstimatedSubmodel)
	}

	// Idempotency guard: applying any split value must NOT oscillate RecommendSplit or RecommendedSplit (prevents UI flicker).
	for _, tc := range []struct {
		name  string
		photo int
		tier  string
		hw    config.HardwareProfile
	}{
		{"463-std-32GB", 463, "standard", laptop},
		{"600-std-32GB", 600, "standard", laptop},
		{"974-fast-31GB", 974, "fast", lap31},
		{"600-fast-32GB", 600, "fast", laptop},
	} {
		base := Estimate(Input{PhotoCount: tc.photo, Preset: tc.tier}, tc.hw, 15, nil)
		applied := Estimate(Input{PhotoCount: tc.photo, Preset: tc.tier, CustomOptions: map[string]any{"split": base.RecommendedSplit}}, tc.hw, 15, nil)
		if applied.RecommendSplit != base.RecommendSplit || applied.RecommendedSplit != base.RecommendedSplit {
			t.Fatalf("%s: recommendation oscillated after applying split=%d: base=(%v,%d) applied=(%v,%d)",
				tc.name, base.RecommendedSplit, base.RecommendSplit, base.RecommendedSplit, applied.RecommendSplit, applied.RecommendedSplit)
		}
		if base.RecommendSplit && applied.EstimatedSubmodel != estimateSubmodelCount(tc.photo, base.RecommendedSplit) {
			t.Fatalf("%s: submodel count mismatch", tc.name)
		}
	}

	// Parallel queue budget narrows safeChunkSize.
	dualFast := Estimate(Input{PhotoCount: 600, Preset: "fast", ParallelTasks: 2}, laptop, 8, nil)
	if dualFast.SafeChunkSize > lapFast600.SafeChunkSize {
		t.Fatalf("expected dual-queue safeChunkSize (%d) <= single-queue (%d)", dualFast.SafeChunkSize, lapFast600.SafeChunkSize)
	}
}

func TestEstimateKeepSourceMesh(t *testing.T) {
	hw := config.HardwareProfile{
		CPUCores:   16,
		TotalRAMGB: 32.0,
		HasGPU:     false,
	}

	contains := func(list []string, target string) bool {
		for _, item := range list {
			if item == target {
				return true
			}
		}
		return false
	}

	base := Estimate(Input{
		PhotoCount: 463,
		Preset:     "standard",
	}, hw, 15, nil)
	kept := Estimate(Input{
		PhotoCount: 463,
		Preset:     "standard",
		CustomOptions: map[string]any{
			keepSourceMeshOptionKey: true,
		},
	}, hw, 15, nil)

	if contains(base.ExpectedOutputs, "源网格 OBJ") {
		t.Fatalf("expected base ExpectedOutputs not to include 源网格 OBJ, got %v", base.ExpectedOutputs)
	}
	if !contains(kept.ExpectedOutputs, "源网格 OBJ") {
		t.Fatalf("expected kept ExpectedOutputs to include 源网格 OBJ, got %v", kept.ExpectedOutputs)
	}
	if kept.DiskMinGB <= base.DiskMinGB || kept.DiskMaxGB <= base.DiskMaxGB {
		t.Fatalf("expected keepSourceMesh to increase deliverable disk: base=%.1f~%.1f kept=%.1f~%.1f",
			base.DiskMinGB, base.DiskMaxGB, kept.DiskMinGB, kept.DiskMaxGB)
	}
	if kept.MinMinutes != base.MinMinutes || kept.MaxMinutes != base.MaxMinutes {
		t.Fatalf("expected keepSourceMesh to leave duration unchanged: base=%d~%d kept=%d~%d",
			base.MinMinutes, base.MaxMinutes, kept.MinMinutes, kept.MaxMinutes)
	}
	if kept.RamPeakMinGB != base.RamPeakMinGB || kept.RamPeakMaxGB != base.RamPeakMaxGB {
		t.Fatalf("expected keepSourceMesh to leave RAM unchanged: base=%.1f~%.1f kept=%.1f~%.1f",
			base.RamPeakMinGB, base.RamPeakMaxGB, kept.RamPeakMinGB, kept.RamPeakMaxGB)
	}
	if kept.PeakDiskMinGB != base.PeakDiskMinGB || kept.PeakDiskMaxGB != base.PeakDiskMaxGB {
		t.Fatalf("expected keepSourceMesh to leave peak disk unchanged: base=%.1f~%.1f kept=%.1f~%.1f",
			base.PeakDiskMinGB, base.PeakDiskMaxGB, kept.PeakDiskMinGB, kept.PeakDiskMaxGB)
	}
	if kept.PeakDiskMinGB < kept.DiskMinGB || kept.PeakDiskMaxGB < kept.DiskMaxGB {
		t.Fatalf("expected peak disk >= deliverable disk: disk=%.1f~%.1f peak=%.1f~%.1f",
			kept.DiskMinGB, kept.DiskMaxGB, kept.PeakDiskMinGB, kept.PeakDiskMaxGB)
	}

	// When skip-3dmodel is true, odm_texturing is not produced so neither output label nor extra disk applies.
	skipBase := Estimate(Input{
		PhotoCount:    463,
		Preset:        "standard",
		CustomOptions: map[string]any{"skip-3dmodel": true},
	}, hw, 15, nil)
	skipKept := Estimate(Input{
		PhotoCount: 463,
		Preset:     "standard",
		CustomOptions: map[string]any{
			"skip-3dmodel":          true,
			keepSourceMeshOptionKey: true,
		},
	}, hw, 15, nil)
	if contains(skipKept.ExpectedOutputs, "源网格 OBJ") {
		t.Fatalf("expected skip-3dmodel to suppress 源网格 OBJ output, got %v", skipKept.ExpectedOutputs)
	}
	if skipKept.DiskMinGB != skipBase.DiskMinGB || skipKept.DiskMaxGB != skipBase.DiskMaxGB {
		t.Fatalf("expected skip-3dmodel to keep disk unchanged: base=%.1f~%.1f kept=%.1f~%.1f",
			skipBase.DiskMinGB, skipBase.DiskMaxGB, skipKept.DiskMinGB, skipKept.DiskMaxGB)
	}

	// Extreme deliverable-dominated config must preserve peakDisk >= deliverableDisk invariants.
	extreme := Estimate(Input{
		PhotoCount: 1000,
		Preset:     "fine",
		CustomOptions: map[string]any{
			"pc-quality":                "ultra",
			"3d-tiles-max-texture-size": 4096,
			"orthophoto-resolution":     1,
			"mesh-size":                 1500000,
			"split":                     250,
			keepSourceMeshOptionKey:     true,
		},
	}, hw, 15, nil)
	if extreme.PeakDiskMinGB < extreme.DiskMinGB || extreme.PeakDiskMaxGB < extreme.DiskMaxGB {
		t.Fatalf("expected extreme peak disk >= deliverable disk: disk=%.1f~%.1f peak=%.1f~%.1f",
			extreme.DiskMinGB, extreme.DiskMaxGB, extreme.PeakDiskMinGB, extreme.PeakDiskMaxGB)
	}
}

func TestEstimateAnchor511FineRTX3060(t *testing.T) {
	// Real run calibration anchor: 511 photos, fine preset, keepSourceMesh, non-split on RTX 3060 12GB / 32GB RAM:
	//   - Actual duration: 123 min (2h03m, incl. ~4.9GB pagefile spill)
	//   - Actual deliverables: 5.35 GB
	gpu3060 := config.HardwareProfile{
		CPUCores:   12,
		TotalRAMGB: 32.0,
		HasGPU:     true,
		GPUName:    "NVIDIA GeForce RTX 3060",
		GPUCount:   1,
		GPUVRAMGB:  12.0,
	}
	est := Estimate(Input{
		PhotoCount:    511,
		Preset:        "fine",
		CustomOptions: map[string]any{keepSourceMeshOptionKey: true},
	}, gpu3060, 12, nil)

	t.Logf("511 fine RTX 3060 12t+keepMesh: t=%d~%dm (%s) ram=%.1f~%.1fGB (%s) disk=%.1f~%.1fGB peak=%.1f~%.1fGB",
		est.MinMinutes, est.MaxMinutes, est.DurationText, est.RamPeakMinGB, est.RamPeakMaxGB, est.RamRisk, est.DiskMinGB, est.DiskMaxGB, est.PeakDiskMinGB, est.PeakDiskMaxGB)

	if est.MaxMinutes < 115 || est.MinMinutes > 123 {
		t.Fatalf("expected duration range to cover ~123m actual, got %d~%dm", est.MinMinutes, est.MaxMinutes)
	}
	if est.RamRisk != "danger" {
		t.Fatalf("expected danger RAM risk on 32GB host (actual spilled 4.9GB to pagefile), got %s (%.1f~%.1fGB)",
			est.RamRisk, est.RamPeakMinGB, est.RamPeakMaxGB)
	}
	if est.RamPeakMaxGB > 50.0 || est.RamPeakMinGB < 30.0 {
		t.Fatalf("expected calibrated RAM peak in realistic 30~50GB window (not old 66~87GB), got %.1f~%.1fGB",
			est.RamPeakMinGB, est.RamPeakMaxGB)
	}
	if est.DiskMinGB > 5.35 || est.DiskMaxGB < 5.35 || est.DiskMaxGB > 10.0 {
		t.Fatalf("expected deliverable disk range to tightly cover 5.35GB (not old 12.8~23.1GB), got %.1f~%.1fGB",
			est.DiskMinGB, est.DiskMaxGB)
	}
}

func TestEstimateVirtualMemoryFallbackGrading(t *testing.T) {
	// 511 standard on 31.3GB physical + 14.5GB pagefile (commitLimit=45.8GB, low CommitAvail=15.5GB):
	// ramMax is slightly above physical (within 1.35x and 0.92*commitLimit) -> warn ("需虚拟内存兜底"), NOT danger!
	hw := config.HardwareProfile{
		CPUCores:      16,
		TotalRAMGB:    31.3,
		CommitLimitGB: 45.8,
		PageFileGB:    14.5,
		CommitAvailGB: 15.5,
		HasGPU:        false,
	}
	in := Input{PhotoCount: 511, Preset: "standard"}
	est := Estimate(in, hw, 15, nil)
	t.Logf("511 std on 31.3G+14.5G: ram=%.1f~%.1fGB risk=%s (%s) rec=%d advice=%s",
		est.RamPeakMinGB, est.RamPeakMaxGB, est.RamRisk, est.RamRiskLabel, est.RecommendedSplit, est.Advice)

	if est.RamPeakMaxGB <= hw.TotalRAMGB {
		t.Fatalf("expected 511 std peak %.1fGB to exceed physical %.1fGB for test premise", est.RamPeakMaxGB, hw.TotalRAMGB)
	}
	if est.RamRisk != "warn" || est.RamRiskLabel != "需虚拟内存兜底" {
		t.Fatalf("expected warn/需虚拟内存兜底 when slightly above physical and inside commit limit (low CommitAvail must NOT force danger), got %s/%s",
			est.RamRisk, est.RamRiskLabel)
	}
	if strings.Contains(est.Advice, "强烈建议") || strings.Contains(est.Advice, "split=250") {
		t.Fatalf("expected mild dynamic advice without 强烈建议 or hardcoded split=250, got %q", est.Advice)
	}
	if est.HostCommitLimitGB != 45.8 || est.HostPageFileGB != 14.5 || est.HostCommitAvailGB != 15.5 {
		t.Fatalf("expected commit/pagefile metadata propagated, got limit=%.1f page=%.1f avail=%.1f",
			est.HostCommitLimitGB, est.HostPageFileGB, est.HostCommitAvailGB)
	}
	// Virtual memory must NOT widen physical-based split recommendation.
	noCommitHW := hw
	noCommitHW.CommitLimitGB = 0
	noCommitHW.PageFileGB = 0
	noCommitHW.CommitAvailGB = 0
	noCommitEst := Estimate(in, noCommitHW, 15, nil)
	if est.RecommendedSplit != noCommitEst.RecommendedSplit || est.SafeChunkSize != noCommitEst.SafeChunkSize {
		t.Fatalf("expected commit limit not to affect split recommendation: with=%d/%d without=%d/%d",
			est.RecommendedSplit, est.SafeChunkSize, noCommitEst.RecommendedSplit, noCommitEst.SafeChunkSize)
	}

	// Exceeding 0.92 * commitLimit should still trigger danger.
	tightCommitHW := hw
	tightCommitHW.CommitLimitGB = 34.0
	tightCommitHW.PageFileGB = 2.7
	tightEst := Estimate(in, tightCommitHW, 15, nil)
	if tightEst.RamRisk != "danger" {
		t.Fatalf("expected danger when ramMax (%.1f) exceeds 0.92*commitLimit (%.1f), got %s/%s",
			tightEst.RamPeakMaxGB, 34.0*0.92, tightEst.RamRisk, tightEst.RamRiskLabel)
	}
	if strings.Contains(tightEst.Advice, "split=250") {
		t.Fatalf("expected danger advice to use dynamic recSplitSize=%d instead of hardcoded split=250, got %q",
			tightEst.RecommendedSplit, tightEst.Advice)
	}

	// Exceeding 1.35 * physical should trigger danger even if pagefile is huge.
	hugePageHW := hw
	hugePageHW.CommitLimitGB = 128.0
	hugePageHW.PageFileGB = 96.7
	fineEst := Estimate(Input{PhotoCount: 511, Preset: "fine"}, hugePageHW, 15, nil)
	if fineEst.RamRisk != "danger" {
		t.Fatalf("expected danger when ramMax (%.1f) exceeds 1.35*physical (%.1f) even with huge pagefile, got %s/%s",
			fineEst.RamPeakMaxGB, 31.3*1.35, fineEst.RamRisk, fineEst.RamRiskLabel)
	}
}
