// 文件说明：第三批数据安全/路径安全回归测试（M16/M18/H5/M6 相关应用层逻辑）。

package main

import (
	"aeromesh/internal/splat"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestClassifyClipShapesRejectsMalformedPolygonPoints(t *testing.T) {
	cf := savedClipFile{Shapes: []clipItem{
		{ID: "bad-keep", Mode: "keep_inside", WGS84Polygon: [][]float64{{1}, {2}, {3}}},
		{ID: "bad-cut", Mode: "cut_inside", WGS84Polygon: [][]float64{{1, 2}, {3, 4}, {5}}},
		{ID: "good", Mode: "keep_inside", WGS84Polygon: [][]float64{{0, 0}, {1, 0}, {1, 1}}},
	}}
	keeps, cuts, spatial := classifyClipShapes(cf)
	if len(keeps) != 1 || keeps[0].ID != "good" || len(cuts) != 0 || len(spatial) != 0 {
		t.Fatalf("expected only valid polygon kept, got keeps=%+v cuts=%+v spatial=%+v", keeps, cuts, spatial)
	}
	if area := estimatePolygonAreaSqM([][]float64{{1}, {2}, {3}}); area != 0 {
		t.Fatalf("expected malformed polygon area 0 without panic, got %v", area)
	}
}

func TestStageSplatImagesBlocksTraversalAndOverwrite(t *testing.T) {
	root := t.TempDir()
	photoDir := filepath.Join(root, "photos")
	imagesDir := filepath.Join(root, "work", "images")
	if err := os.MkdirAll(photoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(photoDir, "a.jpg"), []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}

	// ../a.jpg 只能落到 imagesDir 内部，不得写到上级目录
	rec := splat.Reconstruction{Shots: map[string]splat.Shot{"../a.jpg": {}}}
	if err := stageSplatImages(context.Background(), rec, photoDir, imagesDir); err != nil {
		t.Fatalf("stageSplatImages failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(imagesDir, "a.jpg")); err != nil {
		t.Fatalf("expected photo staged inside imagesDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "work", "a.jpg")); err == nil {
		t.Fatal("traversal shot name must not write outside imagesDir")
	}

	// 目标已存在时拒绝静默覆盖
	if err := stageSplatImages(context.Background(), rec, photoDir, imagesDir); err == nil {
		t.Fatal("expected existing dst rejected")
	}

	// 纯 ".." 非法影像名直接拒绝
	badRec := splat.Reconstruction{Shots: map[string]splat.Shot{"..": {}}}
	if err := stageSplatImages(context.Background(), badRec, photoDir, filepath.Join(root, "work2", "images")); err == nil {
		t.Fatal("expected illegal shot name rejected")
	}
}
