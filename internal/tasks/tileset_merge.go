// 文件说明：分块（Split-Merge）3D Tiles 零拷贝归档与根 tileset.json 合成工具。
// 核心职责：
// 1. ODX split 模式下，各子块 3D Tiles 分别输出在 submodels/submodel_xxxx/3d_tiles/model/ 下，根目录不自动生成；
// 2. 使用 os.Link 硬链接（跨盘自动回退流式拷贝）将子块瓦片汇聚到 3d_tiles/model/submodel_xxxx/，零额外磁盘占用且目录自包含；
// 3. 合成单个符合 3D Tiles 1.0/1.1 规范的根 3d_tiles/model/tileset.json（自动为 content.uri 添加子块前缀、合并世界包围盒）。

package tasks

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// SubmodelMergeResult summarizes a split-merge 3D Tiles root tileset synthesis.
type SubmodelMergeResult struct {
	SubmodelCount int
	ChildCount    int
	TilesetPath   string
	LinkedFiles   int
	CopiedFiles   int
}

type submodelSource struct {
	name        string
	modelDir    string
	tilesetPath string
}

type aabb3D struct {
	minX, minY, minZ float64
	maxX, maxY, maxZ float64
}

var (
	submodelDirPattern = regexp.MustCompile(`(?i)^submodel_\d+$`)
	uriSchemePattern   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)
	identityMatrix16   = []float64{
		1, 0, 0, 0,
		0, 1, 0, 0,
		0, 0, 1, 0,
		0, 0, 0, 1,
	}
)

// MergeSubmodelTilesetsIfNeeded checks whether taskDir is a completed split-merge output missing
// 3d_tiles/model/tileset.json; if valid submodels/*/3d_tiles/model/tileset.json exist, it links
// them into 3d_tiles/model/submodel_xxxx/ and writes a unified root tileset.json.
func MergeSubmodelTilesetsIfNeeded(taskDir string) (*SubmodelMergeResult, error) {
	destModelDir := filepath.Join(taskDir, "3d_tiles", "model")
	rootTileset := filepath.Join(destModelDir, "tileset.json")
	if isFile(rootTileset) {
		return nil, nil
	}

	sources := findSubmodelModelDirs(filepath.Join(taskDir, "submodels"))
	if len(sources) == 0 {
		return nil, nil
	}

	if err := os.MkdirAll(destModelDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建 3d_tiles/model 目录失败: %w", err)
	}

	var linkedTotal, copiedTotal int
	for _, src := range sources {
		dstSubDir := filepath.Join(destModelDir, src.name)
		linked, copied, err := linkOrCopyDir(src.modelDir, dstSubDir)
		if err != nil {
			return nil, fmt.Errorf("汇聚子块 %s 失败: %w", src.name, err)
		}
		linkedTotal += linked
		copiedTotal += copied
	}

	res, err := mergeSubmodelTilesets(destModelDir, sources)
	if err != nil {
		return nil, err
	}
	res.LinkedFiles = linkedTotal
	res.CopiedFiles = copiedTotal
	return res, nil
}

func findSubmodelModelDirs(submodelsRoot string) []submodelSource {
	entries, err := os.ReadDir(submodelsRoot)
	if err != nil {
		return nil
	}
	var out []submodelSource
	for _, e := range entries {
		if !e.IsDir() || !submodelDirPattern.MatchString(e.Name()) {
			continue
		}
		modelDir := filepath.Join(submodelsRoot, e.Name(), "3d_tiles", "model")
		tilesetPath := filepath.Join(modelDir, "tileset.json")
		if isFile(tilesetPath) {
			out = append(out, submodelSource{
				name:        e.Name(),
				modelDir:    modelDir,
				tilesetPath: tilesetPath,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].name < out[j].name
	})
	return out
}

func linkOrCopyDir(srcDir, dstDir string) (linked, copied int, err error) {
	err = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		// Skip Obj2Tiles temporary workspace folders if any remain.
		if d.IsDir() && strings.EqualFold(d.Name(), ".temp") {
			return filepath.SkipDir
		}
		rel, rerr := filepath.Rel(srcDir, path)
		if rerr != nil {
			return rerr
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if _, serr := os.Stat(target); serr == nil {
			return nil
		}
		if lerr := os.Link(path, target); lerr == nil {
			linked++
			return nil
		}
		if cerr := copySingleFile(path, target); cerr != nil {
			return cerr
		}
		copied++
		return nil
	})
	return linked, copied, err
}

