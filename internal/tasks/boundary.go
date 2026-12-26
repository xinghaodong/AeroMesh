// 文件说明：自定义建模范围（GeoJSON / KML）解析、规范化与几何合法性校验器。
// 核心职责：
// 1. 解析并校验 GeoJSON（FeatureCollection 单要素 / Feature / Polygon）与 KML 单 Polygon；
// 2. 统一规范化输出为带 CRS84 声明的单 Polygon FeatureCollection JSON（去除可选高程 Z）；
// 3. 严格拦截投影米制坐标、非有限值、未闭合环、顶点数不足、面积 ≤ 1 m² 及非相邻边自相交；
// 4. 计算独立顶点数、局部等距投影面积（平方米与亩）、外包盒与中心点，并在存在内洞时标记提示引擎仅取外环。

package tasks

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	wgs84EquatorialRadiusM = 6378137.0
	sqMetersPerMu          = 2000.0 / 3.0 // 1 亩 = 666.6666667 平方米
	boundaryCoordEps       = 1e-12
	boundaryCrossEps       = 1e-9
	boundaryMinAreaSqM     = 1.0
	crs84Name              = "urn:ogc:def:crs:OGC:1.3:CRS84"
)

// BoundaryInfo 描述校验通过后的建模范围几何摘要。
type BoundaryInfo struct {
	VertexCount   int        `json:"vertexCount"`
	AreaSqM       float64    `json:"areaSqM"`
	AreaMu        float64    `json:"areaMu"`
	BBox          [4]float64 `json:"bbox"`
	Center        [2]float64 `json:"center"`
	HasInnerRings bool       `json:"hasInnerRings"`
	Warnings      []string   `json:"warnings,omitempty"`
}

type geoJSONCRS struct {
	Type       string            `json:"type"`
	Properties map[string]string `json:"properties"`
}

type geoJSONPolygonGeom struct {
	Type        string         `json:"type"`
	Coordinates [][][2]float64 `json:"coordinates"`
}

type geoJSONFeature struct {
	Type       string             `json:"type"`
	Properties map[string]any     `json:"properties"`
	Geometry   geoJSONPolygonGeom `json:"geometry"`
}

type geoJSONFeatureCollection struct {
	Type     string           `json:"type"`
	CRS      geoJSONCRS       `json:"crs"`
	Features []geoJSONFeature `json:"features"`
}

type xyPoint struct {
	x float64
	y float64
}

// ParseAndValidateBoundary 解析并校验 GeoJSON 边界文本，返回规范化 CRS84 FeatureCollection JSON 与几何摘要。
func ParseAndValidateBoundary(input string) (normalizedJSON string, info BoundaryInfo, err error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return "", BoundaryInfo{}, errors.New("边界 GeoJSON 内容为空")
	}

	rawObj, err := decodeStrictJSONObject([]byte(trimmed))
	if err != nil {
		return "", BoundaryInfo{}, fmt.Errorf("边界不是合法的 GeoJSON 对象: %w", err)
	}

	rings, err := extractPolygonRings(rawObj)
	if err != nil {
		return "", BoundaryInfo{}, err
	}
	if len(rings) == 0 {
		return "", BoundaryInfo{}, errors.New("边界 Polygon 缺少坐标环")
	}

	outer, outerInfo, err := validateOuterRing(rings[0])
	if err != nil {
		return "", BoundaryInfo{}, err
	}

	normRings := make([][][2]float64, 0, len(rings))
	normRings = append(normRings, outer)

	if len(rings) > 1 {
		outerInfo.HasInnerRings = true
		for i := 1; i < len(rings); i++ {
			inner, err := validateInnerRing(rings[i], i)
			if err != nil {
				return "", BoundaryInfo{}, err
			}
			normRings = append(normRings, inner)
		}
		outerInfo.Warnings = append(
			outerInfo.Warnings,
			fmt.Sprintf("检测到 %d 个内洞环，建模引擎仅会使用外环进行裁剪", len(rings)-1),
		)
	}

	fc := geoJSONFeatureCollection{
		Type: "FeatureCollection",
		CRS: geoJSONCRS{
			Type: "name",
			Properties: map[string]string{
				"name": crs84Name,
			},
		},
		Features: []geoJSONFeature{
			{
				Type:       "Feature",
				Properties: map[string]any{},
				Geometry: geoJSONPolygonGeom{
					Type:        "Polygon",
					Coordinates: normRings,
				},
			},
		},
	}
	outBytes, err := json.Marshal(fc)
	if err != nil {
		return "", BoundaryInfo{}, fmt.Errorf("序列化规范化 GeoJSON 失败: %w", err)
	}
	return string(outBytes), outerInfo, nil
}

