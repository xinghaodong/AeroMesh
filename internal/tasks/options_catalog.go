// 文件说明：ODX/NodeODX 高级参数目录、安全隔离名单与校验合并器。
// 核心职责：
// 1. 维护与后端统一的 6 大参数分组、中文标签/说明及高危提示；
// 2. 屏蔽由宿主机托管或易引发安全/稳定性问题的参数（如 max-concurrency、project-path、sm-cluster 等）；
// 3. 解析 NodeODX GET /options 返回的 domain 区间/枚举并严格校验前端传入的自定义参数覆盖值；
// 4. 在未启动引擎或请求失败时提供内置兜底元信息，确保前端高级参数抽屉随时可渲染。

package tasks

import (
	"aeromesh/internal/nodeodx"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
)

// OptionGroupMeta describes a UI category for ODX parameters.
type OptionGroupMeta struct {
	Key   string `json:"key"`
	Label string `json:"label"`
	Order int    `json:"order"`
}

// OptionSchemaItem is an enriched, frontend-ready ODX parameter specification.
type OptionSchemaItem struct {
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	DefaultValue  any      `json:"defaultValue"`
	Min           *float64 `json:"min,omitempty"`
	Max           *float64 `json:"max,omitempty"`
	Step          *float64 `json:"step,omitempty"`
	Choices       []string `json:"choices,omitempty"`
	Label         string   `json:"label"`
	Description   string   `json:"description"`
	Help          string   `json:"help"`
	Group         string   `json:"group"`
	GroupLabel    string   `json:"groupLabel"`
	DangerWarning string   `json:"dangerWarning,omitempty"`
}

// OptionsCatalogResponse bundles enriched options, groups, and per-preset baseline maps.
type OptionsCatalogResponse struct {
	Source         string                        `json:"source"` // "live" or "fallback"
	Groups         []OptionGroupMeta             `json:"groups"`
	Options        []OptionSchemaItem            `json:"options"`
	PresetDefaults map[string]map[string]any     `json:"presetDefaults"`
}

type optionCNMeta struct {
	label         string
	description   string
	group         string
	dangerWarning string
}

// BlockedOptionNames lists NodeODX options managed by AeroMesh or unsafe for desktop task creation.
var BlockedOptionNames = map[string]bool{
	"project-path":    true,
	"copy-to":         true,
	"sm-cluster":      true,
	"rerun-from":      true,
	"rerun":           true,
	"rerun-all":       true,
	"align":           true,
	"gcp":             true,
	"geo":             true,
	"cameras":         true,
	"max-concurrency": true,
}

// OptionGroups defines the display order of parameter sections in the drawer.
var OptionGroups = []OptionGroupMeta{
	{Key: "perf_misc", Label: "大场景分块与流程", Order: 1},
	{Key: "mesh_texture", Label: "三维网格与贴图", Order: 2},
	{Key: "pointcloud", Label: "稠密点云与滤波", Order: 3},
	{Key: "ortho_dem", Label: "二维正射与高程 DEM", Order: 4},
	{Key: "sfm_camera", Label: "特征匹配与相机姿态", Order: 5},
	{Key: "boundary_mask", Label: "裁剪边界与 AI 抠图", Order: 6},
}

var optionGroupLabelMap = func() map[string]string {
	m := make(map[string]string, len(OptionGroups))
	for _, g := range OptionGroups {
		m[g.Key] = g.Label
	}
	return m
}()

