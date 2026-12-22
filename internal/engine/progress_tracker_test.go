package engine

import "testing"

func TestProgressTrackerNormalMode(t *testing.T) {
	tr := NewProgressTracker()

	// Normal mode always runs no-op split & merge stages before opensfm; must NOT jump to 85%!
	tr.ObserveLog("[INFO] Running dataset stage")
	tr.ObserveLog("[INFO] Running split stage")
	tr.ObserveLog("[INFO] Normal dataset, will process all at once.")
	upd, _ := tr.ObserveLog("[INFO] Running merge stage")
	if upd.IsSplit || upd.Percent >= 50 || upd.Stage == "合并分块成果" {
		t.Fatalf("normal mode no-op merge stage must NOT trigger split merge 85%%, got %+v", upd)
	}
	tr.ObserveLog("[INFO] Normal dataset, nothing to merge.")

	upd, ok := tr.ObserveLog("[INFO] Running opensfm stage")
	if !ok || upd.IsSplit || upd.Percent != 15 || upd.Stage != "特征提取与空三解算" {
		t.Fatalf("unexpected normal stage update: ok=%v upd=%+v", ok, upd)
	}

	upd, ok = tr.ObserveUDP(42.5)
	if !ok || upd.Percent != 42.5 {
		t.Fatalf("expected UDP progress 42.5, got ok=%v upd=%+v", ok, upd)
	}

	upd, ok = tr.ObserveLog("[INFO] Running odm_meshing stage")
	if !ok || upd.Percent != 60 || upd.Stage != "三维网格构建" {
		t.Fatalf("expected meshing 60, got ok=%v upd=%+v", ok, upd)
	}

	// UDP 100 should be capped at 99 until process exits cleanly.
	upd, ok = tr.ObserveUDP(100)
	if !ok || upd.Percent != 99 {
		t.Fatalf("expected UDP 100 capped at 99, got ok=%v upd=%+v", ok, upd)
	}
}