// ParseKMLBoundary 解析单 Polygon KML 文档中的外环（及可选内洞），并复用 GeoJSON 校验规则输出规范化结果。
func ParseKMLBoundary(kmlBytes []byte) (string, BoundaryInfo, error) {
	if len(bytes.TrimSpace(kmlBytes)) == 0 {
		return "", BoundaryInfo{}, errors.New("KML 文件内容为空")
	}

	dec := xml.NewDecoder(bytes.NewReader(kmlBytes))
	var (
		polygonCount int
		inPolygon    int
		inOuter      int
		inInner      int
		inLinearRing int
		inCoords     bool
		coordBuf     strings.Builder
		outerRing    [][2]float64
		innerRings   [][][2]float64
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", BoundaryInfo{}, fmt.Errorf("KML XML 解析失败: %w", err)
		}

		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "Polygon":
				polygonCount++
				if polygonCount > 1 {
					return "", BoundaryInfo{}, errors.New("KML 包含多个 Polygon，仅支持单个建模范围多边形")
				}
				inPolygon++
			case "outerBoundaryIs":
				if inPolygon > 0 {
					inOuter++
				}
			case "innerBoundaryIs":
				if inPolygon > 0 {
					inInner++
				}
			case "LinearRing":
				if inPolygon > 0 {
					inLinearRing++
				}
			case "coordinates":
				if inPolygon > 0 && inLinearRing > 0 && (inOuter > 0 || inInner > 0) {
					inCoords = true
					coordBuf.Reset()
				}
			}
		case xml.CharData:
			if inCoords {
				coordBuf.Write(t)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "coordinates":
				if inCoords {
					ring, perr := parseKMLCoordinates(coordBuf.String())
					if perr != nil {
						return "", BoundaryInfo{}, perr
					}
					if inOuter > 0 {
						if len(outerRing) > 0 {
							return "", BoundaryInfo{}, errors.New("KML Polygon 包含多个 outerBoundaryIs 外环")
						}
						outerRing = ring
					} else if inInner > 0 {
						innerRings = append(innerRings, ring)
					}
					inCoords = false
					coordBuf.Reset()
				}
			case "LinearRing":
				if inLinearRing > 0 {
					inLinearRing--
				}
			case "outerBoundaryIs":
				if inOuter > 0 {
					inOuter--
				}
			case "innerBoundaryIs":
				if inInner > 0 {
					inInner--
				}
			case "Polygon":
				if inPolygon > 0 {
					inPolygon--
				}
			}
		}
	}

	if polygonCount == 0 {
		return "", BoundaryInfo{}, errors.New("KML 中未找到 <Polygon> 元素")
	}
	if len(outerRing) == 0 {
		return "", BoundaryInfo{}, errors.New("KML <Polygon> 缺少有效的 <outerBoundaryIs><LinearRing><coordinates>")
	}

	rings := make([][][2]float64, 0, 1+len(innerRings))
	rings = append(rings, outerRing)
	rings = append(rings, innerRings...)

	polyBytes, err := json.Marshal(geoJSONPolygonGeom{
		Type:        "Polygon",
		Coordinates: rings,
	})
	if err != nil {
		return "", BoundaryInfo{}, fmt.Errorf("构造 GeoJSON Polygon 失败: %w", err)
	}
	return ParseAndValidateBoundary(string(polyBytes))
}

