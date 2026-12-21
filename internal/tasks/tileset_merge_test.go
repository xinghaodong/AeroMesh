package tasks

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestMergeSubmodelTilesetsWithRootContent(t *testing.T) {
	tmp := t.TempDir()
	transform := []float64{
		1, 0, 0, 0,
		0, 1, 0, 0,
		0, 0, 1, 0,
		100, 200, 300, 1,
	}

	writeSub := func(name string, cx float64) {
		modelDir := filepath.Join(tmp, "submodels", name, "3d_tiles", "model")
		if err := os.MkdirAll(filepath.Join(modelDir, "LOD-0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(modelDir, ".temp"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "root.glb"), []byte("glb-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "LOD-0", "tile.glb"), []byte("lod-"+name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, ".temp", "ignored.tmp"), []byte("tmp"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := map[string]any{
			"asset":          map[string]any{"version": "1.1"},
			"geometricError": 100.0,
			"root": map[string]any{
				"transform":      transform,
				"geometricError": 100.0,
				"refine":         "REPLACE",
				"boundingVolume": map[string]any{
					"box": []float64{cx, 0, 0, 10, 0, 0, 0, 10, 0, 0, 0, 5},
				},
				"content": map[string]any{"uri": "root.glb"},
				"children": []any{
					map[string]any{
						"geometricError": 10.0,
						"content":        map[string]any{"uri": "LOD-0/tile.glb"},
					},
				},
			},
		}
		data, err := json.Marshal(ts)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "tileset.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	writeSub("submodel_0000", 0)
	writeSub("submodel_0001", 20)

	res, err := MergeSubmodelTilesetsIfNeeded(tmp)
	if err != nil {
		t.Fatalf("MergeSubmodelTilesetsIfNeeded failed: %v", err)
	}
	if res == nil || res.SubmodelCount != 2 || res.ChildCount != 2 {
		t.Fatalf("unexpected merge result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(tmp, "3d_tiles", "model", "submodel_0000", ".temp")); !os.IsNotExist(err) {
		t.Fatalf("expected .temp directory to be skipped")
	}
	if _, err := os.Stat(filepath.Join(tmp, "3d_tiles", "model", "submodel_0000", "root.glb")); err != nil {
		t.Fatalf("expected root.glb linked: %v", err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "3d_tiles", "model", "submodel_0001", "LOD-0", "tile.glb")); err != nil {
		t.Fatalf("expected LOD-0/tile.glb linked: %v", err)
	}

	raw, err := os.ReadFile(res.TilesetPath)
	if err != nil {
		t.Fatal(err)
	}
	var merged map[string]any
	if err := json.Unmarshal(raw, &merged); err != nil {
		t.Fatal(err)
	}
	root := merged["root"].(map[string]any)
	if root["refine"] != "ADD" {
		t.Fatalf("expected root refine ADD, got %v", root["refine"])
	}
	children := root["children"].([]any)
	c0 := children[0].(map[string]any)
	if c0["refine"] != "REPLACE" {
		t.Fatalf("expected child refine REPLACE, got %v", c0["refine"])
	}
	if uri := c0["content"].(map[string]any)["uri"]; uri != "submodel_0000/root.glb" {
		t.Fatalf("unexpected c0 uri: %v", uri)
	}
	nested := c0["children"].([]any)[0].(map[string]any)
	if uri := nested["content"].(map[string]any)["uri"]; uri != "submodel_0000/LOD-0/tile.glb" {
		t.Fatalf("unexpected nested uri: %v", uri)
	}
	box := asFloatSlice(root["boundingVolume"].(map[string]any)["box"], 12)
	if box == nil || box[0] != 110 || box[3] != 20 {
		t.Fatalf("unexpected merged world bounding box: %v", box)
	}

	// Idempotent second call
	res2, err := MergeSubmodelTilesetsIfNeeded(tmp)
	if err != nil || res2 != nil {
		t.Fatalf("expected idempotent no-op, got res=%+v err=%v", res2, err)
	}
}

func TestMergeSubmodelTilesetsFlattenedSameTransform(t *testing.T) {
	tmp := t.TempDir()
	transform := []float64{
		1, 0, 0, 0,
		0, 1, 0, 0,
		0, 0, 1, 0,
		10, 20, 30, 1,
	}
	for _, name := range []string{"submodel_0000", "submodel_0001"} {
		modelDir := filepath.Join(tmp, "submodels", name, "3d_tiles", "model")
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "a.glb"), []byte("a"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := map[string]any{
			"asset":          map[string]any{"version": "1.1"},
			"geometricError": 120.0,
			"root": map[string]any{
				"transform":      transform,
				"geometricError": 120.0,
				"boundingVolume": map[string]any{
					"box": []float64{0, 0, 0, 5, 0, 0, 0, 5, 0, 0, 0, 5},
				},
				"children": []any{
					map[string]any{"content": map[string]any{"uri": "a.glb"}},
				},
			},
		}
		data, _ := json.Marshal(ts)
		if err := os.WriteFile(filepath.Join(modelDir, "tileset.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	res, err := MergeSubmodelTilesetsIfNeeded(tmp)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(res.TilesetPath)
	var merged map[string]any
	_ = json.Unmarshal(raw, &merged)
	root := merged["root"].(map[string]any)
	if root["transform"] == nil {
		t.Fatalf("expected shared transform preserved at root")
	}
	children := root["children"].([]any)
	if len(children) != 2 {
		t.Fatalf("expected 2 flattened children, got %d", len(children))
	}
	if uri := children[1].(map[string]any)["content"].(map[string]any)["uri"]; uri != "submodel_0001/a.glb" {
		t.Fatalf("unexpected flattened uri: %v", uri)
	}
}