var optionCNMetaMap = map[string]optionCNMeta{
	// 1. 大场景分块与流程
	"split":                 {label: "子模型分片阈值 (张数)", description: "超过此照片数量时拆分为多个子模型分别重建再拼接（默认 999999 不分片；推荐大场景设为 250）。", group: "perf_misc"},
	"split-overlap":         {label: "分片重叠半径 (米)", description: "分片建模时相邻子模型共享重叠边缘照片的半径（米，推荐 150）。", group: "perf_misc"},
	"merge":                 {label: "分片合并内容范围", description: "分片重建后需要拼接合并的成果类型（all 为全部）。", group: "perf_misc"},
	"sm-no-align":           {label: "分片合并跳过二次对齐", description: "GPS 极准的超大规模数据集分片后可跳过二次对齐以提速。", group: "perf_misc"},
	"merge-skip-blending":   {label: "合并正射跳过羽化融合", description: "分片正射拼接时跳过耗时羽化融合（可能出现接缝线）。", group: "perf_misc"},
	"optimize-disk-space":   {label: "极限省盘模式", description: "边算边删重型中间文件以节省磁盘空间，开启后无法从中间阶段重跑。", group: "perf_misc"},
	"end-with":              {label: "流水线截止阶段", description: "只跑到指定阶段即停止（默认 odm_postprocess 完整跑完）。", group: "perf_misc"},
	"skip-report":           {label: "跳过质检报告 PDF", description: "开启后不生成 odm_report/report.pdf。", group: "perf_misc"},
	"report-units":          {label: "质检报告单位制", description: "控制 PDF 质检报告中的长度/高程单位（默认跟随坐标系垂直单位）。", group: "perf_misc"},
	"no-gpu":                {label: "强制禁用 GPU 加速", description: "即使宿主机存在 CUDA GPU，也强制仅使用 CPU 运算。", group: "perf_misc"},
	"ignore-gsd":            {label: "忽略 GSD 强行全像素算", description: "禁止自动降采样直接用原图全分辨率硬算，极大概率耗尽内存崩溃。", group: "perf_misc", dangerWarning: "高危：极易引发 OOM 内存溢出并使耗时倍增"},
	"video-limit":           {label: "视频最大抽帧数", description: "当输入包含航拍视频时，最多提取多少帧参与三维重建（0 不限制）。", group: "perf_misc"},
	"video-resolution":      {label: "视频抽帧最大分辨率 (px)", description: "从航拍视频抽帧时的最大像素边长限制。", group: "perf_misc"},

	// 2. 三维网格与贴图
	"3d-tiles":                        {label: "生成 Cesium 3D Tiles", description: "将实景网格与点云切片为 OGC 3D Tiles (KTX2) 格式，供 Cesium 流式加载查看。", group: "mesh_texture"},
	"3d-tiles-leaf":                   {label: "3D Tiles 叶子粒度 (米)", description: "叶子瓦片最小边长，越小切得越细、单块越轻、近看更清晰（默认 32m，精细 16m）。", group: "mesh_texture"},
	"3d-tiles-max-finest":             {label: "3D Tiles 最大细分层级", description: "自适应八叉树最大细分深度上限（支持到 8~9 层，小测区自动收敛不会切碎）。", group: "mesh_texture"},
	"3d-tiles-max-texture-size":       {label: "3D Tiles 最大贴图尺寸 (px)", description: "每块瓦片纹理图集最大边长（1024 轻快 / 2048 均衡 / 4096 锐利但占显存）。", group: "mesh_texture"},
	"gltf":                            {label: "导出 GLB 单体模型", description: "额外导出带纹理的单文件二进制 glTF (.glb)，便于独立展示或导入 Blender/Three.js。", group: "mesh_texture"},
	"mesh-octree-depth":               {label: "网格八叉树细分层级", description: "控制三维网格细分深度（1~14）。9 适合极速预览，10~11 兼顾细节与内存。", group: "mesh_texture", dangerWarning: "超过 12 级内存与耗时呈指数暴涨，低内存机器慎选"},
	"mesh-size":                       {label: "网格最大顶点数", description: "限制最终输出三维网格的最大顶点数量（如 300000）。", group: "mesh_texture"},
	"skip-3dmodel":                    {label: "跳过 3D 模型生成", description: "只做正射影像/DEM 时开启可大幅节省时间。", group: "mesh_texture"},
	"use-3dmesh":                      {label: "使用完整 3D 网格生成正射", description: "默认用 2.5D 网格投影正射；开启后使用完整 3D 网格计算正射。", group: "mesh_texture"},
	"texturing-skip-global-seam-leveling": {label: "跳过纹理全局匀色", description: "仅建议多光谱/热红外辐射定标数据开启。", group: "mesh_texture"},
	"texturing-keep-unseen-faces":     {label: "保留未拍摄到的背面三角面", description: "保留相机视角未拍到的网格面（可能出现纯色补面）。", group: "mesh_texture"},
	"texturing-single-material":       {label: "合并为单一材质与贴图", description: "导出的模型只使用单个材质与单张纹理大图。", group: "mesh_texture"},

	// 3. 稠密点云与滤波
	"pc-quality":        {label: "稠密点云精细度", description: "lowest 最快防 OOM，medium 为官方默认；每升一档耗时与内存约翻 4 倍。", group: "pointcloud", dangerWarning: "high / ultra 档位耗时和内存极高，低配机器容易 OOM"},
	"pc-filter":         {label: "点云去噪标准差阈值", description: "删除偏离局部均值超过 N 倍标准差的飞点/噪点，设为 0 关闭滤波。", group: "pointcloud"},
	"pc-sample":         {label: "点云半径抽稀 (米)", description: "在半径 N 米球体内仅保留一个点，设为 0 不抽稀。", group: "pointcloud"},
	"pc-classify":       {label: "点云地面分类", description: "自动区分地面点与非地面点（建筑/树木），生成 DTM 需依赖分类结果。", group: "pointcloud"},
	"pc-rectify":        {label: "点云地面纠偏补洞", description: "重分类误判地面点并填补空洞，提升 DTM 平滑度。", group: "pointcloud"},
	"pc-skip-geometric": {label: "跳过深度图几何一致性校验", description: "算得更快更省内存，但漂浮噪点会明显增多。", group: "pointcloud"},
	"pc-ept":            {label: "导出 EPT 切片点云", description: "输出 Entwine Point Tile (EPT) 格式层级点云目录。", group: "pointcloud"},
	"pc-copc":           {label: "导出 COPC 云优化点云", description: "输出支持 HTTP Range 按需加载的 COPC 文件。", group: "pointcloud"},
	"pc-las":            {label: "导出 LAS 非压缩点云", description: "额外导出标准未压缩 .las 点云文件。", group: "pointcloud"},
	"pc-csv":            {label: "导出 CSV 坐标点云", description: "将点云坐标导出为纯文本 CSV 表格，体积较大。", group: "pointcloud"},
	"smrf-scalar":       {label: "SMRF 地面滤波尺度系数", description: "地面滤波高程放大系数，一般保持默认即可。", group: "pointcloud"},
	"smrf-slope":        {label: "SMRF 坡度阈值", description: "允许的最大地形坡度，山地陡坡场景可适当调大。", group: "pointcloud"},
	"smrf-threshold":    {label: "SMRF 高程阈值 (米)", description: "判定地面点与地物点的高差门槛。", group: "pointcloud"},
	"smrf-window":       {label: "SMRF 滤波窗口半径 (米)", description: "滤除大面积建筑屋顶所需的窗口半径。", group: "pointcloud"},

	// 4. 二维正射与高程 DEM
	"skip-orthophoto":       {label: "跳过二维正射影像 (DOM)", description: "关闭（false）即可生成正射拼接大图 odm_orthophoto.tif。", group: "ortho_dem"},
	"fast-orthophoto":       {label: "极速正射模式", description: "跳过稠密点云与三维模型，直接用稀疏点云快速拼正射大图。", group: "ortho_dem"},
	"orthophoto-resolution": {label: "正射影像分辨率 (cm/px)", description: "每像素代表的地面厘米数，越小越清晰（受限于 GSD）。", group: "ortho_dem"},
	"orthophoto-png":        {label: "额外导出 PNG 正射预览图", description: "除 GeoTIFF 外额外生成通用 PNG 大图。", group: "ortho_dem"},
	"orthophoto-kmz":        {label: "导出 Google Earth (KMZ)", description: "打包导出可直接拖入 Google Earth 打开的正射压缩包。", group: "ortho_dem"},
	"orthophoto-compression": {label: "GeoTIFF 正射压缩格式", description: "正射影像内部压缩算法（推荐 DEFLATE 或 LZW）。", group: "ortho_dem"},
	"orthophoto-no-tiled":   {label: "导出条带式 GeoTIFF", description: "仅旧版 GIS 软件兼容时使用。", group: "ortho_dem"},
	"orthophoto-cutline":    {label: "生成正射裁切线多边形", description: "围绕有效区域边界生成矢量裁切线。", group: "ortho_dem"},
	"tiles":                 {label: "生成二维瓦片 (XYZ)", description: "仅将正射影像切成 Cesium 可直接贴地加载的静态瓦片（大测区会增加后处理耗时）。", group: "ortho_dem"},
	"cog":                   {label: "云优化 GeoTIFF (COG)", description: "支持局部 Range 流式读取，推荐开启。", group: "ortho_dem"},
	"build-overviews":       {label: "生成正射金字塔概览图", description: "在 GeoTIFF 内部生成多级缩略概览图。", group: "ortho_dem"},
	"dsm":                   {label: "生成数字表面模型 (DSM)", description: "含建筑物屋顶、树木冠层高度的地表高程栅格图 dsm.tif。", group: "ortho_dem"},
	"dtm":                   {label: "生成数字地形模型 (DTM)", description: "滤除建筑和植被后的裸地高程栅格图 dtm.tif。", group: "ortho_dem"},
	"dem-resolution":        {label: "DEM 栅格分辨率 (cm/px)", description: "DSM/DTM 每个像素代表的地面厘米数。", group: "ortho_dem"},
	"dem-decimation":        {label: "DEM 点云抽稀比例", description: "1 为全量不抽稀，仅超大测区加速时调大。", group: "ortho_dem"},
	"dem-gapfill-steps":     {label: "DEM 空洞插值修补步数", description: "用反距离加权逐步填补点云缺失区域，0 为不填洞。", group: "ortho_dem"},
	"dem-euclidean-map":     {label: "生成 DEM 欧氏距离缺测图", description: "排查哪些像元是插值补出来的。", group: "ortho_dem"},

	// 5. 特征匹配与相机姿态
	"feature-quality":             {label: "特征提取清晰度", description: "越高越不易拼接失败或重影，但也越慢。", group: "sfm_camera"},
	"feature-type":                {label: "特征点算法", description: "dspsift 综合最稳；orb 最快但鲁棒性较弱。", group: "sfm_camera"},
	"min-num-features":            {label: "单图最少特征点数", description: "农田/水面等弱纹理区域可适当调大提高成图率。", group: "sfm_camera"},
	"matcher-type":                {label: "图像匹配算法", description: "flann 最稳健常用，bow 更快但大场景偶有漏匹配。", group: "sfm_camera"},
	"matcher-neighbors":           {label: "按 GPS 邻近张数匹配", description: "仅与 GPS 距离最近的 N 张照片匹配，大航测可显著提速。", group: "sfm_camera"},
	"matcher-order":               {label: "按文件名顺序邻近匹配", description: "无 GPS 序列帧时只匹配前后 N 张图像，0 为关闭。", group: "sfm_camera"},
	"sfm-algorithm":               {label: "空三重建策略 (SfM)", description: "incremental 通用斜拍；triangulation 适合精确 POS；planar 适合垂直正射提速。", group: "sfm_camera"},
	"sfm-no-partial":              {label: "禁止合并局部子模型", description: "重叠度不足产生多块孤立重建时不强行合并。", group: "sfm_camera"},
	"camera-lens":                 {label: "镜头畸变模型", description: "通常保持 auto；鱼眼/全景相机可手动指定。", group: "sfm_camera"},
	"use-exif":                    {label: "使用 EXIF GPS 地理配准", description: "读取照片经纬高进行真实世界坐标对齐。", group: "sfm_camera"},
	"force-gps":                   {label: "强制叠加 GPS 约束", description: "将照片 EXIF GPS 强制纳入重建平差。", group: "sfm_camera"},
	"gps-accuracy":                {label: "GPS 定位误差估计 (米)", description: "RTK 厘米级照片可调小，有助抑制大测区鼓包/碗状变形。", group: "sfm_camera"},
	"gps-z-offset":                {label: "GPS 垂直高程补偿 (米)", description: "给所有照片 EXIF 高程统一加上固定偏移。", group: "sfm_camera"},
	"use-fixed-camera-params":     {label: "锁定相机内参不做优化", description: "有助于抑制大区域穹顶/碗状变形。", group: "sfm_camera"},
	"use-hybrid-bundle-adjustment": {label: "启用混合光束法平差", description: "上千张大图集时可明显加速。", group: "sfm_camera"},
	"rolling-shutter":             {label: "启用卷帘快门畸变校正", description: "补偿高速飞行连拍导致的果冻效应。", group: "sfm_camera"},
	"rolling-shutter-readout":     {label: "传感器读出时间 (毫秒)", description: "0 表示查内置相机库。", group: "sfm_camera"},
	"radiometric-calibration":     {label: "辐射定标 (多光谱/热红外)", description: "普通 RGB 航拍保持 none。", group: "sfm_camera"},
	"primary-band":                {label: "多光谱主对齐波段", description: "普通相机保持 auto。", group: "sfm_camera"},
	"skip-band-alignment":         {label: "跳过多光谱波段对齐", description: "若波段已预先配准可开启。", group: "sfm_camera"},

	// 6. 裁剪边界与 AI 抠图
	"auto-boundary":          {label: "自动边界裁剪", description: "按相机拍摄范围过滤远处背景和飞点，模型边缘更整洁。", group: "boundary_mask"},
	"auto-boundary-distance": {label: "自动边界外扩距离 (米)", description: "0 为自动计算。", group: "boundary_mask"},
	"crop":                   {label: "成果内缩裁剪缓冲区 (米)", description: "沿边界向内收 N 米去除拉伸边缘面，0 为不裁剪。", group: "boundary_mask"},
	"boundary":               {label: "自定义 GeoJSON 裁剪边界", description: "填入 GeoJSON 多边形字符串限定出图与建模范围。", group: "boundary_mask"},
	"sky-removal":            {label: "AI 自动剔除天空", description: "实验性：ODX 内置 onnxruntime 语义分割遮罩天空；首次开启需联网下载 ONNX 模型（离线内网慎开）。", group: "boundary_mask"},
	"bg-removal":             {label: "AI 自动剔除背景", description: "实验性：基于 rembg / U2-Net 抠除远景背景；首次开启需联网下载 ONNX 模型（离线内网慎开）。", group: "boundary_mask"},
}