func parseKMLCoordinates(raw string) ([][2]float64, error) {
	fields := strings.Fields(raw)
	if len(fields) == 0 {
		return nil, errors.New("KML <coordinates> 为空")
	}
	ring := make([][2]float64, 0, len(fields))
	for i, token := range fields {
		parts := strings.Split(token, ",")
		if len(parts) < 2 {
			return nil, fmt.Errorf("KML 第 %d 个坐标格式无效（应为 lon,lat[,alt]）: %q", i+1, token)
		}
		lon, err := strconv.ParseFloat(strings.TrimSpace(parts[0]), 64)
		if err != nil {
			return nil, fmt.Errorf("KML 第 %d 个坐标经度不是有效数字: %q", i+1, parts[0])
		}
		lat, err := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if err != nil {
			return nil, fmt.Errorf("KML 第 %d 个坐标纬度不是有效数字: %q", i+1, parts[1])
		}
		if err := validateLonLat(lon, lat, fmt.Sprintf("KML 第 %d 个坐标", i+1)); err != nil {
			return nil, err
		}
		ring = append(ring, [2]float64{lon, lat})
	}
	return ring, nil
}

// SaveTaskBoundary 将合法边界规范化后原子写入 <taskDir>/boundary.geojson。
func SaveTaskBoundary(taskDir, rawGeoJSON string) error {
	cleanDir := filepath.Clean(strings.TrimSpace(taskDir))
	if cleanDir == "" || cleanDir == "." {
		return errors.New("任务目录为空")
	}
	normalized, _, err := ParseAndValidateBoundary(rawGeoJSON)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return fmt.Errorf("创建任务目录失败: %w", err)
	}
	target := filepath.Join(cleanDir, "boundary.geojson")
	tmp, err := os.CreateTemp(cleanDir, ".boundary-*.geojson.tmp")
	if err != nil {
		return fmt.Errorf("创建临时边界文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	if _, err := tmp.WriteString(normalized); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("写入临时边界文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("刷盘临时边界文件失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("关闭临时边界文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("保存 boundary.geojson 失败: %w", err)
	}
	return nil
}

func persistTaskBoundaryFromOptions(taskDir string, customOptions map[string]any) error {
	if len(customOptions) == 0 {
		return nil
	}
	rawVal, ok := customOptions["boundary"]
	if !ok || rawVal == nil {
		return nil
	}
	rawStr := strings.TrimSpace(fmt.Sprint(rawVal))
	if rawStr == "" {
		return nil
	}
	return SaveTaskBoundary(taskDir, rawStr)
}

func decodeStrictJSONObject(data []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return nil, err
	}
	if obj == nil {
		return nil, errors.New("根节点不能为 null")
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, errors.New("JSON 末尾存在多余内容")
	}
	return obj, nil
}

func extractPolygonRings(obj map[string]any) ([][][2]float64, error) {
	typ, _ := obj["type"].(string)
	switch typ {
	case "FeatureCollection":
		rawFeatures, ok := obj["features"].([]any)
		if !ok {
			return nil, errors.New("FeatureCollection 缺少有效的 features 数组")
		}
		if len(rawFeatures) == 0 {
			return nil, errors.New("FeatureCollection 不包含任何要素")
		}
		if len(rawFeatures) > 1 {
			return nil, fmt.Errorf("FeatureCollection 包含 %d 个要素，仅支持单个 Polygon 要素", len(rawFeatures))
		}
		feat, ok := rawFeatures[0].(map[string]any)
		if !ok || feat == nil {
			return nil, errors.New("FeatureCollection 中的要素不是合法对象")
		}
		return extractPolygonRings(feat)

	case "Feature":
		geom, ok := obj["geometry"].(map[string]any)
		if !ok || geom == nil {
			return nil, errors.New("Feature 缺少有效的 geometry 对象")
		}
		return extractPolygonRings(geom)

	case "Polygon":
		rawCoords, ok := obj["coordinates"].([]any)
		if !ok || len(rawCoords) == 0 {
			return nil, errors.New("Polygon 缺少有效的 coordinates 环数组")
		}
		rings := make([][][2]float64, 0, len(rawCoords))
		for ringIdx, rawRing := range rawCoords {
			pts, ok := rawRing.([]any)
			if !ok || len(pts) == 0 {
				return nil, fmt.Errorf("Polygon 第 %d 个环为空或格式无效", ringIdx+1)
			}
			ring := make([][2]float64, 0, len(pts))
			for ptIdx, rawPt := range pts {
				coords, ok := rawPt.([]any)
				if !ok || len(coords) < 2 {
					return nil, fmt.Errorf("Polygon 第 %d 个环的第 %d 个顶点坐标格式无效", ringIdx+1, ptIdx+1)
				}
				lon, err := parseStrictFloat(coords[0])
				if err != nil {
					return nil, fmt.Errorf("Polygon 第 %d 个环的第 %d 个顶点经度无效: %w", ringIdx+1, ptIdx+1, err)
				}
				lat, err := parseStrictFloat(coords[1])
				if err != nil {
					return nil, fmt.Errorf("Polygon 第 %d 个环的第 %d 个顶点纬度无效: %w", ringIdx+1, ptIdx+1, err)
				}
				if err := validateLonLat(lon, lat, fmt.Sprintf("第 %d 个环的第 %d 个顶点", ringIdx+1, ptIdx+1)); err != nil {
					return nil, err
				}
				ring = append(ring, [2]float64{lon, lat})
			}
			rings = append(rings, ring)
		}
		return rings, nil

	case "MultiPolygon":
		return nil, errors.New("不支持 MultiPolygon，仅支持单个 Polygon")
	case "":
		return nil, errors.New("GeoJSON 缺少 type 字段")
	default:
		return nil, fmt.Errorf("不支持的 GeoJSON 类型 %q，仅支持单个 Polygon / Feature / FeatureCollection", typ)
	}
}

