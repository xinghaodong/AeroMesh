package tasks

import (
	"aeromesh/internal/nodeodx"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBuildOptionsCatalogAndSplitPreset(t *testing.T) {
	raw := append(FallbackRawOptions(),
		nodeodx.OptionSpec{Name: "max-concurrency", Type: "int", Value: "4", Domain: "positive integer"},
		nodeodx.OptionSpec{Name: "project-path", Type: "string", Value: "", Domain: "path"},
		nodeodx.OptionSpec{Name: "gcp", Type: "string", Value: "", Domain: "path"},
	)

	catalog := BuildOptionsCatalog(raw, "live")
	if catalog.Source != "live" || len(catalog.Groups) != 6 {
		t.Fatalf("unexpected catalog metadata: source=%s groups=%d", catalog.Source, len(catalog.Groups))
	}
	for _, item := range catalog.Options {
		if BlockedOptionNames[item.Name] {
			t.Fatalf("blocked option %q leaked into catalog", item.Name)
		}
	}

	split := catalog.PresetDefaults["split"]
	if split["split"] != 250 || split["split-overlap"] != 150 || split["merge"] != "all" || split["optimize-disk-space"] != true {
		t.Fatalf("unexpected split preset defaults: %+v", split)
	}
	fine := catalog.PresetDefaults["fine"]
	if fine["feature-quality"] != "high" || fine["pc-quality"] != "medium" || fine["mesh-octree-depth"] != 11 || fine["mesh-size"] != 500000 {
		t.Fatalf("unexpected fine preset defaults: %+v", fine)
	}
}

func TestValidateAndMergeOptions(t *testing.T) {
	schema := EnrichOptions(FallbackRawOptions())

	// Blocked options must be rejected.
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"max-concurrency": 16}, schema); err == nil {
		t.Fatal("expected error for blocked option max-concurrency")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"project-path": "C:/evil"}, schema); err == nil {
		t.Fatal("expected error for blocked option project-path")
	}

	// Range, integer, enum, and GeoJSON checks.
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"mesh-octree-depth": 15}, schema); err == nil {
		t.Fatal("expected error for mesh-octree-depth > 14")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"mesh-size": 500000000000000}, schema); err == nil {
		t.Fatal("expected error for absurd mesh-size")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"orthophoto-resolution": 1000000000}, schema); err == nil {
		t.Fatal("expected error for absurd orthophoto-resolution")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"split": 250.5}, schema); err == nil {
		t.Fatal("expected error for non-integer split")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"pc-quality": "invalid"}, schema); err == nil {
		t.Fatal("expected error for invalid pc-quality enum")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"boundary": "not-json"}, schema); err == nil {
		t.Fatal("expected error for invalid GeoJSON boundary")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"boundary": `{"type":"Polygon","coordinates":[]}`}, schema); err == nil {
		t.Fatal("expected error for empty Polygon boundary")
	}
	if _, _, err := ValidateAndMergeOptions("standard", 8, map[string]any{"boundary": `{"type":"Polygon","coordinates":[[[512345,2543210],[512445,2543210],[512445,2543310],[512345,2543210]]]}`}, schema); err == nil {
		t.Fatal("expected error for projected coordinate boundary")
	}

	validBoundary := `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.001,23.0],[113.001,23.001],[113.0,23.001],[113.0,23.0]]]}`
	// Valid override merges onto split preset while keeping max-concurrency authoritative.
	merged, clean, err := ValidateAndMergeOptions("split", 12, map[string]any{
		"split":        300,
		"pc-quality":   "medium",
		"skip-report":  true,
		"mesh-size":    "250000",
		"boundary":     validBoundary,
	}, schema)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if clean["split"] != 300 || clean["mesh-size"] != 250000 || clean["skip-report"] != true {
		t.Fatalf("unexpected normalized overrides: %+v", clean)
	}
	bNorm, ok := clean["boundary"].(string)
	if !ok || bNorm == "" {
		t.Fatalf("expected normalized boundary string, got %#v", clean["boundary"])
	}
	got := map[string]any{}
	for _, o := range merged {
		got[o.Name] = o.Value
	}
	if got["max-concurrency"] != 12 {
		t.Fatalf("expected host max-concurrency=12, got %v", got["max-concurrency"])
	}
	if got["split"] != 300 || got["split-overlap"] != 150 || got["pc-quality"] != "medium" {
		t.Fatalf("unexpected merged options: %+v", got)
	}
}