type numericBound struct {
	min  float64
	max  float64
	step float64
}

// optionNumericBounds caps NodeODX numeric options whose upstream domains omit realistic limits.
var optionNumericBounds = map[string]numericBound{
	"mesh-size":                 {min: 10000, max: 2000000, step: 50000},
	"mesh-octree-depth":         {min: 6, max: 14, step: 1},
	"3d-tiles-leaf":             {min: 8, max: 256, step: 4},
	"3d-tiles-max-finest":       {min: 3, max: 9, step: 1},
	"3d-tiles-max-texture-size": {min: 512, max: 4096, step: 512},
	"orthophoto-resolution":   {min: 0.5, max: 500, step: 0.5},
	"dem-resolution":          {min: 0.5, max: 500, step: 0.5},
	"dem-decimation":          {min: 1, max: 100, step: 1},
	"dem-gapfill-steps":       {min: 0, max: 20, step: 1},
	"pc-filter":               {min: 0, max: 20, step: 0.5},
	"pc-sample":               {min: 0, max: 50, step: 0.1},
	"smrf-scalar":             {min: 0.1, max: 10, step: 0.05},
	"smrf-slope":              {min: 0.01, max: 5, step: 0.01},
	"smrf-threshold":          {min: 0.01, max: 20, step: 0.05},
	"smrf-window":             {min: 1, max: 200, step: 1},
	"min-num-features":        {min: 1000, max: 50000, step: 1000},
	"matcher-neighbors":       {min: 0, max: 200, step: 1},
	"matcher-order":           {min: 0, max: 200, step: 1},
	"crop":                    {min: 0, max: 500, step: 1},
	"auto-boundary-distance":  {min: 0, max: 500, step: 1},
	"split":                   {min: 10, max: 999999, step: 10},
	"split-overlap":           {min: 10, max: 1000, step: 10},
	"gps-accuracy":            {min: 0.01, max: 100, step: 0.5},
	"gps-z-offset":            {min: -500, max: 500, step: 1},
	"rolling-shutter-readout": {min: 0, max: 1000, step: 1},
	"video-limit":             {min: 0, max: 10000, step: 100},
	"video-resolution":        {min: 320, max: 8192, step: 160},
}