func parseStrictFloat(v any) (float64, error) {
	switch n := v.(type) {
	case json.Number:
		f, err := n.Float64()
		if err != nil {
			return 0, err
		}
		return f, nil
	case float64:
		return n, nil
	case int:
		return float64(n), nil
	default:
		return 0, errors.New("不是数字")
	}
}

func validateLonLat(lon, lat float64, label string) error {
	if math.IsNaN(lon) || math.IsInf(lon, 0) || math.IsNaN(lat) || math.IsInf(lat, 0) {
		return fmt.Errorf("%s 包含非有限数值", label)
	}
	if lon < -180 || lon > 180 || lat < -90 || lat > 90 {
		return fmt.Errorf("%s 坐标 (%v, %v) 超出 WGS84 经纬度范围（lon∈[-180,180], lat∈[-90,90]），疑似传入了投影米制坐标，请先转换为 WGS84 (EPSG:4326)", label, lon, lat)
	}
	return nil
}

func validateOuterRing(raw [][2]float64) ([][2]float64, BoundaryInfo, error) {
	verts, err := validateAndDedupeRing(raw, "外环")
	if err != nil {
		return nil, BoundaryInfo{}, err
	}

	minLon, maxLon := verts[0][0], verts[0][0]
	minLat, maxLat := verts[0][1], verts[0][1]
	for _, p := range verts[1:] {
		if p[0] < minLon {
			minLon = p[0]
		}
		if p[0] > maxLon {
			maxLon = p[0]
		}
		if p[1] < minLat {
			minLat = p[1]
		}
		if p[1] > maxLat {
			maxLat = p[1]
		}
	}
	centerLon := (minLon + maxLon) * 0.5
	centerLat := (minLat + maxLat) * 0.5
	projected := projectEquirectangular(verts, centerLon, centerLat)

	if err := checkSelfIntersection(projected); err != nil {
		return nil, BoundaryInfo{}, err
	}

	areaSqM := polygonAreaXY(projected)
	if !(areaSqM > boundaryMinAreaSqM) {
		return nil, BoundaryInfo{}, fmt.Errorf("边界面积过小（%.4f m²），必须大于 1 m²", areaSqM)
	}

	closed := make([][2]float64, len(verts)+1)
	copy(closed, verts)
	closed[len(verts)] = verts[0]

	info := BoundaryInfo{
		VertexCount: len(verts),
		AreaSqM:     areaSqM,
		AreaMu:      areaSqM / sqMetersPerMu,
		BBox:        [4]float64{minLon, minLat, maxLon, maxLat},
		Center:      [2]float64{centerLon, centerLat},
	}
	return closed, info, nil
}

func validateInnerRing(raw [][2]float64, index int) ([][2]float64, error) {
	verts, err := validateAndDedupeRing(raw, fmt.Sprintf("第 %d 个内洞环", index))
	if err != nil {
		return nil, err
	}
	closed := make([][2]float64, len(verts)+1)
	copy(closed, verts)
	closed[len(verts)] = verts[0]
	return closed, nil
}