func TestManagerEnqueueWithOptionsSendsOverrides(t *testing.T) {
	workDir := t.TempDir()
	var receivedOpts []nodeodx.TaskOption

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/init":
			if err := json.Unmarshal([]byte(r.FormValue("options")), &receivedOpts); err != nil {
				t.Errorf("invalid options json: %v", err)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "node-split"})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/upload/node-split":
			_ = json.NewEncoder(w).Encode(map[string]bool{"success": true})
		case r.Method == http.MethodPost && r.URL.Path == "/task/new/commit/node-split":
			_ = json.NewEncoder(w).Encode(map[string]string{"uuid": "node-split"})
		case r.Method == http.MethodGet && r.URL.Path == "/task/node-split/info":
			_ = json.NewEncoder(w).Encode(nodeodx.TaskInfo{UUID: "node-split", Progress: 100, Status: nodeodx.TaskStatus{Code: 40}})
		case r.Method == http.MethodGet && r.URL.Path == "/task/node-split/output":
			_ = json.NewEncoder(w).Encode([]string{"done"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	photoDir := filepath.Join(workDir, "photos")
	_ = os.MkdirAll(photoDir, 0o755)
	img := filepath.Join(photoDir, "1.jpg")
	_ = os.WriteFile(img, []byte("jpg"), 0o644)

	mgr := NewManager(workDir, &spySink{})
	client := nodeodx.NewClient(srv.URL, "")
	schema := EnrichOptions(FallbackRawOptions())
	rec, err := mgr.EnqueueWithOptions(client, "分块测试", photoDir, "split", []string{img}, 10, map[string]any{
		"split":        180,
		"split-overlap": 120,
	}, schema)
	if err != nil {
		t.Fatalf("EnqueueWithOptions failed: %v", err)
	}
	if rec.Preset != "split" || rec.CustomOptions["split"] != 180 {
		t.Fatalf("unexpected task record: %+v", rec)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(receivedOpts) > 0 {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(receivedOpts) == 0 {
		t.Fatal("timed out waiting for /task/new/init options")
	}
	got := map[string]any{}
	for _, o := range receivedOpts {
		got[o.Name] = o.Value
	}
	if got["split"] != float64(180) || got["split-overlap"] != float64(120) || got["max-concurrency"] != float64(10) {
		t.Fatalf("unexpected submitted options: %+v", got)
	}
}

func TestKeepSourceMeshOptionExcludedFromODX(t *testing.T) {
	schema := EnrichOptions(FallbackRawOptions())
	merged, clean, err := ValidateAndMergeOptions("standard", 8, map[string]any{
		KeepSourceMeshOptionKey: true,
	}, schema)
	if err != nil {
		t.Fatalf("ValidateAndMergeOptions failed: %v", err)
	}
	if !ExtractKeepSourceMesh(clean) {
		t.Fatalf("expected KeepSourceMesh true in clean options, got %+v", clean)
	}
	for _, opt := range merged {
		if opt.Name == KeepSourceMeshOptionKey {
			t.Fatalf("host-only flag %q must not be forwarded to ODX", KeepSourceMeshOptionKey)
		}
	}
	// false should not pollute clean map
	_, cleanFalse, err := ValidateAndMergeOptions("standard", 8, map[string]any{
		KeepSourceMeshOptionKey: false,
	}, schema)
	if err != nil {
		t.Fatalf("unexpected error for false: %v", err)
	}
	if ExtractKeepSourceMesh(cleanFalse) {
		t.Fatalf("expected false, got %+v", cleanFalse)
	}
}

func TestFilterUnsupportedExtendedForLegacyEngine(t *testing.T) {
	legacySchema := []OptionSchemaItem{
		{Name: "3d-tiles", Type: "bool"},
		{Name: "pc-quality", Type: "enum", Choices: []string{"low", "medium"}},
	}
	opts, _, err := ValidateAndMergeOptions("fine", 8, nil, legacySchema)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, o := range opts {
		if optionalExtendedOptions[o.Name] {
			t.Fatalf("expected extended option %q to be filtered for legacy engine", o.Name)
		}
	}

	modernSchema := EnrichOptions(FallbackRawOptions())
	modernOpts, _, err := ValidateAndMergeOptions("fine", 8, nil, modernSchema)
	if err != nil {
		t.Fatalf("unexpected error for modern schema: %v", err)
	}
	found := map[string]any{}
	for _, o := range modernOpts {
		found[o.Name] = o.Value
	}
	if found["3d-tiles-leaf"] != 16 || found["3d-tiles-max-finest"] != 8 || found["3d-tiles-max-texture-size"] != 2048 {
		t.Fatalf("expected fine 3D Tiles options, got: leaf=%v finest=%v tex=%v",
			found["3d-tiles-leaf"], found["3d-tiles-max-finest"], found["3d-tiles-max-texture-size"])
	}
}