func mergeSubmodelTilesets(targetModelDir string, sources []submodelSource) (*SubmodelMergeResult, error) {
	type parsedSub struct {
		name      string
		raw       map[string]any
		root      map[string]any
		transform []float64
	}
	parsed := make([]parsedSub, 0, len(sources))
	for _, src := range sources {
		data, err := os.ReadFile(src.tilesetPath)
		if err != nil {
			return nil, fmt.Errorf("读取子块 %s tileset.json 失败: %w", src.name, err)
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			return nil, fmt.Errorf("解析子块 %s tileset.json 失败: %w", src.name, err)
		}
		root, ok := raw["root"].(map[string]any)
		if !ok || root == nil {
			return nil, fmt.Errorf("子块 %s 缺少有效的 root 节点", src.name)
		}
		parsed = append(parsed, parsedSub{
			name:      src.name,
			raw:       raw,
			root:      root,
			transform: asMatrix16(root["transform"]),
		})
	}

	firstTransform := parsed[0].transform
	allSameTransform := true
	hasAnyRootContent := false
	maxTopErr := 100.0
	maxRootErr := 100.0

	for _, p := range parsed {
		if !matricesApproxEqual(p.transform, firstTransform, 1e-7) {
			allSameTransform = false
		}
		if hasRootContent(p.root) {
			hasAnyRootContent = true
		}
		if v, ok := asFloat(p.raw["geometricError"]); ok && v > maxTopErr {
			maxTopErr = v
		}
		if v, ok := asFloat(p.root["geometricError"]); ok && v > maxRootErr {
			maxRootErr = v
		}
	}

	var mergedRoot map[string]any
	var childCount int
	if allSameTransform && !hasAnyRootContent {
		mergedChildren := make([]any, 0)
		bvItems := make([]bvItem, 0, len(parsed))
		for _, p := range parsed {
			if children, ok := p.root["children"].([]any); ok {
				for _, ch := range children {
					mergedChildren = append(mergedChildren, prefixNodeContentURIs(ch, p.name))
				}
			}
			bvItems = append(bvItems, bvItem{root: p.root, transform: p.transform})
		}
		childCount = len(mergedChildren)
		mergedRoot = map[string]any{
			"geometricError": maxRootErr,
			"refine":         "ADD",
			"children":       mergedChildren,
		}
		if firstTransform != nil {
			mergedRoot["transform"] = firstTransform
		}
		if bv := mergeBoundingVolumes(bvItems, false); bv != nil {
			mergedRoot["boundingVolume"] = bv
		}
	} else {
		wrappedChildren := make([]any, 0, len(parsed))
		bvItems := make([]bvItem, 0, len(parsed))
		for _, p := range parsed {
			prefixed := prefixNodeContentURIs(p.root, p.name).(map[string]any)
			if ref, ok := prefixed["refine"].(string); !ok || strings.TrimSpace(ref) == "" {
				prefixed["refine"] = "ADD"
			}
			wrappedChildren = append(wrappedChildren, prefixed)
			bvItems = append(bvItems, bvItem{root: p.root, transform: p.transform})
		}
		childCount = len(wrappedChildren)
		mergedRoot = map[string]any{
			"geometricError": maxRootErr,
			"refine":         "ADD",
			"children":       wrappedChildren,
		}
		if bv := mergeBoundingVolumes(bvItems, true); bv != nil {
			mergedRoot["boundingVolume"] = bv
		}
	}

	asset, ok := parsed[0].raw["asset"].(map[string]any)
	if !ok || asset == nil {
		asset = map[string]any{"version": "1.0"}
	}
	mergedTileset := map[string]any{
		"asset":          asset,
		"geometricError": maxTopErr,
		"root":           mergedRoot,
	}

	outBytes, err := json.MarshalIndent(mergedTileset, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("序列化根 tileset.json 失败: %w", err)
	}
	outPath := filepath.Join(targetModelDir, "tileset.json")
	tmpPath := outPath + ".tmp"
	if err := os.WriteFile(tmpPath, outBytes, 0o644); err != nil {
		return nil, fmt.Errorf("写入根 tileset.json 失败: %w", err)
	}
	if err := os.Rename(tmpPath, outPath); err != nil {
		_ = os.Remove(tmpPath)
		return nil, fmt.Errorf("替换根 tileset.json 失败: %w", err)
	}

	return &SubmodelMergeResult{
		SubmodelCount: len(parsed),
		ChildCount:    childCount,
		TilesetPath:   outPath,
	}, nil
}