func TestProgressTrackerSplitModeWeighted(t *testing.T) {
	tr := NewProgressTracker()

	tr.ObserveLog("[INFO] Running dataset stage")
	tr.ObserveLog("[INFO] Running split stage")
	upd, ok := tr.ObserveLog("[INFO] Dataset has been split into 2 submodels. Reconstructing each submodel...")
	if !ok || !upd.IsSplit || upd.SubmodelTotal != 2 || upd.Stage != "子块稀疏重建" {
		t.Fatalf("unexpected split init: ok=%v upd=%+v", ok, upd)
	}

	// Parent UDP 55% during pre-submodel maps to 15%.
	upd, ok = tr.ObserveUDP(55)
	if !ok || upd.Percent != 15 {
		t.Fatalf("expected pre-submodel UDP 55 -> 15, got ok=%v upd=%+v", ok, upd)
	}

	// Enter submodel 1
	upd, ok = tr.ObserveLog("[INFO] Processing submodel_0000")
	if !ok || upd.SubmodelIndex != 1 || upd.SubmodelTotal != 2 || upd.SubmodelProgress != 0 || upd.Percent != 15 {
		t.Fatalf("unexpected submodel 1 start: ok=%v upd=%+v", ok, upd)
	}

	// Submodel 1 always runs no-op split & merge stages in ODMApp; must NOT jump to 85%!
	tr.ObserveLog("[INFO] Running dataset stage")
	tr.ObserveLog("[INFO] Running split stage")
	tr.ObserveLog("[INFO] Normal dataset, will process all at once.")
	upd, _ = tr.ObserveLog("[INFO] Running merge stage")
	if upd.Percent >= 50 || upd.Stage == "合并分块成果" {
		t.Fatalf("submodel no-op merge stage must NOT trigger parent merge 85%%, got %+v", upd)
	}
	tr.ObserveLog("[INFO] Normal dataset, nothing to merge.")

	// Submodel 1 reaches odm_postprocess (98% within submodel 1 -> 15 + 70*(0 + 0.98)/2 = 49.3%)
	upd, ok = tr.ObserveLog("[INFO] Running odm_postprocess stage")
	if !ok || upd.Percent >= 60 || upd.Percent < 48 || upd.SubmodelProgress != 98 {
		t.Fatalf("submodel 1 must NOT pin overall at 96/98%%, got ok=%v upd=%+v", ok, upd)
	}
	// Submodel 1 finishes
	upd, ok = tr.ObserveLog("[INFO] No more stages to run")
	if !ok || upd.Percent != 50 {
		t.Fatalf("expected submodel 1 completion at 50%%, got ok=%v upd=%+v", ok, upd)
	}

	// Enter submodel 2: submodel progress resets to 0, overall stays monotonic at 50%
	upd, ok = tr.ObserveLog("[INFO] Processing submodel_0001")
	if !ok || upd.SubmodelIndex != 2 || upd.SubmodelProgress != 0 || upd.Percent != 50 {
		t.Fatalf("unexpected submodel 2 start: ok=%v upd=%+v", ok, upd)
	}
	// Submodel 2 no-op merge stage must also be ignored
	tr.ObserveLog("[INFO] Running merge stage")

	// Submodel 2 reaches openmvs (35% within submodel 2 -> 15 + 70*(1 + 0.35)/2 = 62.25 -> 62.3%)
	upd, ok = tr.ObserveLog("[INFO] Running openmvs stage")
	if !ok || upd.Stage != "稠密点云重建" || upd.SubmodelProgress != 35 || upd.Percent < 62 || upd.Percent > 63 {
		t.Fatalf("unexpected submodel 2 openmvs: ok=%v upd=%+v", ok, upd)
	}
	// Submodel 2 finishes -> 85%
	upd, ok = tr.ObserveLog("[INFO] No more stages to run")
	if !ok || upd.Percent != 85 {
		t.Fatalf("expected submodel 2 completion at 85%%, got ok=%v upd=%+v", ok, upd)
	}

	// Now parent enters real merge stage
	upd, ok = tr.ObserveLog("[INFO] Running merge stage")
	if !ok || upd.Percent != 85 || upd.Stage != "合并分块成果" || upd.SubmodelIndex != 0 {
		t.Fatalf("unexpected merge start: ok=%v upd=%+v", ok, upd)
	}

	upd, ok = tr.ObserveLog("[INFO] Merging DSMs")
	if !ok || upd.Percent != 94 || upd.Stage != "合并数字表面模型 (DSM)" {
		t.Fatalf("unexpected merge DSM: ok=%v upd=%+v", ok, upd)
	}
}

func TestProgressTrackerSplitSkippedSubmodel(t *testing.T) {
	tr := NewProgressTracker()
	tr.ObserveLog("[INFO] Dataset has been split into 3 submodels. Reconstructing each submodel...")
	upd, ok := tr.ObserveLog("[WARNING] Submodel submodel_0002 does not have an aligned reconstruction (foo). Skipping.")
	if !ok || upd.SubmodelTotal != 2 {
		t.Fatalf("expected submodelTotal decremented to 2, got ok=%v upd=%+v", ok, upd)
	}
}

func TestProgressTrackerSplitUnknownTotalIndeterminate(t *testing.T) {
	tr := NewProgressTracker()
	upd, ok := tr.ObserveLog("[INFO] Processing submodel_0000")
	if !ok || !upd.IsSplit || !upd.ProgressIndeterminate {
		t.Fatalf("expected ProgressIndeterminate=true when total unknown, got ok=%v upd=%+v", ok, upd)
	}
	upd, ok = tr.ObserveLog("[INFO] Running odm_meshing stage")
	if !ok || !upd.ProgressIndeterminate || upd.SubmodelProgress != 58 || upd.Stage != "三维网格构建" {
		t.Fatalf("expected submodel stage with indeterminate overall, got ok=%v upd=%+v", ok, upd)
	}
}
