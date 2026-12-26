package main

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSuggestUniqueCropOutName(t *testing.T) {
	parent := t.TempDir()
	taskDir := filepath.Join(parent, "task-abc")
	if err := os.MkdirAll(taskDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := suggestUniqueCropOutName(taskDir); got != "task-abc-cropped" {
		t.Fatalf("expected task-abc-cropped, got %q", got)
	}
	if err := os.MkdirAll(filepath.Join(parent, "task-abc-cropped"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := suggestUniqueCropOutName(taskDir); got != "task-abc-cropped-2" {
		t.Fatalf("expected task-abc-cropped-2, got %q", got)
	}
}

func TestSanitizeCropOutName(t *testing.T) {
	taskDir := `E:\AeroMesh\workspace\data\task-123`
	got, err := sanitizeCropOutName("", taskDir)
	if err != nil || got != "task-123-cropped" {
		t.Fatalf("expected default task-123-cropped, got %q err=%v", got, err)
	}
	if _, err := sanitizeCropOutName("task-123", taskDir); err == nil {
		t.Fatal("expected error when outName equals source task dir")
	}
	if _, err := sanitizeCropOutName(`..\escape`, taskDir); err == nil {
		t.Fatal("expected error for path traversal name")
	}
}

func TestBuildCutlineGeoJSONAndArea(t *testing.T) {
	item := clipItem{
		Name: "保留框 1",
		Mode: "keep_inside",
		WGS84Polygon: [][]float64{
			{-93.4160, 45.0350, 275},
			{-93.4150, 45.0350, 275},
			{-93.4150, 45.0359, 275},
			{-93.4160, 45.0359, 275},
		},
	}
	gj, err := buildCutlineGeoJSON(item)
	if err != nil {
		t.Fatalf("buildCutlineGeoJSON failed: %v", err)
	}
	if !strings.Contains(gj, `"FeatureCollection"`) || !strings.Contains(gj, `"Polygon"`) {
		t.Fatalf("unexpected geojson: %s", gj)
	}
	area := estimatePolygonAreaSqM(item.WGS84Polygon)
	// ~78.7m x ~100m ≈ 7870 m²
	if area < 7000 || area > 9000 || math.IsNaN(area) {
		t.Fatalf("unexpected polygon area: %.1f m²", area)
	}
}

func TestActiveClipShapesFiltersHiddenAndInvalid(t *testing.T) {
	hidden := false
	shown := true
	cf := savedClipFile{
		Shapes: []clipItem{
			{Mode: "keep_inside", Visible: &shown, WGS84Polygon: [][]float64{{0, 0}, {1, 0}, {1, 1}}},
			{Mode: "cut_inside", Visible: &hidden, WGS84Polygon: [][]float64{{0, 0}, {1, 0}, {1, 1}}},
			{Mode: "cut_inside", Visible: nil, WGS84Polygon: [][]float64{{0, 0}, {1, 0}}},
		},
	}
	keeps, cuts := activeClipShapes(cf)
	if len(keeps) != 1 || len(cuts) != 0 {
		t.Fatalf("expected 1 keep and 0 cuts, got keeps=%d cuts=%d", len(keeps), len(cuts))
	}
}