var (
	domainRangeRe = regexp.MustCompile(`(-?\d+(?:\.\d+)?)\s*<=\s*x\s*<=\s*(-?\d+(?:\.\d+)?)`)
	domainGtRe    = regexp.MustCompile(`>\s*(-?\d+(?:\.\d+)?)`)
)

// FallbackRawOptions mirrors NodeODX's core option specs for offline rendering and unit tests.
func FallbackRawOptions() []nodeodx.OptionSpec {
	return []nodeodx.OptionSpec{
		{Name: "split", Type: "int", Value: "999999", Domain: "positive integer", Help: "Average images per submodel."},
		{Name: "split-overlap", Type: "float", Value: "150", Domain: "positive integer", Help: "Overlap radius between submodels."},
		{Name: "merge", Type: "enum", Value: "all", Domain: []string{"all", "pointcloud", "orthophoto", "dem"}, Help: "Merge scope."},
		{Name: "sm-no-align", Type: "bool", Value: "false", Domain: "", Help: "Skip submodel alignment."},
		{Name: "merge-skip-blending", Type: "bool", Value: "false", Domain: "", Help: "Skip orthophoto blending."},
		{Name: "optimize-disk-space", Type: "bool", Value: "false", Domain: "", Help: "Delete heavy intermediate files."},
		{Name: "end-with", Type: "enum", Value: "odm_postprocess", Domain: []string{"dataset", "split", "merge", "opensfm", "openmvs", "odm_filterpoints", "odm_meshing", "mvs_texturing", "odm_georeferencing", "odm_dem", "odm_orthophoto", "odm_report", "odm_postprocess"}, Help: "End processing at this stage."},
		{Name: "skip-report", Type: "bool", Value: "false", Domain: "", Help: "Skip PDF report generation."},
		{Name: "no-gpu", Type: "bool", Value: "false", Domain: "", Help: "Disable GPU acceleration."},
		{Name: "ignore-gsd", Type: "bool", Value: "false", Domain: "", Help: "Ignore GSD estimate."},
		{Name: "3d-tiles", Type: "bool", Value: "false", Domain: "", Help: "Generate OGC 3D Tiles."},
		{Name: "3d-tiles-leaf", Type: "float", Value: "32", Domain: "float > 0.0", Help: "Minimum leaf tile edge length in meters."},
		{Name: "3d-tiles-max-finest", Type: "int", Value: "8", Domain: "integer: 1 <= x <= 10", Help: "Maximum finest octree subdivision level."},
		{Name: "3d-tiles-max-texture-size", Type: "int", Value: "2048", Domain: "integer: 256 <= x <= 8192", Help: "Maximum atlas texture size per 3D Tiles part."},
		{Name: "gltf", Type: "bool", Value: "false", Domain: "", Help: "Generate GLB textured model."},
		{Name: "mesh-octree-depth", Type: "int", Value: "11", Domain: "integer: 1 <= x <= 14", Help: "Octree depth for mesh reconstruction."},
		{Name: "mesh-size", Type: "int", Value: "200000", Domain: "positive integer", Help: "Max vertex count of output mesh."},
		{Name: "skip-3dmodel", Type: "bool", Value: "false", Domain: "", Help: "Skip 3D model generation."},
		{Name: "use-3dmesh", Type: "bool", Value: "false", Domain: "", Help: "Use full 3D mesh for orthophoto."},
		{Name: "texturing-skip-global-seam-leveling", Type: "bool", Value: "false", Domain: "", Help: "Skip seam leveling."},
		{Name: "texturing-keep-unseen-faces", Type: "bool", Value: "false", Domain: "", Help: "Keep unseen faces."},
		{Name: "texturing-single-material", Type: "bool", Value: "false", Domain: "", Help: "Single material/texture."},
		{Name: "pc-quality", Type: "enum", Value: "medium", Domain: []string{"ultra", "high", "medium", "low", "lowest"}, Help: "Set point cloud quality."},
		{Name: "pc-filter", Type: "float", Value: "5", Domain: "positive float", Help: "Filter outlier points by standard deviation."},
		{Name: "pc-sample", Type: "float", Value: "0", Domain: "positive float", Help: "Sample point cloud within radius in meters."},
		{Name: "pc-classify", Type: "bool", Value: "false", Domain: "", Help: "Classify point cloud outputs."},
		{Name: "pc-rectify", Type: "bool", Value: "false", Domain: "", Help: "Perform ground rectification."},
		{Name: "pc-skip-geometric", Type: "bool", Value: "false", Domain: "", Help: "Skip geometric depthmap consistency."},
		{Name: "pc-ept", Type: "bool", Value: "false", Domain: "", Help: "Export point cloud in EPT."},
		{Name: "pc-copc", Type: "bool", Value: "false", Domain: "", Help: "Save point cloud in COPC."},
		{Name: "pc-las", Type: "bool", Value: "false", Domain: "", Help: "Export point cloud in LAS."},
		{Name: "pc-csv", Type: "bool", Value: "false", Domain: "", Help: "Export point cloud in CSV."},
		{Name: "skip-orthophoto", Type: "bool", Value: "false", Domain: "", Help: "Skip orthophoto generation."},
		{Name: "fast-orthophoto", Type: "bool", Value: "false", Domain: "", Help: "Generate orthophoto directly from sparse reconstruction."},
		{Name: "orthophoto-resolution", Type: "float", Value: "5", Domain: "float > 0.0", Help: "Orthophoto resolution in cm/px."},
		{Name: "orthophoto-png", Type: "bool", Value: "false", Domain: "", Help: "Generate PNG orthophoto."},
		{Name: "orthophoto-kmz", Type: "bool", Value: "false", Domain: "", Help: "Generate KMZ orthophoto."},
		{Name: "orthophoto-compression", Type: "enum", Value: "DEFLATE", Domain: []string{"JPEG", "LZW", "PACKBITS", "DEFLATE", "LZMA", "NONE"}, Help: "Orthophoto compression."},
		{Name: "tiles", Type: "bool", Value: "false", Domain: "", Help: "Generate static tiles for orthophotos."},
		{Name: "cog", Type: "bool", Value: "false", Domain: "", Help: "Create Cloud-Optimized GeoTIFFs."},
		{Name: "build-overviews", Type: "bool", Value: "false", Domain: "", Help: "Build orthophoto overviews."},
		{Name: "dsm", Type: "bool", Value: "false", Domain: "", Help: "Build DSM."},
		{Name: "dtm", Type: "bool", Value: "false", Domain: "", Help: "Build DTM."},
		{Name: "dem-resolution", Type: "float", Value: "5", Domain: "float > 0.0", Help: "DEM resolution in cm/px."},
		{Name: "dem-decimation", Type: "int", Value: "1", Domain: "positive integer", Help: "Decimate points before DEM."},
		{Name: "dem-gapfill-steps", Type: "int", Value: "3", Domain: "positive integer", Help: "Number of gapfill steps."},
		{Name: "feature-quality", Type: "enum", Value: "high", Domain: []string{"ultra", "high", "medium", "low", "lowest"}, Help: "Set feature extraction quality."},
		{Name: "feature-type", Type: "enum", Value: "dspsift", Domain: []string{"akaze", "dspsift", "hahog", "orb", "sift"}, Help: "Feature extraction algorithm."},
		{Name: "min-num-features", Type: "int", Value: "10000", Domain: "positive integer", Help: "Minimum number of features per image."},
		{Name: "matcher-type", Type: "enum", Value: "flann", Domain: []string{"bow", "bruteforce", "flann"}, Help: "Matcher algorithm."},
		{Name: "matcher-neighbors", Type: "int", Value: "0", Domain: "positive integer", Help: "Perform image matching with nearest GPS neighbors."},
		{Name: "sfm-algorithm", Type: "enum", Value: "incremental", Domain: []string{"incremental", "triangulation", "planar"}, Help: "Structure from motion algorithm."},
		{Name: "camera-lens", Type: "enum", Value: "auto", Domain: []string{"auto", "perspective", "brown", "fisheye", "fisheye_opencv", "spherical", "equirectangular", "dual"}, Help: "Camera projection type."},
		{Name: "use-exif", Type: "bool", Value: "false", Domain: "", Help: "Use EXIF for georeferencing."},
		{Name: "force-gps", Type: "bool", Value: "false", Domain: "", Help: "Force EXIF GPS usage."},
		{Name: "gps-accuracy", Type: "float", Value: "3", Domain: "positive float", Help: "GPS accuracy DOP in meters."},
		{Name: "gps-z-offset", Type: "float", Value: "0", Domain: "float", Help: "GPS vertical Z offset in meters."},
		{Name: "use-fixed-camera-params", Type: "bool", Value: "false", Domain: "", Help: "Turn off camera parameter optimization."},
		{Name: "use-hybrid-bundle-adjustment", Type: "bool", Value: "false", Domain: "", Help: "Run hybrid bundle adjustment."},
		{Name: "rolling-shutter", Type: "bool", Value: "false", Domain: "", Help: "Enable rolling shutter correction."},
		{Name: "auto-boundary", Type: "bool", Value: "false", Domain: "", Help: "Automatically set boundary using camera shots."},
		{Name: "auto-boundary-distance", Type: "float", Value: "0", Domain: "positive float", Help: "Distance between shots and boundary edge."},
		{Name: "crop", Type: "float", Value: "3", Domain: "positive float", Help: "Crop buffer around boundaries in meters."},
		{Name: "boundary", Type: "string", Value: "", Domain: "json", Help: "GeoJSON polygon limiting area."},
		{Name: "sky-removal", Type: "bool", Value: "false", Domain: "", Help: "AI remove sky mask."},
		{Name: "bg-removal", Type: "bool", Value: "false", Domain: "", Help: "AI remove background mask."},
	}
}