type bvItem struct {
	root      map[string]any
	transform []float64
}

func mergeBoundingVolumes(items []bvItem, useWorldTransform bool) map[string]any {
	var aabbs []aabb3D
	for _, it := range items {
		bv, ok := it.root["boundingVolume"].(map[string]any)
		if !ok {
			continue
		}
		if boxRaw, ok := bv["box"]; ok {
			mat := identityMatrix16
			if useWorldTransform && it.transform != nil {
				mat = it.transform
			}
			if box, ok := boxToTransformedAABB(boxRaw, mat); ok {
				aabbs = append(aabbs, box)
			}
		}
	}
	if len(aabbs) > 0 {
		u := unionAABBs(aabbs)
		return map[string]any{"box": aabbToBox(u)}
	}

	var regions [][]float64
	for _, it := range items {
		bv, ok := it.root["boundingVolume"].(map[string]any)
		if !ok {
			continue
		}
		if r := asFloatSlice(bv["region"], 6); r != nil {
			regions = append(regions, r)
		}
	}
	if len(regions) > 0 {
		out := []float64{
			regions[0][0], regions[0][1],
			regions[0][2], regions[0][3],
			regions[0][4], regions[0][5],
		}
		for _, r := range regions[1:] {
			if r[0] < out[0] {
				out[0] = r[0]
			}
			if r[1] < out[1] {
				out[1] = r[1]
			}
			if r[2] > out[2] {
				out[2] = r[2]
			}
			if r[3] > out[3] {
				out[3] = r[3]
			}
			if r[4] < out[4] {
				out[4] = r[4]
			}
			if r[5] > out[5] {
				out[5] = r[5]
			}
		}
		return map[string]any{"region": out}
	}

	if len(items) > 0 {
		if bv, ok := items[0].root["boundingVolume"].(map[string]any); ok {
			return bv
		}
	}
	return nil
}

func hasRootContent(root map[string]any) bool {
	if c, ok := root["content"].(map[string]any); ok {
		if uri, ok := c["uri"].(string); ok && uri != "" {
			return true
		}
	}
	if arr, ok := root["contents"].([]any); ok && len(arr) > 0 {
		return true
	}
	return false
}

func prefixNodeContentURIs(v any, prefix string) any {
	node, ok := v.(map[string]any)
	if !ok || node == nil {
		return v
	}
	cloned := make(map[string]any, len(node))
	for k, val := range node {
		cloned[k] = val
	}
	if c, ok := node["content"].(map[string]any); ok {
		cc := make(map[string]any, len(c))
		for k, val := range c {
			cc[k] = val
		}
		if uri, ok := c["uri"].(string); ok {
			cc["uri"] = rewriteContentURI(uri, prefix)
		}
		cloned["content"] = cc
	}
	if arr, ok := node["contents"].([]any); ok {
		newArr := make([]any, len(arr))
		for i, item := range arr {
			if c, ok := item.(map[string]any); ok {
				cc := make(map[string]any, len(c))
				for k, val := range c {
					cc[k] = val
				}
				if uri, ok := c["uri"].(string); ok {
					cc["uri"] = rewriteContentURI(uri, prefix)
				}
				newArr[i] = cc
			} else {
				newArr[i] = item
			}
		}
		cloned["contents"] = newArr
	}
	if children, ok := node["children"].([]any); ok {
		newChildren := make([]any, len(children))
		for i, ch := range children {
			newChildren[i] = prefixNodeContentURIs(ch, prefix)
		}
		cloned["children"] = newChildren
	}
	return cloned
}

