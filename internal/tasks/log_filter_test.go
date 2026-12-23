package tasks

import (
	"fmt"
	"testing"
)

func TestUILogLimiterAndFastPresetGuard(t *testing.T) {
	lim := newUILogLimiter()
	lim.emitMinGap = 1e12 // isolate count-based sampling deterministically

	kept := 0
	for i := 0; i < 200; i++ {
		if lim.Allow(fmt.Sprintf(`{"stage":"tiling","done":%d,"total":4564,"percent":10}`, i)) {
			kept++
		}
	}
	// First line + every 50th line (50, 100, 150, 200) -> 5 lines out of 200
	if kept != 5 {
		t.Fatalf("expected 5 sampled tiling lines out of 200, got %d", kept)
	}

	// Important lines must ALWAYS pass through
	for _, msg := range []string{
		"[INFO] Finished odm_postprocess stage",
		"[WARN] OpenMVS failed with GPU",
		"[ERROR] Child returned 1",
		"[AeroMesh] 三维重建已完成",
	} {
		if !lim.Allow(msg) {
			t.Fatalf("expected critical line to pass: %q", msg)
		}
	}

	// Fast preset must skip orthophoto & 2.5D mesh/texturing; other presets must remain untouched.
	hasOpt := func(preset, name string) bool {
		for _, o := range PresetOptions(preset, 8) {
			if o.Name == name {
				if b, ok := o.Value.(bool); ok && b {
					return true
				}
			}
		}
		return false
	}
	if !hasOpt("fast", "skip-orthophoto") || !hasOpt("fast", "use-3dmesh") {
		t.Fatalf("expected fast preset to enable skip-orthophoto and use-3dmesh")
	}
	for _, other := range []string{"standard", "fine", "split"} {
		if hasOpt(other, "skip-orthophoto") || hasOpt(other, "use-3dmesh") {
			t.Fatalf("preset %s must NOT enable skip-orthophoto or use-3dmesh", other)
		}
	}
}