// BuildOptionsCatalog converts raw NodeODX specs into a filtered, localized catalog with preset defaults.
func BuildOptionsCatalog(raw []nodeodx.OptionSpec, source string) OptionsCatalogResponse {
	items := EnrichOptions(raw)
	presets := map[string]map[string]any{
		"fast":     optionsSliceToMap(PresetOptions("fast", 0)),
		"standard": optionsSliceToMap(PresetOptions("standard", 0)),
		"fine":     optionsSliceToMap(PresetOptions("fine", 0)),
		"split":    optionsSliceToMap(PresetOptions("split", 0)),
	}
	return OptionsCatalogResponse{
		Source:         source,
		Groups:         OptionGroups,
		Options:        items,
		PresetDefaults: presets,
	}
}

// EnrichOptions filters blocked options and attaches Chinese labels, groups, bounds, and warnings.
func EnrichOptions(raw []nodeodx.OptionSpec) []OptionSchemaItem {
	out := make([]OptionSchemaItem, 0, len(raw))
	for _, r := range raw {
		name := strings.TrimSpace(r.Name)
		if name == "" || BlockedOptionNames[name] {
			continue
		}
		typ := strings.TrimSpace(r.Type)
		if typ == "" {
			typ = "string"
		}
		meta := optionCNMetaMap[name]
		group := meta.group
		if group == "" {
			group = "perf_misc"
		}
		label := meta.label
		if label == "" {
			label = name
		}
		desc := meta.description
		if desc == "" {
			desc = strings.ReplaceAll(r.Help, "Can be one of: %(choices)s.", "")
			desc = strings.ReplaceAll(desc, "Default: %(default)s", "")
			desc = strings.TrimSpace(desc)
		}
		minV, maxV, stepV, choices := parseDomainBounds(typ, r.Domain)
		if typ == "int" || typ == "float" {
			if b, ok := optionNumericBounds[name]; ok {
				lo, hi, st := b.min, b.max, b.step
				minV, maxV, stepV = &lo, &hi, &st
			}
		}
		out = append(out, OptionSchemaItem{
			Name:          name,
			Type:          typ,
			DefaultValue:  coerceDefaultValue(typ, r.Value),
			Min:           minV,
			Max:           maxV,
			Step:          stepV,
			Choices:       choices,
			Label:         label,
			Description:   desc,
			Help:          r.Help,
			Group:         group,
			GroupLabel:    optionGroupLabelMap[group],
			DangerWarning: meta.dangerWarning,
		})
	}
	return out
}