func rewriteContentURI(uri, prefix string) string {
	if uri == "" || strings.HasPrefix(uri, "/") || uriSchemePattern.MatchString(uri) {
		return uri
	}
	clean := strings.TrimPrefix(uri, "./")
	return prefix + "/" + clean
}

func boxToTransformedAABB(raw any, m []float64) (aabb3D, bool) {
	box := asFloatSlice(raw, 12)
	if box == nil {
		return aabb3D{}, false
	}
	cx, cy, cz := box[0], box[1], box[2]
	hxx, hxy, hxz := box[3], box[4], box[5]
	hyx, hyy, hyz := box[6], box[7], box[8]
	hzx, hzy, hzz := box[9], box[10], box[11]

	out := aabb3D{
		minX: math.Inf(1), minY: math.Inf(1), minZ: math.Inf(1),
		maxX: math.Inf(-1), maxY: math.Inf(-1), maxZ: math.Inf(-1),
	}
	for _, sx := range []float64{-1, 1} {
		for _, sy := range []float64{-1, 1} {
			for _, sz := range []float64{-1, 1} {
				lx := cx + sx*hxx + sy*hyx + sz*hzx
				ly := cy + sx*hxy + sy*hyy + sz*hzy
				lz := cz + sx*hxz + sy*hyz + sz*hzz
				wx := m[0]*lx + m[4]*ly + m[8]*lz + m[12]
				wy := m[1]*lx + m[5]*ly + m[9]*lz + m[13]
				wz := m[2]*lx + m[6]*ly + m[10]*lz + m[14]
				if wx < out.minX {
					out.minX = wx
				}
				if wy < out.minY {
					out.minY = wy
				}
				if wz < out.minZ {
					out.minZ = wz
				}
				if wx > out.maxX {
					out.maxX = wx
				}
				if wy > out.maxY {
					out.maxY = wy
				}
				if wz > out.maxZ {
					out.maxZ = wz
				}
			}
		}
	}
	return out, true
}

func unionAABBs(aabbs []aabb3D) aabb3D {
	u := aabbs[0]
	for _, b := range aabbs[1:] {
		if b.minX < u.minX {
			u.minX = b.minX
		}
		if b.minY < u.minY {
			u.minY = b.minY
		}
		if b.minZ < u.minZ {
			u.minZ = b.minZ
		}
		if b.maxX > u.maxX {
			u.maxX = b.maxX
		}
		if b.maxY > u.maxY {
			u.maxY = b.maxY
		}
		if b.maxZ > u.maxZ {
			u.maxZ = b.maxZ
		}
	}
	return u
}

func aabbToBox(a aabb3D) []float64 {
	return []float64{
		(a.minX + a.maxX) / 2, (a.minY + a.maxY) / 2, (a.minZ + a.maxZ) / 2,
		(a.maxX - a.minX) / 2, 0, 0,
		0, (a.maxY - a.minY) / 2, 0,
		0, 0, (a.maxZ - a.minZ) / 2,
	}
}

func asFloat(v any) (float64, bool) {
	n, ok := v.(float64)
	if !ok || math.IsNaN(n) || math.IsInf(n, 0) {
		return 0, false
	}
	return n, true
}

func asFloatSlice(v any, want int) []float64 {
	arr, ok := v.([]any)
	if !ok || len(arr) != want {
		return nil
	}
	out := make([]float64, want)
	for i, item := range arr {
		n, ok := asFloat(item)
		if !ok {
			return nil
		}
		out[i] = n
	}
	return out
}

func asMatrix16(v any) []float64 {
	return asFloatSlice(v, 16)
}

func matricesApproxEqual(a, b []float64, eps float64) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	if len(a) != 16 || len(b) != 16 {
		return false
	}
	for i := 0; i < 16; i++ {
		if math.Abs(a[i]-b[i]) > eps {
			return false
		}
	}
	return true
}