func validateAndDedupeRing(raw [][2]float64, label string) ([][2]float64, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("边界%s为空", label)
	}
	if len(raw) < 4 {
		return nil, fmt.Errorf("边界%s至少需要 4 个坐标点（首尾闭合且含至少 3 个独立顶点），当前为 %d 个", label, len(raw))
	}
	first := raw[0]
	last := raw[len(raw)-1]
	if !pointsEqual(first, last) {
		return nil, fmt.Errorf("边界%s未闭合：首点 (%.8f, %.8f) 与尾点 (%.8f, %.8f) 不一致", label, first[0], first[1], last[0], last[1])
	}

	open := raw[:len(raw)-1]
	verts := make([][2]float64, 0, len(open))
	for _, p := range open {
		if len(verts) == 0 || !pointsEqual(verts[len(verts)-1], p) {
			verts = append(verts, p)
		}
	}
	// 去除与首点重复的末尾残留点
	for len(verts) > 1 && pointsEqual(verts[0], verts[len(verts)-1]) {
		verts = verts[:len(verts)-1]
	}
	if len(verts) < 3 {
		return nil, fmt.Errorf("边界%s去除连续重复点后仅剩 %d 个独立顶点，至少需要 3 个", label, len(verts))
	}
	return verts, nil
}

func pointsEqual(a, b [2]float64) bool {
	return math.Abs(a[0]-b[0]) <= boundaryCoordEps && math.Abs(a[1]-b[1]) <= boundaryCoordEps
}

func projectEquirectangular(verts [][2]float64, originLon, originLat float64) []xyPoint {
	rad := math.Pi / 180.0
	cosLat := math.Cos(originLat * rad)
	out := make([]xyPoint, len(verts))
	for i, p := range verts {
		out[i] = xyPoint{
			x: (p[0] - originLon) * rad * wgs84EquatorialRadiusM * cosLat,
			y: (p[1] - originLat) * rad * wgs84EquatorialRadiusM,
		}
	}
	return out
}

func polygonAreaXY(pts []xyPoint) float64 {
	var sum float64
	n := len(pts)
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		sum += pts[i].x*pts[j].y - pts[j].x*pts[i].y
	}
	return math.Abs(sum) * 0.5
}

func checkSelfIntersection(pts []xyPoint) error {
	n := len(pts)
	for i := 0; i < n; i++ {
		iNext := (i + 1) % n
		for j := i + 1; j < n; j++ {
			jNext := (j + 1) % n
			// 跳过相邻边（共享顶点）
			if j == iNext || (i == 0 && j == n-1) {
				continue
			}
			if segmentsIntersect(pts[i], pts[iNext], pts[j], pts[jNext]) {
				return fmt.Errorf(
					"边界外环存在自相交：第 %d 条边（顶点 %d-%d）与第 %d 条边（顶点 %d-%d）相交",
					i+1, i+1, iNext+1,
					j+1, j+1, jNext+1,
				)
			}
		}
	}
	return nil
}

func segmentsIntersect(a, b, c, d xyPoint) bool {
	d1 := cross(a, b, c)
	d2 := cross(a, b, d)
	d3 := cross(c, d, a)
	d4 := cross(c, d, b)

	if ((d1 > boundaryCrossEps && d2 < -boundaryCrossEps) || (d1 < -boundaryCrossEps && d2 > boundaryCrossEps)) &&
		((d3 > boundaryCrossEps && d4 < -boundaryCrossEps) || (d3 < -boundaryCrossEps && d4 > boundaryCrossEps)) {
		return true
	}
	if math.Abs(d1) <= boundaryCrossEps && onSegment(a, b, c) {
		return true
	}
	if math.Abs(d2) <= boundaryCrossEps && onSegment(a, b, d) {
		return true
	}
	if math.Abs(d3) <= boundaryCrossEps && onSegment(c, d, a) {
		return true
	}
	if math.Abs(d4) <= boundaryCrossEps && onSegment(c, d, b) {
		return true
	}
	return false
}

func cross(o, a, b xyPoint) float64 {
	return (a.x-o.x)*(b.y-o.y) - (a.y-o.y)*(b.x-o.x)
}

func onSegment(a, b, p xyPoint) bool {
	return p.x >= math.Min(a.x, b.x)-boundaryCrossEps &&
		p.x <= math.Max(a.x, b.x)+boundaryCrossEps &&
		p.y >= math.Min(a.y, b.y)-boundaryCrossEps &&
		p.y <= math.Max(a.y, b.y)+boundaryCrossEps
}