// NormalizePreset returns one of "fast", "standard", "fine", or "split".
func NormalizePreset(preset string) string {
	switch strings.TrimSpace(preset) {
	case "fast":
		return "fast"
	case "fine":
		return "fine"
	case "split":
		return "split"
	default:
		return "standard"
	}
}

// optionalExtendedOptions are only submitted when advertised by live NodeODX /options,
// preserving full compatibility with older portable engine builds.
var optionalExtendedOptions = map[string]bool{
	"3d-tiles-leaf":             true,
	"3d-tiles-max-finest":       true,
	"3d-tiles-max-texture-size": true,
}

func filterUnsupportedExtended(opts []nodeodx.TaskOption, schema []OptionSchemaItem) []nodeodx.TaskOption {
	if len(schema) == 0 {
		return opts
	}
	supported := make(map[string]bool, len(schema))
	for _, s := range schema {
		supported[s.Name] = true
	}
	out := make([]nodeodx.TaskOption, 0, len(opts))
	for _, o := range opts {
		if optionalExtendedOptions[o.Name] && !supported[o.Name] {
			continue
		}
		out = append(out, o)
	}
	return out
}

// KeepSourceMeshOptionKey 是 AeroMesh 宿主托管的可选开关（不透传给 ODX 引擎）：
// 开启后任务完成时不自动删除 odm_texturing / odm_25dtexturing，用于事后真裁剪重切 3D Tiles。
const KeepSourceMeshOptionKey = "aeromesh-keep-source-mesh"

