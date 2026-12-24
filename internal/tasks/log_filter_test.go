package tasks

import (
	"fmt"
	"testing"
	"time"
)

func TestUILogLimiterAndFastPresetGuard(t *testing.T) {
	lim := newUILogLimiter()
	lim.emitMinGap = 1e12 // isolate count-based sampling deterministically

	kept := 0
	for i := 0; i < 600; i++ {
		if (i+1)%lim.emitEveryN == 0 {
			// Simulate >=1s elapsed so count-based gate allows the sampled line
			lim.lastEmitAt = time.Now().Add(-2 * time.Second)
		}
		if lim.Allow(fmt.Sprintf(`{"stage":"tiling","done":%d,"total":4564,"percent":10}`, i)) {
			kept++
		}
	}
	// First line + every 200th line (200, 400, 600) -> 4 lines out of 600
	if kept != 4 {
		t.Fatalf("expected 4 sampled tiling lines out of 600, got %d", kept)
	}

	// Real Obj2Tiles high-frequency lines observed in 974-photo benchmark must be recognized and throttled.
	noise := newUILogLimiter()
	noise.emitMinGap = 1e12
	noiseSamples := []string{
		` -> [LOD-0-Mesh-3/3351] Writing Tile 'Mesh-XR-YR' (78v, 100f)`,
		`	Working on atlas 1 0%... `,
		` -> Converting to glb 'D:\tmp\tile_1.obj'`,
		` ?> [LOD-0-Mesh-3/3351] Simplified`,
	}
	noiseKept := 0
	for i := 0; i < 40; i++ {
		if noise.Allow(noiseSamples[i%len(noiseSamples)]) {
			noiseKept++
		}
	}
	if noiseKept != 1 {
		t.Fatalf("expected real Obj2Tiles burst lines to be throttled to 1/40, got %d", noiseKept)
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
