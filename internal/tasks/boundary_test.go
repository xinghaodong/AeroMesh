// 文件说明：boundary.go 单元测试。
// 核心职责：验证 GeoJSON（FeatureCollection/Feature/Polygon）与 KML 的规范化输出、各类非法输入拦截、自相交检测及边界落盘逻辑。

package tasks

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAndValidateBoundaryFormatsAndNormalize(t *testing.T) {
	// 约 111m x 111m 的正方形（113°E, 23°N 附近，面积约 11300 m² ≈ 17 亩）
	poly := `{"type":"Polygon","coordinates":[[[113.0,23.0,10],[113.001,23.0,12],[113.001,23.001,15],[113.0,23.001,11],[113.0,23.0,10]]]}`
	feat := `{"type":"Feature","properties":{"name":"test"},"geometry":` + poly + `}`
	fc := `{"type":"FeatureCollection","features":[` + feat + `]}`

	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"Polygon", poly},
		{"Feature", feat},
		{"FeatureCollection", fc},
	} {
		t.Run(tc.name, func(t *testing.T) {
			norm, info, err := ParseAndValidateBoundary(tc.raw)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if info.VertexCount != 4 {
				t.Fatalf("expected 4 vertices, got %d", info.VertexCount)
			}
			if info.AreaSqM < 10000 || info.AreaSqM > 13000 {
				t.Fatalf("unexpected areaSqM: %.2f", info.AreaSqM)
			}
			if math.Abs(info.AreaMu-info.AreaSqM/(2000.0/3.0)) > 1e-6 {
				t.Fatalf("unexpected areaMu: %.6f for areaSqM %.2f", info.AreaMu, info.AreaSqM)
			}
			if info.HasInnerRings {
				t.Fatal("expected HasInnerRings=false")
			}

			var parsed geoJSONFeatureCollection
			if err := json.Unmarshal([]byte(norm), &parsed); err != nil {
				t.Fatalf("normalized JSON unmarshal failed: %v", err)
			}
			if parsed.Type != "FeatureCollection" || parsed.CRS.Properties["name"] != crs84Name {
				t.Fatalf("unexpected CRS84 header: %+v", parsed)
			}
			if len(parsed.Features) != 1 || parsed.Features[0].Geometry.Type != "Polygon" {
				t.Fatalf("expected single Polygon feature, got %+v", parsed.Features)
			}
			if len(parsed.Features[0].Geometry.Coordinates[0]) != 5 {
				t.Fatalf("expected closed ring with 5 points, got %d", len(parsed.Features[0].Geometry.Coordinates[0]))
			}
		})
	}
}