// ExtractKeepSourceMesh 从自定义参数中读取是否保留源网格开关。
func ExtractKeepSourceMesh(customOptions map[string]any) bool {
	if len(customOptions) == 0 {
		return false
	}
	v, ok := customOptions[KeepSourceMeshOptionKey]
	if !ok || v == nil {
		return false
	}
	b, ok := v.(bool)
	return ok && b
}

// ValidateAndMergeOptions validates custom overrides against schema and merges them onto preset options.
// max-concurrency is always enforced by the host scheduler.
func ValidateAndMergeOptions(preset string, maxConc int, overrides map[string]any, schema []OptionSchemaItem) ([]nodeodx.TaskOption, map[string]any, error) {
	base := PresetOptions(NormalizePreset(preset), maxConc)
	if len(overrides) == 0 {
		return filterUnsupportedExtended(base, schema), nil, nil
	}

	schemaMap := make(map[string]OptionSchemaItem, len(schema))
	for _, s := range schema {
		schemaMap[s.Name] = s
	}

	clean := make(map[string]any, len(overrides))
	for k, v := range overrides {
		if k == KeepSourceMeshOptionKey {
			if v == nil {
				continue
			}
			b, ok := v.(bool)
			if !ok {
				return nil, nil, fmt.Errorf("参数 %q 必须为布尔值", k)
			}
			if b {
				clean[k] = true
			}
			continue
		}
		if BlockedOptionNames[k] {
			return nil, nil, fmt.Errorf("参数 %q 由系统托管，不允许手动覆盖", k)
		}
		spec, ok := schemaMap[k]
		if !ok {
			return nil, nil, fmt.Errorf("不支持的参数: %q", k)
		}
		if v == nil {
			continue
		}
		norm, keep, err := validateOptionValue(spec, v)
		if err != nil {
			return nil, nil, err
		}
		if keep {
			clean[k] = norm
		}
	}

	if len(clean) == 0 {
		return filterUnsupportedExtended(base, schema), nil, nil
	}

	indexByName := make(map[string]int, len(base))
	merged := make([]nodeodx.TaskOption, len(base))
	copy(merged, base)
	for i, opt := range merged {
		indexByName[opt.Name] = i
	}
	for k, v := range clean {
		if k == KeepSourceMeshOptionKey {
			// AeroMesh 宿主开关，不传递给 ODX 命令行
			continue
		}
		if idx, exists := indexByName[k]; exists {
			merged[idx].Value = v
		} else {
			merged = append(merged, nodeodx.TaskOption{Name: k, Value: v})
		}
	}
	// Always keep host-computed max-concurrency authoritative.
	if idx, exists := indexByName["max-concurrency"]; exists {
		merged[idx].Value = maxConc
	} else {
		merged = append(merged, nodeodx.TaskOption{Name: "max-concurrency", Value: maxConc})
	}
	return filterUnsupportedExtended(merged, schema), clean, nil
}

func validateOptionValue(spec OptionSchemaItem, val any) (any, bool, error) {
	switch spec.Type {
	case "bool":
		switch b := val.(type) {
		case bool:
			return b, true, nil
		case string:
			switch strings.ToLower(strings.TrimSpace(b)) {
			case "true", "1":
				return true, true, nil
			case "false", "0":
				return false, true, nil
			}
		}
		return nil, false, fmt.Errorf("参数 %q 必须为布尔值", spec.Name)

	case "int", "float":
		var num float64
		switch n := val.(type) {
		case float64:
			num = n
		case float32:
			num = float64(n)
		case int:
			num = float64(n)
		case int64:
			num = float64(n)
		case json.Number:
			parsed, err := n.Float64()
			if err != nil {
				return nil, false, fmt.Errorf("参数 %q 必须为有效数字", spec.Name)
			}
			num = parsed
		case string:
			trimmed := strings.TrimSpace(n)
			if trimmed == "" {
				return nil, false, nil
			}
			parsed, err := strconv.ParseFloat(trimmed, 64)
			if err != nil {
				return nil, false, fmt.Errorf("参数 %q 必须为有效数字", spec.Name)
			}
			num = parsed
		default:
			return nil, false, fmt.Errorf("参数 %q 必须为有效数字", spec.Name)
		}
		if math.IsNaN(num) || math.IsInf(num, 0) {
			return nil, false, fmt.Errorf("参数 %q 数值无效", spec.Name)
		}
		if spec.Type == "int" && math.Trunc(num) != num {
			return nil, false, fmt.Errorf("参数 %q 必须为整数", spec.Name)
		}
		if spec.Min != nil && num < *spec.Min {
			return nil, false, fmt.Errorf("参数 %q 不能小于 %v", spec.Name, *spec.Min)
		}
		if spec.Max != nil && num > *spec.Max {
			return nil, false, fmt.Errorf("参数 %q 不能大于 %v", spec.Name, *spec.Max)
		}
		if spec.Type == "int" {
			return int(num), true, nil
		}
		return num, true, nil

	case "enum":
		str := strings.TrimSpace(fmt.Sprint(val))
		if len(spec.Choices) > 0 {
			found := false
			for _, c := range spec.Choices {
				if c == str {
					found = true
					break
				}
			}
			if !found {
				return nil, false, fmt.Errorf("参数 %q 取值不合法，可选值: %s", spec.Name, strings.Join(spec.Choices, ", "))
			}
		}
		return str, true, nil

	default:
		str := strings.TrimSpace(fmt.Sprint(val))
		if str == "" {
			return nil, false, nil
		}
		if spec.Name == "boundary" {
			normalized, _, err := ParseAndValidateBoundary(str)
			if err != nil {
				return nil, false, fmt.Errorf("参数 \"boundary\" 校验失败：%w", err)
			}
			return normalized, true, nil
		}
		return str, true, nil
	}
}

func coerceDefaultValue(typ string, raw any) any {
	switch typ {
	case "bool":
		if b, ok := raw.(bool); ok {
			return b
		}
		return strings.EqualFold(strings.TrimSpace(fmt.Sprint(raw)), "true")
	case "int":
		switch v := raw.(type) {
		case int:
			return v
		case float64:
			return int(v)
		default:
			f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(raw)), 64)
			if err != nil {
				return 0
			}
			return int(f)
		}
	case "float":
		switch v := raw.(type) {
		case float64:
			return v
		case int:
			return float64(v)
		default:
			f, err := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(raw)), 64)
			if err != nil {
				return 0.0
			}
			return f
		}
	default:
		if raw == nil {
			return ""
		}
		s := strings.TrimSpace(fmt.Sprint(raw))
		if s == "None" || s == "<nil>" {
			return ""
		}
		return s
	}
}

func parseDomainBounds(typ string, domain any) (minV, maxV, stepV *float64, choices []string) {
	switch d := domain.(type) {
	case []string:
		if len(d) > 0 {
			cp := make([]string, len(d))
			copy(cp, d)
			return nil, nil, nil, cp
		}
	case []any:
		if len(d) > 0 {
			cp := make([]string, 0, len(d))
			for _, item := range d {
				cp = append(cp, fmt.Sprint(item))
			}
			return nil, nil, nil, cp
		}
	}

	text := strings.TrimSpace(fmt.Sprint(domain))
	if typ == "enum" && strings.HasPrefix(text, "[") && strings.HasSuffix(text, "]") {
		inner := strings.TrimSpace(text[1 : len(text)-1])
		if inner != "" {
			parts := strings.Split(inner, ",")
			cp := make([]string, 0, len(parts))
			for _, p := range parts {
				cp = append(cp, strings.Trim(strings.TrimSpace(p), `"'`))
			}
			return nil, nil, nil, cp
		}
	}

	if typ != "int" && typ != "float" {
		return nil, nil, nil, nil
	}

	step := 0.1
	if typ == "int" {
		step = 1
	}
	stepV = &step

	lower := strings.ToLower(text)
	if m := domainRangeRe.FindStringSubmatch(lower); len(m) == 3 {
		lo, err1 := strconv.ParseFloat(m[1], 64)
		hi, err2 := strconv.ParseFloat(m[2], 64)
		if err1 == nil && err2 == nil {
			return &lo, &hi, stepV, nil
		}
	}
	if m := domainGtRe.FindStringSubmatch(lower); len(m) == 2 {
		base, err := strconv.ParseFloat(m[1], 64)
		if err == nil {
			var lo float64
			if typ == "int" {
				lo = math.Floor(base) + 1
			} else {
				lo = math.Max(0.01, base+0.01)
			}
			return &lo, nil, stepV, nil
		}
	}
	if strings.Contains(lower, "positive") {
		lo := 0.0
		return &lo, nil, stepV, nil
	}
	return nil, nil, stepV, nil
}

func optionsSliceToMap(opts []nodeodx.TaskOption) map[string]any {
	m := make(map[string]any, len(opts))
	for _, o := range opts {
		if BlockedOptionNames[o.Name] {
			continue
		}
		m[o.Name] = o.Value
	}
	return m
}