func TestParseAndValidateBoundaryInnerRings(t *testing.T) {
	raw := `{
		"type": "Polygon",
		"coordinates": [
			[[113.0,23.0],[113.01,23.0],[113.01,23.01],[113.0,23.01],[113.0,23.0]],
			[[113.002,23.002],[113.004,23.002],[113.004,23.004],[113.002,23.004],[113.002,23.002]]
		]
	}`
	_, info, err := ParseAndValidateBoundary(raw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !info.HasInnerRings {
		t.Fatal("expected HasInnerRings=true")
	}
	if len(info.Warnings) == 0 || !strings.Contains(info.Warnings[0], "内洞") {
		t.Fatalf("expected inner ring warning, got %+v", info.Warnings)
	}
}

func TestParseAndValidateBoundaryRejections(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		errContains string
	}{
		{"空内容", "   ", "为空"},
		{"非法JSON", "{not-json", "合法"},
		{"MultiPolygon", `{"type":"MultiPolygon","coordinates":[]}`, "MultiPolygon"},
		{"Point", `{"type":"Point","coordinates":[113,23]}`, "不支持"},
		{"LineString", `{"type":"LineString","coordinates":[[113,23],[113.1,23.1]]}`, "不支持"},
		{"空FeatureCollection", `{"type":"FeatureCollection","features":[]}`, "不包含任何要素"},
		{"多要素FeatureCollection", `{"type":"FeatureCollection","features":[{"type":"Feature","geometry":{"type":"Polygon","coordinates":[[[113,23],[113.01,23],[113.01,23.01],[113,23]]]}},{"type":"Feature","geometry":{"type":"Polygon","coordinates":[[[114,23],[114.01,23],[114.01,23.01],[114,23]]]}}]}`, "2 个要素"},
		{"空环", `{"type":"Polygon","coordinates":[[]]}`, "为空"},
		{"投影米制坐标", `{"type":"Polygon","coordinates":[[[512345,2543210],[512445,2543210],[512445,2543310],[512345,2543310],[512345,2543210]]]}`, "WGS84"},
		{"未闭合", `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.001,23.0],[113.001,23.001],[113.0,23.001]]]}`, "未闭合"},
		{"重复点后不足3顶点", `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.0,23.0],[113.001,23.0],[113.0,23.0]]]}`, "独立顶点"},
		{"面积过小", `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.000005,23.0],[113.000005,23.000005],[113.0,23.000005],[113.0,23.0]]]}`, "面积过小"},
		{"自相交蝴蝶结", `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.002,23.002],[113.002,23.0],[113.0,23.002],[113.0,23.0]]]}`, "自相交"},
		{"尾随垃圾", `{"type":"Polygon","coordinates":[[[113,23],[113.001,23],[113.001,23.001],[113,23]]]} 123`, "多余"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := ParseAndValidateBoundary(tc.raw)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.errContains)
			}
			if !strings.Contains(err.Error(), tc.errContains) {
				t.Fatalf("expected error containing %q, got %q", tc.errContains, err.Error())
			}
		})
	}
}

func TestParseKMLBoundary(t *testing.T) {
	kml := `<?xml version="1.0" encoding="UTF-8"?>
<kml xmlns="http://www.opengis.net/kml/2.2">
  <Document>
    <Placemark>
      <Polygon>
        <outerBoundaryIs>
          <LinearRing>
            <coordinates>
              113.0,23.0,50
              113.002,23.0,50
              113.002,23.002,50
              113.0,23.002,50
              113.0,23.0,50
            </coordinates>
          </LinearRing>
        </outerBoundaryIs>
        <innerBoundaryIs>
          <LinearRing>
            <coordinates>
              113.0005,23.0005 113.001,23.0005 113.001,23.001 113.0005,23.0005
            </coordinates>
          </LinearRing>
        </innerBoundaryIs>
      </Polygon>
    </Placemark>
  </Document>
</kml>`
	norm, info, err := ParseKMLBoundary([]byte(kml))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if info.VertexCount != 4 || !info.HasInnerRings || !strings.Contains(norm, crs84Name) {
		t.Fatalf("unexpected KML parse result: info=%+v norm=%s", info, norm)
	}

	multiKML := `<kml><Document><Polygon><outerBoundaryIs><LinearRing><coordinates>113,23 113.01,23 113.01,23.01 113,23</coordinates></LinearRing></outerBoundaryIs></Polygon><Polygon><outerBoundaryIs><LinearRing><coordinates>114,23 114.01,23 114.01,23.01 114,23</coordinates></LinearRing></outerBoundaryIs></Polygon></Document></kml>`
	if _, _, err := ParseKMLBoundary([]byte(multiKML)); err == nil || !strings.Contains(err.Error(), "多个 Polygon") {
		t.Fatalf("expected multi-Polygon error, got %v", err)
	}
}

func TestSaveTaskBoundaryAtomic(t *testing.T) {
	dir := t.TempDir()
	raw := `{"type":"Polygon","coordinates":[[[113.0,23.0],[113.001,23.0],[113.001,23.001],[113.0,23.001],[113.0,23.0]]]}`
	if err := SaveTaskBoundary(dir, raw); err != nil {
		t.Fatalf("SaveTaskBoundary failed: %v", err)
	}
	saved, err := os.ReadFile(filepath.Join(dir, "boundary.geojson"))
	if err != nil {
		t.Fatalf("read saved boundary.geojson failed: %v", err)
	}
	if !strings.Contains(string(saved), crs84Name) {
		t.Fatalf("expected normalized CRS84 content, got %s", string(saved))
	}
}
