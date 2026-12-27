// 文件说明：三维查看器多线框裁剪绘制与编辑 Composable（零 element-plus / turf / 业务 API 依赖，适配 Cesium 1.148.1）。
// 交互参考：useMapDrawing.js（绘制、顶点拖拽、中点插点、删除顶点、撤销、右键/双击闭合、面积计算）。
// 关键原则：闭合后的裁剪框不渲染灰黑半透明填充面，只保留发光线框与可拖拽角点，避免挖洞后遮挡洞口。

import { computed, onUnmounted, ref } from 'vue'

const MAX_POLYGON_VERTICES = 32
const MIN_POINT_DISTANCE = 0.25 // 米，过滤重复连击噪点
const MU_PER_SQM = 1 / 666.6666667
const MAX_UNDO_STEPS = 40
const DEFAULT_BOX_BOTTOM_OFFSET = -0.5 // 相对拾取点高度默认下探 0.5m
const DEFAULT_BOX_TOP_OFFSET = 8.0 // 相对拾取点高度默认上延 8.0m
const MIN_DEFAULT_BOX_HALF_EXTENT = 0.5 // 新建/转换时最小水平半边长（米）
const MIN_BOX_HALF_EXTENT = 0.25 // 编辑时最小水平半边长（米）
const MIN_BOX_HALF_U = 0.25 // 最小垂直半高（米），保证 zMax >= zMin + 0.5m
const MAX_BOX_HALF_EXTENT = 50000 // 安全上限（米）
const MAX_BOX_HALF_U = 10000 // 安全上限（米）
const DROP_LINE_MIN_CLEARANCE = 0.3 // 底高高于参考地面超过此阈值才绘制投影虚线（米）

// ── 几何计算纯函数（局部 ENU 切平面，无外部依赖） ──

function createId(prefix = 'crop') {
  return `${prefix}_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`
}

export function getModeColorHex(mode, selected = false, spatial = false) {
  if (spatial) {
    return selected ? '#64d2ff' : '#29b6f6'
  }
  if (mode === 'keep_inside') {
    return selected ? '#30d158' : '#28b84e'
  }
  return selected ? '#ff9f0a' : '#e08b06'
}

export function normalizeYawRad(rad) {
  if (!Number.isFinite(rad)) return 0
  let a = rad % (Math.PI * 2)
  if (a > Math.PI) a -= Math.PI * 2
  if (a < -Math.PI) a += Math.PI * 2
  return a
}

function clamp(val, min, max) {
  return Math.min(max, Math.max(min, val))
}

function roundCoord(val, digits = 8) {
  const f = 10 ** digits
  return Math.round(val * f) / f
}

/**
 * 基于 OBB 参数计算世界坐标下的 8 个角点（底面 4 点 CCW + 顶面 4 点 CCW）与 ENU 变换矩阵
 * 旋转约定：在 box 中心局部 ENU 平面内绕 +Up(Z) 逆时针旋转 yawRad
 */
export function computeBoxCornersWC(box, Cesium) {
  if (!Cesium || !box || !Array.isArray(box.centerLonLatHeight) || !Array.isArray(box.halfExtents)) {
    return null
  }
  const [lon, lat, hCenter] = box.centerLonLatHeight
  const [he, hn, hu] = box.halfExtents
  const yaw = Number.isFinite(box.yawRad) ? box.yawRad : 0
  const centerWC = Cesium.Cartesian3.fromDegrees(lon, lat, hCenter)
  const enuToFixed = Cesium.Transforms.eastNorthUpToFixedFrame(centerWC)
  const fixedToEnu = Cesium.Matrix4.inverseTransformation(enuToFixed, new Cesium.Matrix4())
  const c = Math.cos(yaw)
  const s = Math.sin(yaw)

  const localCorner = (lx, ly, lz) => {
    const e = lx * c - ly * s
    const n = lx * s + ly * c
    return Cesium.Matrix4.multiplyByPoint(enuToFixed, new Cesium.Cartesian3(e, n, lz), new Cesium.Cartesian3())
  }

  const bottom = [
    localCorner(-he, -hn, -hu),
    localCorner(he, -hn, -hu),
    localCorner(he, hn, -hu),
    localCorner(-he, hn, -hu)
  ]
  const top = [
    localCorner(-he, -hn, hu),
    localCorner(he, -hn, hu),
    localCorner(he, hn, hu),
    localCorner(-he, hn, hu)
  ]
  return { centerWC, enuToFixed, fixedToEnu, bottom, top }
}

function buildBoxFromTwoCorners(p1, p2, Cesium, minHalf = MIN_DEFAULT_BOX_HALF_EXTENT) {
  const c1 = Cesium.Cartographic.fromCartesian(p1)
  if (!c1) return null
  const enuToFixed = Cesium.Transforms.eastNorthUpToFixedFrame(p1)
  const fixedToEnu = Cesium.Matrix4.inverseTransformation(enuToFixed, new Cesium.Matrix4())
  const local2 = Cesium.Matrix4.multiplyByPoint(fixedToEnu, p2, new Cesium.Cartesian3())
  const dx = Math.abs(local2.x)
  const dy = Math.abs(local2.y)
  if (dx < 0.05 && dy < 0.05) return null

  const halfE = clamp(dx * 0.5, minHalf, MAX_BOX_HALF_EXTENT)
  const halfN = clamp(dy * 0.5, minHalf, MAX_BOX_HALF_EXTENT)
  const sx = local2.x >= 0 ? 1 : -1
  const sy = local2.y >= 0 ? 1 : -1
  const centerLocal = new Cesium.Cartesian3(sx * halfE, sy * halfN, 0)
  const centerAtP1 = Cesium.Matrix4.multiplyByPoint(enuToFixed, centerLocal, new Cesium.Cartesian3())
  const cc = Cesium.Cartographic.fromCartesian(centerAtP1)
  if (!cc) return null

  const baseH = Number.isFinite(c1.height) ? c1.height : 0
  const zMin = baseH + DEFAULT_BOX_BOTTOM_OFFSET
  const zMax = baseH + DEFAULT_BOX_TOP_OFFSET
  const hCenter = (zMin + zMax) * 0.5
  const halfU = (zMax - zMin) * 0.5

  const box = {
    centerLonLatHeight: [
      roundCoord(Cesium.Math.toDegrees(cc.longitude), 8),
      roundCoord(Cesium.Math.toDegrees(cc.latitude), 8),
      roundCoord(hCenter, 3)
    ],
    halfExtents: [roundCoord(halfE, 3), roundCoord(halfN, 3), roundCoord(halfU, 3)],
    yawRad: 0
  }
  return {
    box,
    zRange: [roundCoord(zMin, 3), roundCoord(zMax, 3)],
    corners: computeBoxCornersWC(box, Cesium)
  }
}

const BOX_CORNER_SIGNS = [
  [-1, -1],
  [1, -1],
  [1, 1],
  [-1, 1]
]

function syncBoxShapeGeometry(shape, Cesium) {
  if (!shape?.spatial || !shape.box || !Cesium) return null
  const [lon, lat, hCenter] = shape.box.centerLonLatHeight
  const [he, hn, hu] = shape.box.halfExtents
  const clampedHe = clamp(Number(he) || MIN_BOX_HALF_EXTENT, MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
  const clampedHn = clamp(Number(hn) || MIN_BOX_HALF_EXTENT, MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
  const clampedHu = clamp(Number(hu) || MIN_BOX_HALF_U, MIN_BOX_HALF_U, MAX_BOX_HALF_U)
  const yaw = normalizeYawRad(Number(shape.box.yawRad) || 0)
  shape.box = {
    centerLonLatHeight: [roundCoord(Number(lon), 8), roundCoord(Number(lat), 8), roundCoord(Number(hCenter), 3)],
    halfExtents: [roundCoord(clampedHe, 3), roundCoord(clampedHn, 3), roundCoord(clampedHu, 3)],
    yawRad: roundCoord(yaw, 6)
  }
  shape.zRange = [roundCoord(shape.box.centerLonLatHeight[2] - clampedHu, 3), roundCoord(shape.box.centerLonLatHeight[2] + clampedHu, 3)]
  const geom = computeBoxCornersWC(shape.box, Cesium)
  if (geom) {
    shape.positions = geom.bottom
  }
  return geom
}

export function formatDistanceMeters(m) {
  if (!Number.isFinite(m)) return '0 m'
  return m >= 1000 ? `${(m / 1000).toFixed(2)} km` : `${m.toFixed(1)} m`
}

export function formatAreaWithMu(sqm) {
  if (!Number.isFinite(sqm) || sqm <= 0) return '0 m² (0.00 亩)'
  const mu = sqm * MU_PER_SQM
  const sqmText = sqm >= 1e6 ? `${(sqm / 1e6).toFixed(3)} km²` : `${sqm.toFixed(1)} m²`
  return `${sqmText} (${mu.toFixed(2)} 亩)`
}

/**
 * 计算点集的局部 ENU 参考系与二维平面坐标 [east, north][]
 */
export function computeEnuFrame(positions, Cesium) {
  if (!Cesium || !Array.isArray(positions) || positions.length === 0) {
    return null
  }
  const sum = new Cesium.Cartesian3(0, 0, 0)
  for (const p of positions) {
    Cesium.Cartesian3.add(sum, p, sum)
  }
  const originWC = Cesium.Cartesian3.multiplyByScalar(sum, 1 / positions.length, new Cesium.Cartesian3())
  const enuToFixed = Cesium.Transforms.eastNorthUpToFixedFrame(originWC)
  const fixedToEnu = Cesium.Matrix4.inverseTransformation(enuToFixed, new Cesium.Matrix4())
  const eastWC = Cesium.Matrix4.getColumn(enuToFixed, 0, new Cesium.Cartesian4())
  const northWC = Cesium.Matrix4.getColumn(enuToFixed, 1, new Cesium.Cartesian4())
  const upWC = Cesium.Matrix4.getColumn(enuToFixed, 2, new Cesium.Cartesian4())

  const enuPts = positions.map((p) => {
    const local = Cesium.Matrix4.multiplyByPoint(fixedToEnu, p, new Cesium.Cartesian3())
    return [local.x, local.y]
  })
  return { originWC, eastWC, northWC, upWC, enuToFixed, fixedToEnu, enuPts }
}

/**
 * 二维多边形有向面积（CCW 为正，CW 为负）
 */
export function calcSignedArea2D(pts) {
  if (!Array.isArray(pts) || pts.length < 3) return 0
  let s = 0
  for (let i = 0; i < pts.length; i++) {
    const [x1, y1] = pts[i]
    const [x2, y2] = pts[(i + 1) % pts.length]
    s += x1 * y2 - x2 * y1
  }
  return 0.5 * s
}

/**
 * 规范化为逆时针顶点顺序（不修改原数组）
 */
export function ensureCCW2D(pts) {
  if (!Array.isArray(pts) || pts.length < 3) return [...(pts || [])]
  return calcSignedArea2D(pts) < 0 ? [...pts].reverse() : [...pts]
}

/**
 * 检查二维简单多边形是否为凸多边形
 */
export function isConvexPolygon2D(pts) {
  if (!Array.isArray(pts) || pts.length < 3) return false
  let sign = 0
  const n = pts.length
  for (let i = 0; i < n; i++) {
    const a = pts[i]
    const b = pts[(i + 1) % n]
    const c = pts[(i + 2) % n]
    const cross = (b[0] - a[0]) * (c[1] - b[1]) - (b[1] - a[1]) * (c[0] - b[0])
    if (Math.abs(cross) < 1e-9) continue
    const cur = cross > 0 ? 1 : -1
    if (sign === 0) sign = cur
    else if (sign !== cur) return false
  }
  return sign !== 0
}

/**
 * Andrew 单调链凸包算法，返回逆时针凸包顶点 [x, y][]
 */
export function convexHull2D(pts) {
  if (!Array.isArray(pts) || pts.length <= 3) return ensureCCW2D(pts)
  const sorted = [...pts].sort((a, b) => (a[0] === b[0] ? a[1] - b[1] : a[0] - b[0]))
  const cross = (o, a, b) => (a[0] - o[0]) * (b[1] - o[1]) - (a[1] - o[1]) * (b[0] - o[0])
  const lower = []
  for (const p of sorted) {
    while (lower.length >= 2 && cross(lower[lower.length - 2], lower[lower.length - 1], p) <= 0) {
      lower.pop()
    }
    lower.push(p)
  }
  const upper = []
  for (let i = sorted.length - 1; i >= 0; i--) {
    const p = sorted[i]
    while (upper.length >= 2 && cross(upper[upper.length - 2], upper[upper.length - 1], p) <= 0) {
      upper.pop()
    }
    upper.push(p)
  }
  lower.pop()
  upper.pop()
  return lower.concat(upper)
}

function segmentsIntersect2D(a, b, c, d) {
  const cross = (o, p, q) => (p[0] - o[0]) * (q[1] - o[1]) - (p[1] - o[1]) * (q[0] - o[0])
  const d1 = cross(a, b, c)
  const d2 = cross(a, b, d)
  const d3 = cross(c, d, a)
  const d4 = cross(c, d, b)
  if (((d1 > 0 && d2 < 0) || (d1 < 0 && d2 > 0)) && ((d3 > 0 && d4 < 0) || (d3 < 0 && d4 > 0))) {
    return true
  }
  const onSeg = (p, q, r) =>
    Math.min(p[0], r[0]) - 1e-9 <= q[0] &&
    q[0] <= Math.max(p[0], r[0]) + 1e-9 &&
    Math.min(p[1], r[1]) - 1e-9 <= q[1] &&
    q[1] <= Math.max(p[1], r[1]) + 1e-9
  if (Math.abs(d1) < 1e-9 && onSeg(a, c, b)) return true
  if (Math.abs(d2) < 1e-9 && onSeg(a, d, b)) return true
  if (Math.abs(d3) < 1e-9 && onSeg(c, a, d)) return true
  if (Math.abs(d4) < 1e-9 && onSeg(c, b, d)) return true
  return false
}

/**
 * 检测多边形非相邻边是否自相交
 */
export function isSelfIntersecting2D(pts) {
  const n = pts?.length || 0
  if (n < 4) return false
  for (let i = 0; i < n; i++) {
    const a = pts[i]
    const b = pts[(i + 1) % n]
    for (let j = i + 2; j < n; j++) {
      if (i === 0 && j === n - 1) continue
      const c = pts[j]
      const d = pts[(j + 1) % n]
      if (segmentsIntersect2D(a, b, c, d)) return true
    }
  }
  return false
}

export function calcPolygonArea(positions, Cesium) {
  if (!Cesium || !Array.isArray(positions) || positions.length < 3) {
    return { sqm: 0, mu: 0 }
  }
  const frame = computeEnuFrame(positions, Cesium)
  if (!frame) return { sqm: 0, mu: 0 }
  const sqm = Math.abs(calcSignedArea2D(frame.enuPts))
  return { sqm, mu: sqm * MU_PER_SQM }
}

export function calcPerimeterMeters(positions, Cesium) {
  if (!Cesium || !Array.isArray(positions) || positions.length < 2) return 0
  let total = 0
  for (let i = 0; i < positions.length; i++) {
    total += Cesium.Cartesian3.distance(positions[i], positions[(i + 1) % positions.length])
  }
  return total
}

export function positionsToWgs84(positions, Cesium) {
  if (!Cesium || !Array.isArray(positions)) return []
  return positions.map((p) => {
    const c = Cesium.Cartographic.fromCartesian(p)
    return [
      Number(Cesium.Math.toDegrees(c.longitude).toFixed(8)),
      Number(Cesium.Math.toDegrees(c.latitude).toFixed(8)),
      Number((c.height || 0).toFixed(3))
    ]
  })
}

export function buildBoundaryGeoJSON(shape, Cesium) {
  if (!Cesium || !shape || !Array.isArray(shape.positions) || shape.positions.length < 3) {
    throw new Error('请选择至少包含 3 个顶点的裁剪线框')
  }
  const frame = computeEnuFrame(shape.positions, Cesium)
  if (!frame) {
    throw new Error('无法计算线框局部坐标系')
  }
  if (isSelfIntersecting2D(frame.enuPts)) {
    throw new Error('该线框存在自相交边，请调整顶点后再导出 boundary GeoJSON')
  }
  const sqm = Math.abs(calcSignedArea2D(frame.enuPts))
  if (sqm <= 1) {
    throw new Error('线框面积必须大于 1 m² 才能导出 boundary GeoJSON')
  }
  const ccwIndices = calcSignedArea2D(frame.enuPts) < 0
    ? shape.positions.map((_, i) => i).reverse()
    : shape.positions.map((_, i) => i)

  const ring = ccwIndices.map((idx) => {
    const c = Cesium.Cartographic.fromCartesian(shape.positions[idx])
    return [
      Number(Cesium.Math.toDegrees(c.longitude).toFixed(8)),
      Number(Cesium.Math.toDegrees(c.latitude).toFixed(8))
    ]
  })
  ring.push([ring[0][0], ring[0][1]])

  return {
    type: 'FeatureCollection',
    features: [
      {
        type: 'Feature',
        properties: {
          name: shape.name || '建模范围',
          source: 'AeroMesh Viewer Crop',
          areaSqM: Number(sqm.toFixed(2)),
          areaMu: Number((sqm * MU_PER_SQM).toFixed(4))
        },
        geometry: {
          type: 'Polygon',
          coordinates: [ring]
        }
      }
    ]
  }
}

/**
 * 基于两个对角点在第一点局部 ENU 切平面上生成 4 个矩形角点（Cartesian3[]）
 */
function buildRectangleCorners(p1, p2, Cesium) {
  const enuToFixed = Cesium.Transforms.eastNorthUpToFixedFrame(p1)
  const fixedToEnu = Cesium.Matrix4.inverseTransformation(enuToFixed, new Cesium.Matrix4())
  const local2 = Cesium.Matrix4.multiplyByPoint(fixedToEnu, p2, new Cesium.Cartesian3())
  if (Math.abs(local2.x) < 0.05 || Math.abs(local2.y) < 0.05) {
    return null
  }
  const c2 = Cesium.Matrix4.multiplyByPoint(enuToFixed, new Cesium.Cartesian3(local2.x, 0, 0), new Cesium.Cartesian3())
  const c3 = Cesium.Matrix4.multiplyByPoint(enuToFixed, new Cesium.Cartesian3(local2.x, local2.y, 0), new Cesium.Cartesian3())
  const c4 = Cesium.Matrix4.multiplyByPoint(enuToFixed, new Cesium.Cartesian3(0, local2.y, 0), new Cesium.Cartesian3())
  return [Cesium.Cartesian3.clone(p1), c2, c3, c4]
}

// ── Composable 主体 ──

export function useCropDrawing(getViewer, options = {}) {
  const getCesium = options.getCesium || (() => (typeof window !== 'undefined' ? window.Cesium : null))
  const getReferenceCenter = options.getReferenceCenter || (() => null)
  const onChange = options.onChange || null
  const onStatus = options.onStatus || null
  const onContextMenu = options.onContextMenu || null

  const drawMode = ref(null) // null | 'polygon' | 'rectangle' | 'box'
  const nextDrawMode = ref('keep_inside') // 新画框默认模式：keep_inside | cut_inside
  const shapes = ref([]) // planar: { id, name, kind, mode, visible, spatial: false, positions, areaSqM, areaMu, perimeterM }; box: + { spatial: true, zRange, box }
  const selectedShapeId = ref(null)
  const selectedNodeIndex = ref(null)
  const isDraggingNode = ref(false)
  const previewVertexCount = ref(0)
  const undoDepth = ref(0)
  const redoDepth = ref(0)
  const showSegmentLabels = ref(true)
  const flatGroundMode = ref(false)
  const flatGroundTerrainOn = ref(false)

  const isDrawing = computed(() => drawMode.value !== null)
  const canUndo = computed(() => (isDrawing.value ? drawPositions.length > 0 : undoDepth.value > 0))
  const canRedo = computed(() => !isDrawing.value && redoDepth.value > 0)
  const selectedShape = computed(() => shapes.value.find((s) => s.id === selectedShapeId.value) || null)

  // 非响应式存储 Cesium 实体与处理器，避免 Vue Proxy 包装 Cesium 对象
  const entityMap = new Map() // shapeId -> Cesium.Entity[]
  let previewEntities = []
  let previewLabel = null
  let drawPositions = []
  let movePositions = []
  let rectAnchor = null
  let rectPreviewCorners = []
  let boxPreview = null // { box, zRange, corners }
  let drawHandler = null
  let selectHandler = null
  let savedCameraState = null

  // 拖拽状态
  let dragShapeId = null
  let dragKind = null // 'planarNode' | 'planarMid' | 'boxResize' | 'boxMove' | 'boxElevate' | 'boxTopHandle' | 'boxBottomHandle' | 'prismNode' | 'prismMove' | 'prismElevate' | 'prismTopHandle' | 'prismBottomHandle'
  let dragNodeIndex = null
  let dragIsMid = false
  let dragInsertAt = null
  let dragMoved = false
  let dragSnapshot = null
  let dragStartWinY = 0
  let dragStartCenterH = 0
  let dragStartZMin = 0
  let dragStartZMax = 0
  let dragStartCenterWC = null
  let dragStartPlaneHit = null
  let dragStartPositions = null
  let dragStartNodePos = null
  let dragIsTopCorner = false
  let dragBoxStartGeom = null
  let dragBoxFixedLocal = null

  // 撤销 / 重做栈（保存序列化快照）
  const undoStack = []
  const redoStack = []

  function emitStatus(msg, isError = false) {
    if (typeof onStatus === 'function') onStatus(msg, isError)
  }

  function emitChange() {
    if (typeof onChange === 'function') onChange(shapes.value)
  }

  function requestRender() {
    const v = getViewer()
    if (v && !v.isDestroyed?.()) {
      v.scene.requestRender()
    }
  }

  function safeRemove(entity) {
    const v = getViewer()
    if (!v || v.isDestroyed?.() || !entity) return
    try {
      v.entities.remove(entity)
    } catch {
      /* ignore */
    }
  }

  function removeShapeEntities(shapeId) {
    const list = entityMap.get(shapeId)
    if (list) {
      for (const e of list) safeRemove(e)
      entityMap.delete(shapeId)
    }
  }

  function clearPreviewEntities() {
    for (const e of previewEntities) safeRemove(e)
    previewEntities = []
    if (previewLabel) {
      safeRemove(previewLabel)
      previewLabel = null
    }
  }

  function saveCameraFlags() {
    const v = getViewer()
    if (!v || savedCameraState) return
    const ctrl = v.scene.screenSpaceCameraController
    savedCameraState = {
      enableRotate: ctrl.enableRotate,
      enableTranslate: ctrl.enableTranslate,
      enableZoom: ctrl.enableZoom,
      enableTilt: ctrl.enableTilt,
      enableLook: ctrl.enableLook
    }
    ctrl.enableRotate = false
    ctrl.enableTranslate = false
    ctrl.enableZoom = false
    ctrl.enableTilt = false
    ctrl.enableLook = false
  }

  function restoreCameraFlags() {
    const v = getViewer()
    if (!v || !savedCameraState) return
    const ctrl = v.scene.screenSpaceCameraController
    ctrl.enableRotate = savedCameraState.enableRotate
    ctrl.enableTranslate = savedCameraState.enableTranslate
    ctrl.enableZoom = savedCameraState.enableZoom
    ctrl.enableTilt = savedCameraState.enableTilt
    ctrl.enableLook = savedCameraState.enableLook
    savedCameraState = null
  }

  function setCanvasCursor(cursor) {
    const v = getViewer()
    if (v && !v.isDestroyed?.() && v.canvas) {
      v.canvas.style.cursor = cursor || ''
    }
  }

  function updateShapeMetrics(shape) {
    const Cesium = getCesium()
    if (!Cesium || !shape?.positions) return
    const area = calcPolygonArea(shape.positions, Cesium)
    shape.areaSqM = area.sqm
    shape.areaMu = area.mu
    shape.perimeterM = calcPerimeterMeters(shape.positions, Cesium)
  }

  function getGroundReferenceHeight(shape = null) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!Cesium) return 0

    let lon = null
    let lat = null
    if (shape?.spatial && shape.box?.centerLonLatHeight) {
      lon = shape.box.centerLonLatHeight[0]
      lat = shape.box.centerLonLatHeight[1]
    } else if (shape?.positions?.length) {
      const c = Cesium.Cartographic.fromCartesian(shape.positions[0])
      if (c) {
        lon = Cesium.Math.toDegrees(c.longitude)
        lat = Cesium.Math.toDegrees(c.latitude)
      }
    }

    if (v && !v.isDestroyed?.() && v.scene?.globe?.show && lon !== null && lat !== null) {
      const tp = v.terrainProvider
      const isEllipsoid = tp && Cesium.EllipsoidTerrainProvider && tp instanceof Cesium.EllipsoidTerrainProvider
      if (!isEllipsoid) {
        const gh = v.scene.globe.getHeight(Cesium.Cartographic.fromDegrees(lon, lat))
        if (Number.isFinite(gh)) return roundCoord(gh, 3)
      }
    }

    const ref = getReferenceCenter()
    if (ref?.center) {
      const rc = Cesium.Cartographic.fromCartesian(ref.center)
      if (rc && Number.isFinite(rc.height)) {
        return roundCoord(rc.height, 3)
      }
    }
    return 0
  }

  function serializeShapesSnapshot() {
    const Cesium = getCesium()
    if (!Cesium) return []
    return shapes.value.map((s) => {
      if (s.spatial && s.kind === 'prism') {
        return {
          id: s.id,
          name: s.name,
          kind: 'prism',
          mode: 'cut_inside',
          visible: s.visible !== false,
          spatial: true,
          zRange: s.zRange ? [s.zRange[0], s.zRange[1]] : null,
          wgs84: positionsToWgs84(s.positions, Cesium)
        }
      }
      if (s.spatial && s.box) {
        return {
          id: s.id,
          name: s.name,
          kind: 'box',
          mode: 'cut_inside',
          visible: s.visible !== false,
          spatial: true,
          zRange: s.zRange ? [s.zRange[0], s.zRange[1]] : null,
          box: {
            centerLonLatHeight: [...s.box.centerLonLatHeight],
            halfExtents: [...s.box.halfExtents],
            yawRad: s.box.yawRad
          },
          wgs84: positionsToWgs84(s.positions, Cesium)
        }
      }
      return {
        id: s.id,
        name: s.name,
        kind: s.kind,
        mode: s.mode,
        visible: s.visible !== false,
        spatial: false,
        wgs84: positionsToWgs84(s.positions, Cesium)
      }
    })
  }

  function pushUndoSnapshot(snapshot = null, clearRedo = true) {
    const snap = snapshot || serializeShapesSnapshot()
    undoStack.push(snap)
    if (undoStack.length > MAX_UNDO_STEPS) {
      undoStack.shift()
    }
    undoDepth.value = undoStack.length
    if (clearRedo) {
      redoStack.length = 0
      redoDepth.value = 0
    }
  }

  function applySnapshot(snap) {
    const Cesium = getCesium()
    const v = getViewer()
    if (!Cesium || !v) return
    for (const s of shapes.value) removeShapeEntities(s.id)
    shapes.value = snap.map((item) => {
      if (item.spatial && item.kind === 'prism') {
        const zr = item.zRange ? [item.zRange[0], item.zRange[1]] : [0, 8]
        const s = {
          id: item.id,
          name: item.name,
          kind: 'prism',
          mode: 'cut_inside',
          visible: item.visible !== false,
          spatial: true,
          zRange: zr,
          positions: (item.wgs84 || []).map((c) => Cesium.Cartesian3.fromDegrees(c[0], c[1], zr[0])),
          areaSqM: 0,
          areaMu: 0,
          perimeterM: 0
        }
        updateShapeMetrics(s)
        return s
      }
      if (item.spatial && item.box) {
        const s = {
          id: item.id,
          name: item.name,
          kind: 'box',
          mode: 'cut_inside',
          visible: item.visible !== false,
          spatial: true,
          positions: [],
          zRange: item.zRange ? [item.zRange[0], item.zRange[1]] : [0, 8],
          box: {
            centerLonLatHeight: [...item.box.centerLonLatHeight],
            halfExtents: [...item.box.halfExtents],
            yawRad: Number(item.box.yawRad) || 0
          },
          areaSqM: 0,
          areaMu: 0,
          perimeterM: 0
        }
        syncBoxShapeGeometry(s, Cesium)
        updateShapeMetrics(s)
        return s
      }
      const s = {
        id: item.id,
        name: item.name,
        kind: item.kind,
        mode: item.mode,
        visible: item.visible !== false,
        spatial: false,
        positions: (item.wgs84 || []).map((c) => Cesium.Cartesian3.fromDegrees(c[0], c[1], c[2] || 0)),
        areaSqM: 0,
        areaMu: 0,
        perimeterM: 0
      }
      updateShapeMetrics(s)
      return s
    })
    if (!shapes.value.some((s) => s.id === selectedShapeId.value)) {
      selectedShapeId.value = shapes.value[0]?.id || null
      selectedNodeIndex.value = null
    }
    renderAllShapes()
    setupSelectHandler()
    emitChange()
  }

  // ── 三级拾取：模型/地形深度 → 地球表面 → 目标中心参考切面 ──

  function isReasonableWorldPoint(pos, Cesium) {
    if (!pos || !Cesium.defined(pos)) return false
    const mag = Cesium.Cartesian3.magnitude(pos)
    if (!Number.isFinite(mag) || mag < 6000000 || mag > 7000000) return false
    const ref = getReferenceCenter()
    if (ref?.center) {
      const maxDist = Math.max((ref.radius || 100) * 25, 25000)
      if (Cesium.Cartesian3.distance(pos, ref.center) > maxDist) return false
    }
    return true
  }

  function toDisplayPosition(pos, Cesium) {
    if (!pos || !Cesium || !flatGroundMode.value) return pos
    const c = Cesium.Cartographic.fromCartesian(pos)
    if (!c) return pos
    return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, 0)
  }

  function toDisplayPositions(positions, Cesium) {
    if (!Array.isArray(positions)) return []
    if (!flatGroundMode.value) return positions
    return positions.map((p) => toDisplayPosition(p, Cesium))
  }

  function getClosedDisplayPositions(positions, Cesium) {
    const disp = toDisplayPositions(positions, Cesium)
    return disp.length >= 3 ? [...disp, disp[0]] : [...disp]
  }

  function getDisplayMidpoint(a, b, Cesium) {
    const da = toDisplayPosition(a, Cesium)
    const db = toDisplayPosition(b, Cesium)
    const mid = Cesium.Cartesian3.midpoint(da, db, new Cesium.Cartesian3())
    return flatGroundMode.value ? toDisplayPosition(mid, Cesium) : mid
  }

  function toHitTestPosition(pos, Cesium) {
    if (!pos || !Cesium || !flatGroundMode.value) return pos
    const v = getViewer()
    const c = Cesium.Cartographic.fromCartesian(pos)
    if (!c) return pos
    let h = 0
    if (flatGroundTerrainOn.value && v?.scene?.globe) {
      const sampled = v.scene.globe.getHeight(c)
      if (Number.isFinite(sampled)) h = sampled
    }
    return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, h)
  }

  function pickWorldPosition(screenPos) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return null
    const scene = v.scene

    // 平面底图模式（仅正射 DOM / 卫星 / 地形，三维图层已隐藏）：直接拾取地球表面，避开深度缓冲残影
    if (flatGroundMode.value) {
      const ray = v.camera.getPickRay(screenPos)
      if (!ray) return null
      if (flatGroundTerrainOn.value && scene.globe?.show) {
        const globePos = scene.globe.pick(ray, scene)
        if (isReasonableWorldPoint(globePos, Cesium)) return globePos
      }
      const ellipPos = v.camera.pickEllipsoid(screenPos, scene.globe?.ellipsoid)
      return ellipPos && Cesium.defined(ellipPos) ? ellipPos : null
    }

    // 1. 模型 / 地形深度缓冲区
    if (scene.pickPositionSupported) {
      try {
        const pos = scene.pickPosition(screenPos)
        if (isReasonableWorldPoint(pos, Cesium)) return pos
      } catch {
        /* ignore */
      }
    }

    // 2. 地球表面
    const ray = v.camera.getPickRay(screenPos)
    if (!ray) return null
    if (scene.globe?.show) {
      const globePos = scene.globe.pick(ray, scene)
      if (isReasonableWorldPoint(globePos, Cesium)) return globePos
    }

    // 3. 目标中心水平参考切面（纯高斯 / 隐藏地球也能流畅画框）
    const ref = getReferenceCenter()
    if (ref?.center) {
      const normal = Cesium.Cartesian3.normalize(ref.center, new Cesium.Cartesian3())
      const plane = Cesium.Plane.fromPointNormal(ref.center, normal)
      const planePos = Cesium.IntersectionTests.rayPlane(ray, plane, new Cesium.Cartesian3())
      if (isReasonableWorldPoint(planePos, Cesium)) return planePos
    }

    // 4. 兜底椭球面
    const ellipPos = v.camera.pickEllipsoid(screenPos, scene.globe?.ellipsoid)
    return ellipPos && Cesium.defined(ellipPos) ? ellipPos : null
  }

  /**
   * 参考 useMapDrawing.js：穿透拾取裁剪线框实体（避免被下方 3D 模型抢占）
   */
  function pickCropEntity(screenPos) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return null
    try {
      const list = v.scene.drillPick(screenPos, 16)
      const handleHit = list.find(
        (item) =>
          item?.id?._cropShapeId &&
          (item.id._cropType === 'boxTopHandle' ||
            item.id._cropType === 'boxBottomHandle' ||
            item.id._cropType === 'prismTopHandle' ||
            item.id._cropType === 'prismBottomHandle')
      )
      if (handleHit) return handleHit.id
      const nodeHit = list.find((item) => item?.id?._cropShapeId && item.id._cropType === 'node')
      if (nodeHit) return nodeHit.id
      const midHit = list.find((item) => item?.id?._cropShapeId && item.id._cropType === 'midNode')
      if (midHit) return midHit.id
      const edgeHit = list.find(
        (item) => item?.id?._cropShapeId && (item.id._cropType === 'boxEdge' || item.id._cropType === 'prismEdge')
      )
      if (edgeHit) return edgeHit.id
      const bodyHit = list.find((item) => item?.id?._cropShapeId && item.id._cropType !== 'boxFace')
      return bodyHit ? bodyHit.id : null
    } catch {
      const single = v.scene.pick(screenPos)
      return single?.id?._cropShapeId ? single.id : null
    }
  }

  // ── 渲染空间立体切盒与 N 边形立体棱柱（纯线框 + 顶/底中心拖拽手柄 + 投影虚线） ──

  function computePrismGeomWC(shape, Cesium) {
    if (!Cesium || !shape || !Array.isArray(shape.positions) || shape.positions.length < 3) return null
    const zr = shape.zRange || [0, 8]
    const zMin = Number(zr[0])
    const zMax = Number(zr[1])
    const bottom = []
    const top = []
    let sumLon = 0
    let sumLat = 0
    for (const p of shape.positions) {
      const c = Cesium.Cartographic.fromCartesian(p)
      if (!c) continue
      sumLon += c.longitude
      sumLat += c.latitude
      bottom.push(Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, zMin))
      top.push(Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, zMax))
    }
    if (bottom.length < 3) return null
    const cLon = sumLon / bottom.length
    const cLat = sumLat / bottom.length
    return {
      bottom,
      top,
      zMin,
      zMax,
      anchorLonLat: [Cesium.Math.toDegrees(cLon), Cesium.Math.toDegrees(cLat)],
      bottomCenter: Cesium.Cartesian3.fromRadians(cLon, cLat, zMin),
      topCenter: Cesium.Cartesian3.fromRadians(cLon, cLat, zMax)
    }
  }

  function getLivePrismGeom(shapeId, Cesium) {
    const cur = shapes.value.find((item) => item.id === shapeId)
    if (!cur || !cur.spatial || cur.kind !== 'prism') return null
    return computePrismGeomWC(cur, Cesium)
  }

  function getLiveBoxGeom(shapeId, Cesium) {
    const cur = shapes.value.find((item) => item.id === shapeId)
    if (!cur || !cur.spatial || !cur.box) return null
    return computeBoxCornersWC(cur.box, Cesium)
  }

  function formatBoxLabelText(shape) {
    if (!shape?.box) return ''
    const [he, hn, hu] = shape.box.halfExtents
    const zMin = shape.zRange?.[0] ?? shape.box.centerLonLatHeight[2] - hu
    const zMax = shape.zRange?.[1] ?? shape.box.centerLonLatHeight[2] + hu
    return `立体 ${formatDistanceMeters(he * 2)}×${formatDistanceMeters(hn * 2)}×${formatDistanceMeters(hu * 2)}\n底 ${zMin.toFixed(1)}m · 顶 ${zMax.toFixed(1)}m`
  }

  function formatPrismLabelText(shape) {
    if (!shape?.zRange) return ''
    const [zMin, zMax] = shape.zRange
    const h = Math.max(0, zMax - zMin)
    return `${shape.positions?.length || 0}点 · 高 ${h.toFixed(1)}m\n底 ${zMin.toFixed(1)}m · 顶 ${zMax.toFixed(1)}m`
  }

  function addVerticalHandles(v, Cesium, entities, shapeId, show, selected, baseColor, geomGetter, isPrism) {
    if (!selected) return
    const handleColor = Cesium.Color.fromCssColorString('#ffd60a')
    // 顶部中心圆点手柄：直接拖拽改顶高 zMax（无遮挡文字标签）
    entities.push(
      v.entities.add({
        show,
        position: new Cesium.CallbackProperty(() => {
          const g = geomGetter()
          return g?.topCenter || Cesium.Cartesian3.ZERO
        }, false),
        point: {
          pixelSize: 11,
          color: handleColor,
          outlineColor: Cesium.Color.fromCssColorString('#14161b'),
          outlineWidth: 2,
          disableDepthTestDistance: Number.POSITIVE_INFINITY
        },
        _cropShapeId: shapeId,
        _cropType: isPrism ? 'prismTopHandle' : 'boxTopHandle'
      })
    )
    // 底部中心圆点手柄：直接拖拽改底高 zMin（无遮挡文字标签）
    entities.push(
      v.entities.add({
        show,
        position: new Cesium.CallbackProperty(() => {
          const g = geomGetter()
          return g?.bottomCenter || Cesium.Cartesian3.ZERO
        }, false),
        point: {
          pixelSize: 11,
          color: baseColor.brighten(0.35, new Cesium.Color()),
          outlineColor: Cesium.Color.fromCssColorString('#14161b'),
          outlineWidth: 2,
          disableDepthTestDistance: Number.POSITIVE_INFINITY
        },
        _cropShapeId: shapeId,
        _cropType: isPrism ? 'prismBottomHandle' : 'boxBottomHandle'
      })
    )
  }

  function renderBoxShape(shape) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium || v.isDestroyed?.() || !shape.box) return
    removeShapeEntities(shape.id)

    const geom = computeBoxCornersWC(shape.box, Cesium)
    if (!geom) return

    const selected = shape.id === selectedShapeId.value
    const baseColor = Cesium.Color.fromCssColorString(getModeColorHex(shape.mode, selected, true))
    const show = shape.visible !== false
    const lineWidth = selected ? 2.6 : 1.9
    const lineMat = baseColor.withAlpha(selected ? 1.0 : 0.88)
    const depthFailMat = baseColor.withAlpha(selected ? 0.8 : 0.52)
    const dropMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(0.6),
      dashLength: 10
    })
    const dropDepthFailMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(0.32),
      dashLength: 10
    })
    const vertEdgeMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(selected ? 0.95 : 0.72),
      dashLength: 10
    })
    const vertEdgeDepthFailMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(selected ? 0.55 : 0.35),
      dashLength: 10
    })
    const faceFillMat = baseColor.withAlpha(selected ? 0.08 : 0.04)
    const capFillMat = baseColor.withAlpha(selected ? 0.14 : 0.07)
    const entities = []
    const getLive = () => {
      const g = getLiveBoxGeom(shape.id, Cesium)
      if (!g) return null
      const cur = shapes.value.find((item) => item.id === shape.id)
      const [lon, lat] = cur.box.centerLonLatHeight
      const zMin = cur.zRange?.[0] ?? cur.box.centerLonLatHeight[2] - cur.box.halfExtents[2]
      const zMax = cur.zRange?.[1] ?? cur.box.centerLonLatHeight[2] + cur.box.halfExtents[2]
      return {
        ...g,
        bottomCenter: Cesium.Cartesian3.fromDegrees(lon, lat, zMin),
        topCenter: Cesium.Cartesian3.fromDegrees(lon, lat, zMax)
      }
    }

    const addBoxEdge = (positionsGetter, dashed = false) => {
      entities.push(
        v.entities.add({
          show,
          polyline: {
            positions: new Cesium.CallbackProperty(positionsGetter, false),
            width: dashed ? Math.max(1.5, lineWidth - 0.5) : lineWidth,
            material: dashed ? vertEdgeMat : lineMat,
            depthFailMaterial: dashed ? vertEdgeDepthFailMat : depthFailMat
          },
          _cropShapeId: shape.id,
          _cropType: 'boxEdge'
        })
      )
    }

    // 半透明顶面（清晰标识立体切盒覆盖范围，不遮挡内部挖洞）
    entities.push(
      v.entities.add({
        show,
        polygon: {
          hierarchy: new Cesium.CallbackProperty(() => {
            const g = getLiveBoxGeom(shape.id, Cesium)
            return g ? new Cesium.PolygonHierarchy(g.top) : undefined
          }, false),
          perPositionHeight: true,
          material: capFillMat,
          outline: false
        },
        _cropShapeId: shape.id,
        _cropType: 'boxFace'
      })
    )
    // 4 个极淡半透明竖向侧面
    for (let i = 0; i < 4; i++) {
      const idx = i
      const nextIdx = (i + 1) % 4
      entities.push(
        v.entities.add({
          show,
          polygon: {
            hierarchy: new Cesium.CallbackProperty(() => {
              const g = getLiveBoxGeom(shape.id, Cesium)
              if (!g) return undefined
              return new Cesium.PolygonHierarchy([g.bottom[idx], g.bottom[nextIdx], g.top[nextIdx], g.top[idx]])
            }, false),
            perPositionHeight: true,
            material: faceFillMat,
            outline: false
          },
          _cropShapeId: shape.id,
          _cropType: 'boxFace'
        })
      )
    }

    // 底框环（4 条边闭合）
    addBoxEdge(() => {
      const g = getLiveBoxGeom(shape.id, Cesium)
      if (!g) return []
      return [g.bottom[0], g.bottom[1], g.bottom[2], g.bottom[3], g.bottom[0]]
    })

    // 顶框环（4 条边闭合）
    addBoxEdge(() => {
      const g = getLiveBoxGeom(shape.id, Cesium)
      if (!g) return []
      return [g.top[0], g.top[1], g.top[2], g.top[3], g.top[0]]
    })

    // 4 条竖边（虚线，一眼区分水平边界与垂直高度）
    for (let i = 0; i < 4; i++) {
      const idx = i
      addBoxEdge(() => {
        const g = getLiveBoxGeom(shape.id, Cesium)
        if (!g) return []
        return [g.bottom[idx], g.top[idx]]
      }, true)
    }

    // 4 条到参考地面的垂直虚线投影（仅当底面高于参考地面 > 0.3m 时绘制）
    for (let i = 0; i < 4; i++) {
      const idx = i
      entities.push(
        v.entities.add({
          show,
          polyline: {
            positions: new Cesium.CallbackProperty(() => {
              const cur = shapes.value.find((item) => item.id === shape.id)
              if (!cur || !cur.spatial || !cur.box) return []
              const groundH = getGroundReferenceHeight(cur)
              const zMin = cur.zRange?.[0] ?? cur.box.centerLonLatHeight[2] - cur.box.halfExtents[2]
              if (zMin - groundH <= DROP_LINE_MIN_CLEARANCE) return []
              const g = computeBoxCornersWC(cur.box, Cesium)
              if (!g) return []
              const bc = Cesium.Cartographic.fromCartesian(g.bottom[idx])
              if (!bc) return []
              const groundPt = Cesium.Cartesian3.fromRadians(bc.longitude, bc.latitude, groundH)
              return [g.bottom[idx], groundPt]
            }, false),
            width: 1.4,
            material: dropMat,
            depthFailMaterial: dropDepthFailMat
          },
          _cropShapeId: shape.id,
          _cropType: 'boxDrop'
        })
      )
    }

    // 8 个可拖拽角点（使用实时 CallbackProperty，拖拽零滞后）
    for (let i = 0; i < 4; i++) {
      const idx = i
      const isNodeSelected = selected && selectedNodeIndex.value === i
      const bottomPointOpts = {
        pixelSize: isNodeSelected ? 11 : selected ? 9 : 6,
        color: isNodeSelected ? Cesium.Color.WHITE : selected ? Cesium.Color.WHITE : baseColor,
        outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
        outlineWidth: isNodeSelected ? 3 : 2,
        disableDepthTestDistance: Number.POSITIVE_INFINITY
      }
      entities.push(
        v.entities.add({
          show,
          position: new Cesium.CallbackProperty(() => getLiveBoxGeom(shape.id, Cesium)?.bottom[idx] || Cesium.Cartesian3.ZERO, false),
          point: bottomPointOpts,
          _cropShapeId: shape.id,
          _cropType: 'node',
          _nodeIndex: i,
          _isTopCorner: false
        })
      )

      const topPointOpts = {
        pixelSize: isNodeSelected ? 10 : selected ? 8 : 5,
        color: isNodeSelected ? Cesium.Color.WHITE : selected ? baseColor.brighten(0.4, new Cesium.Color()) : baseColor,
        outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
        outlineWidth: isNodeSelected ? 2.5 : 1.6,
        disableDepthTestDistance: Number.POSITIVE_INFINITY
      }
      entities.push(
        v.entities.add({
          show,
          position: new Cesium.CallbackProperty(() => getLiveBoxGeom(shape.id, Cesium)?.top[idx] || Cesium.Cartesian3.ZERO, false),
          point: topPointOpts,
          _cropShapeId: shape.id,
          _cropType: 'node',
          _nodeIndex: i,
          _isTopCorner: true
        })
      )
    }

    // 顶/底中心直接升降手柄
    addVerticalHandles(v, Cesium, entities, shape.id, show, selected, baseColor, getLive, false)

    // 选中态：顶部尺寸与高程标签（偏移至上方避让 ▲ 顶高 手柄）
    if (selected && show && showSegmentLabels.value) {
      entities.push(
        v.entities.add({
          position: new Cesium.CallbackProperty(() => getLive()?.topCenter || Cesium.Cartesian3.ZERO, false),
          label: {
            text: new Cesium.CallbackProperty(() => {
              const cur = shapes.value.find((item) => item.id === shape.id)
              return formatBoxLabelText(cur)
            }, false),
            font: '600 22px system-ui, -apple-system, sans-serif',
            scale: 0.5,
            fillColor: Cesium.Color.WHITE,
            showBackground: true,
            backgroundColor: new Cesium.Color(0.05, 0.1, 0.15, 0.84),
            backgroundPadding: new Cesium.Cartesian2(6, 4),
            verticalOrigin: Cesium.VerticalOrigin.BOTTOM,
            pixelOffset: new Cesium.Cartesian2(0, -18),
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          },
          _cropShapeId: shape.id,
          _cropType: 'boxLabel'
        })
      )
    }

    entityMap.set(shape.id, entities)
  }

  function renderPrismShape(shape) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium || v.isDestroyed?.() || !Array.isArray(shape.positions) || shape.positions.length < 3) return
    removeShapeEntities(shape.id)

    const geom = computePrismGeomWC(shape, Cesium)
    if (!geom) return

    const n = geom.bottom.length
    const selected = shape.id === selectedShapeId.value
    const baseColor = Cesium.Color.fromCssColorString(getModeColorHex(shape.mode, selected, true))
    const show = shape.visible !== false
    const lineWidth = selected ? 2.6 : 1.9
    const lineMat = baseColor.withAlpha(selected ? 1.0 : 0.88)
    const depthFailMat = baseColor.withAlpha(selected ? 0.8 : 0.52)
    const dropMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(0.6),
      dashLength: 10
    })
    const dropDepthFailMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(0.32),
      dashLength: 10
    })
    const vertEdgeMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(selected ? 0.95 : 0.72),
      dashLength: 10
    })
    const vertEdgeDepthFailMat = new Cesium.PolylineDashMaterialProperty({
      color: baseColor.withAlpha(selected ? 0.55 : 0.35),
      dashLength: 10
    })
    const faceFillMat = baseColor.withAlpha(selected ? 0.08 : 0.04)
    const capFillMat = baseColor.withAlpha(selected ? 0.14 : 0.07)
    const entities = []
    const getLive = () => getLivePrismGeom(shape.id, Cesium)

    const addEdge = (positionsGetter, dashed = false) => {
      entities.push(
        v.entities.add({
          show,
          polyline: {
            positions: new Cesium.CallbackProperty(positionsGetter, false),
            width: dashed ? Math.max(1.5, lineWidth - 0.5) : lineWidth,
            material: dashed ? vertEdgeMat : lineMat,
            depthFailMaterial: dashed ? vertEdgeDepthFailMat : depthFailMat
          },
          _cropShapeId: shape.id,
          _cropType: 'prismEdge'
        })
      )
    }

    // 半透明顶面（清晰标识 N 边形棱柱水平覆盖范围）
    entities.push(
      v.entities.add({
        show,
        polygon: {
          hierarchy: new Cesium.CallbackProperty(() => {
            const g = getLive()
            return g ? new Cesium.PolygonHierarchy(g.top) : undefined
          }, false),
          perPositionHeight: true,
          material: capFillMat,
          outline: false
        },
        _cropShapeId: shape.id,
        _cropType: 'boxFace'
      })
    )
    // N 个极淡半透明竖向侧面
    for (let i = 0; i < n; i++) {
      const idx = i
      const nextIdx = (i + 1) % n
      entities.push(
        v.entities.add({
          show,
          polygon: {
            hierarchy: new Cesium.CallbackProperty(() => {
              const g = getLive()
              if (!g || !g.bottom[idx] || !g.bottom[nextIdx]) return undefined
              return new Cesium.PolygonHierarchy([g.bottom[idx], g.bottom[nextIdx], g.top[nextIdx], g.top[idx]])
            }, false),
            perPositionHeight: true,
            material: faceFillMat,
            outline: false
          },
          _cropShapeId: shape.id,
          _cropType: 'boxFace'
        })
      )
    }

    // 底环 / 顶环
    addEdge(() => {
      const g = getLive()
      return g ? [...g.bottom, g.bottom[0]] : []
    })
    addEdge(() => {
      const g = getLive()
      return g ? [...g.top, g.top[0]] : []
    })

    // N 条竖边（虚线） + 投影虚线 + 2N 角点
    for (let i = 0; i < n; i++) {
      const idx = i
      addEdge(() => {
        const g = getLive()
        return g && g.bottom[idx] && g.top[idx] ? [g.bottom[idx], g.top[idx]] : []
      }, true)
      entities.push(
        v.entities.add({
          show,
          polyline: {
            positions: new Cesium.CallbackProperty(() => {
              const cur = shapes.value.find((item) => item.id === shape.id)
              if (!cur || !cur.spatial || cur.kind !== 'prism') return []
              const groundH = getGroundReferenceHeight(cur)
              const zMin = cur.zRange?.[0] ?? 0
              if (zMin - groundH <= DROP_LINE_MIN_CLEARANCE) return []
              const g = computePrismGeomWC(cur, Cesium)
              if (!g || !g.bottom[idx]) return []
              const bc = Cesium.Cartographic.fromCartesian(g.bottom[idx])
              if (!bc) return []
              return [g.bottom[idx], Cesium.Cartesian3.fromRadians(bc.longitude, bc.latitude, groundH)]
            }, false),
            width: 1.4,
            material: dropMat,
            depthFailMaterial: dropDepthFailMat
          },
          _cropShapeId: shape.id,
          _cropType: 'boxDrop'
        })
      )

      const isNodeSelected = selected && selectedNodeIndex.value === i
      entities.push(
        v.entities.add({
          show,
          position: new Cesium.CallbackProperty(() => getLive()?.bottom[idx] || Cesium.Cartesian3.ZERO, false),
          point: {
            pixelSize: isNodeSelected ? 11 : selected ? 9 : 6,
            color: isNodeSelected ? Cesium.Color.WHITE : selected ? Cesium.Color.WHITE : baseColor,
            outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
            outlineWidth: isNodeSelected ? 3 : 2,
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          },
          _cropShapeId: shape.id,
          _cropType: 'node',
          _nodeIndex: i,
          _isTopCorner: false
        })
      )
      entities.push(
        v.entities.add({
          show,
          position: new Cesium.CallbackProperty(() => getLive()?.top[idx] || Cesium.Cartesian3.ZERO, false),
          point: {
            pixelSize: isNodeSelected ? 10 : selected ? 8 : 5,
            color: isNodeSelected ? Cesium.Color.WHITE : selected ? baseColor.brighten(0.4, new Cesium.Color()) : baseColor,
            outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
            outlineWidth: isNodeSelected ? 2.5 : 1.6,
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          },
          _cropShapeId: shape.id,
          _cropType: 'node',
          _nodeIndex: i,
          _isTopCorner: true
        })
      )
    }

    // 顶/底中心直接升降手柄
    addVerticalHandles(v, Cesium, entities, shape.id, show, selected, baseColor, getLive, true)

    // 顶部尺寸标签
    if (selected && show && showSegmentLabels.value) {
      entities.push(
        v.entities.add({
          position: new Cesium.CallbackProperty(() => getLive()?.topCenter || Cesium.Cartesian3.ZERO, false),
          label: {
            text: new Cesium.CallbackProperty(() => {
              const cur = shapes.value.find((item) => item.id === shape.id)
              return formatPrismLabelText(cur)
            }, false),
            font: '600 22px system-ui, -apple-system, sans-serif',
            scale: 0.5,
            fillColor: Cesium.Color.WHITE,
            showBackground: true,
            backgroundColor: new Cesium.Color(0.05, 0.1, 0.15, 0.84),
            backgroundPadding: new Cesium.Cartesian2(6, 4),
            verticalOrigin: Cesium.VerticalOrigin.BOTTOM,
            pixelOffset: new Cesium.Cartesian2(0, -18),
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          },
          _cropShapeId: shape.id,
          _cropType: 'boxLabel'
        })
      )
    }

    entityMap.set(shape.id, entities)
  }

  // ── 渲染闭合线框（无灰黑半透明遮挡填充，挖洞彻底通透） ──

  function renderShape(shape) {
    if (shape?.spatial) {
      if (shape.kind === 'prism') renderPrismShape(shape)
      else renderBoxShape(shape)
      return
    }
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium || v.isDestroyed?.()) return
    removeShapeEntities(shape.id)

    const pos = shape.positions
    if (!pos || pos.length < 2) return
    const selected = shape.id === selectedShapeId.value
    const baseColor = Cesium.Color.fromCssColorString(getModeColorHex(shape.mode, selected))
    const show = shape.visible !== false
    const entities = []

    const isFlat = flatGroundMode.value
    const clampToTerrain = isFlat && flatGroundTerrainOn.value
    const closedPos = getClosedDisplayPositions(pos, Cesium)

    // 清晰闭合线框（3D 模式保留静态坐标 + depthFailMaterial；平面底图模式贴地/贴椭球消除视差）
    const polylineOpts = {
      positions: closedPos,
      width: selected ? 2.5 : 2.0,
      material: baseColor.withAlpha(selected ? 1.0 : 0.9)
    }
    if (clampToTerrain) {
      polylineOpts.clampToGround = true
      polylineOpts.classificationType = Cesium.ClassificationType.TERRAIN
    } else if (!isFlat) {
      polylineOpts.depthFailMaterial = baseColor.withAlpha(selected ? 1.0 : 0.9)
    }

    entities.push(
      v.entities.add({
        show,
        polyline: polylineOpts,
        _cropShapeId: shape.id,
        _cropType: 'body'
      })
    )

    // 可拖拽顶点角点
    for (let i = 0; i < pos.length; i++) {
      const isNodeSelected = selected && selectedNodeIndex.value === i
      const pointOpts = {
        pixelSize: isNodeSelected ? 11 : selected ? 9 : 6,
        color: isNodeSelected ? Cesium.Color.fromCssColorString('#ffffff') : selected ? Cesium.Color.WHITE : baseColor,
        outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
        outlineWidth: isNodeSelected ? 3 : 2,
        disableDepthTestDistance: Number.POSITIVE_INFINITY
      }
      if (clampToTerrain) {
        pointOpts.heightReference = Cesium.HeightReference.CLAMP_TO_GROUND
      }
      entities.push(
        v.entities.add({
          show,
          position: toDisplayPosition(pos[i], Cesium),
          point: pointOpts,
          _cropShapeId: shape.id,
          _cropType: 'node',
          _nodeIndex: i
        })
      )
    }

    // 选中态：边中点插入柄 + 边长标签
    if (selected && show && pos.length >= 3) {
      for (let i = 0; i < pos.length; i++) {
        const a = pos[i]
        const b = pos[(i + 1) % pos.length]
        const mid = getDisplayMidpoint(a, b, Cesium)

        const midPointOpts = {
          pixelSize: 6,
          color: Cesium.Color.WHITE.withAlpha(0.72),
          outlineColor: baseColor,
          outlineWidth: 1.2,
          disableDepthTestDistance: Number.POSITIVE_INFINITY
        }
        if (clampToTerrain) {
          midPointOpts.heightReference = Cesium.HeightReference.CLAMP_TO_GROUND
        }
        entities.push(
          v.entities.add({
            position: mid,
            point: midPointOpts,
            _cropShapeId: shape.id,
            _cropType: 'midNode',
            _midInsertAt: i + 1
          })
        )

        if (showSegmentLabels.value) {
          const dist = Cesium.Cartesian3.distance(a, b)
          const labelOpts = {
            text: formatDistanceMeters(dist),
            font: '600 22px system-ui, -apple-system, sans-serif',
            scale: 0.5,
            fillColor: Cesium.Color.WHITE,
            showBackground: true,
            backgroundColor: new Cesium.Color(0.08, 0.08, 0.1, 0.78),
            backgroundPadding: new Cesium.Cartesian2(5, 3),
            verticalOrigin: Cesium.VerticalOrigin.BOTTOM,
            pixelOffset: new Cesium.Cartesian2(0, -6),
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          }
          if (clampToTerrain) {
            labelOpts.heightReference = Cesium.HeightReference.CLAMP_TO_GROUND
          }
          entities.push(
            v.entities.add({
              position: mid,
              label: labelOpts,
              _cropShapeId: shape.id,
              _cropType: 'label',
              _segIndex: i
            })
          )
        }
      }
    }

    entityMap.set(shape.id, entities)
  }

  /**
   * 拖拽过程中直接更新静态坐标与标签，避免整组 destroy/add 导致闪烁
   */
  function enableDragCallbackPolyline(shape) {
    const Cesium = getCesium()
    const list = entityMap.get(shape.id)
    if (!Cesium || !list) return
    for (const e of list) {
      if (e._cropType === 'body' && e.polyline) {
        e.polyline.positions = new Cesium.CallbackProperty(() => {
          const cur = shapes.value.find((item) => item.id === shape.id)
          if (!cur || !cur.positions || cur.positions.length < 2) return []
          return getClosedDisplayPositions(cur.positions, Cesium)
        }, false)
        break
      }
    }
  }

  function updateShapeEntitiesInPlace(shape) {
    const Cesium = getCesium()
    const list = entityMap.get(shape.id)
    if (!Cesium || !list) return

    if (shape.spatial) {
      // box / prism 均使用实时 CallbackProperty，无需手工重设静态位置
      return
    }

    if (!shape.positions) return
    const pos = shape.positions
    const closedPos = getClosedDisplayPositions(pos, Cesium)
    for (const e of list) {
      if (e._cropType === 'body' && e.polyline) {
        // 拖拽期使用 CallbackProperty 同步读取 shape.positions，避免赋值静态数组触发异步重建闪烁/断开
        if (!isDraggingNode.value) {
          e.polyline.positions = closedPos
        }
      } else if (e._cropType === 'node' && pos[e._nodeIndex]) {
        e.position = toDisplayPosition(pos[e._nodeIndex], Cesium)
      } else if (e._cropType === 'midNode') {
        const aIdx = e._midInsertAt - 1
        const bIdx = e._midInsertAt % pos.length
        if (pos[aIdx] && pos[bIdx]) {
          e.position = getDisplayMidpoint(pos[aIdx], pos[bIdx], Cesium)
        }
      } else if (e._cropType === 'label') {
        const a = pos[e._segIndex]
        const b = pos[(e._segIndex + 1) % pos.length]
        if (a && b) {
          e.position = getDisplayMidpoint(a, b, Cesium)
          e.label.text = formatDistanceMeters(Cesium.Cartesian3.distance(a, b))
        }
      }
    }
  }

  function setFlatGroundMode(enabled, terrainOn = false) {
    const nextEnabled = Boolean(enabled)
    const nextTerrain = Boolean(terrainOn)
    if (flatGroundMode.value === nextEnabled && flatGroundTerrainOn.value === nextTerrain) {
      return
    }
    flatGroundMode.value = nextEnabled
    flatGroundTerrainOn.value = nextTerrain
    if (drawMode.value !== null && previewEntities.length > 0) {
      clearPreviewEntities()
      ensurePreviewEntities(drawMode.value)
      refreshPreviewNodes()
    }
    renderAllShapes()
  }

  function renderAllShapes() {
    for (const s of shapes.value) {
      renderShape(s)
    }
    requestRender()
  }

  // ── 绘制预览实体（仅线框与角点，无灰面遮挡） ──

  function ensurePreviewEntities(mode) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return
    if (previewEntities.length > 0) return

    const isBox = mode === 'box'
    const isPrismDraw = mode === 'prism'
    const color = Cesium.Color.fromCssColorString(getModeColorHex(nextDrawMode.value, true, isBox || isPrismDraw))
    const clampToTerrain = !isBox && !isPrismDraw && flatGroundMode.value && flatGroundTerrainOn.value

    if (isBox) {
      const addPreviewEdge = (getter) => {
        previewEntities.push(
          v.entities.add({
            polyline: {
              positions: new Cesium.CallbackProperty(getter, false),
              width: 2.5,
              material: color,
              depthFailMaterial: color.withAlpha(0.75)
            }
          })
        )
      }
      addPreviewEdge(() => {
        const b = boxPreview?.corners?.bottom
        return b ? [b[0], b[1], b[2], b[3], b[0]] : []
      })
      addPreviewEdge(() => {
        const t = boxPreview?.corners?.top
        return t ? [t[0], t[1], t[2], t[3], t[0]] : []
      })
      for (let i = 0; i < 4; i++) {
        const idx = i
        addPreviewEdge(() => {
          const g = boxPreview?.corners
          return g ? [g.bottom[idx], g.top[idx]] : []
        })
      }

      previewLabel = v.entities.add({
        position: new Cesium.CallbackProperty(() => {
          if (boxPreview?.corners?.top?.[2]) return boxPreview.corners.top[2]
          return rectAnchor || Cesium.Cartesian3.ZERO
        }, false),
        label: {
          show: new Cesium.CallbackProperty(() => Boolean(boxPreview?.box), false),
          text: new Cesium.CallbackProperty(() => {
            if (!boxPreview?.box) return ''
            const [he, hn, hu] = boxPreview.box.halfExtents
            const [zMin, zMax] = boxPreview.zRange
            return `立体切盒 ${formatDistanceMeters(he * 2)} × ${formatDistanceMeters(hn * 2)} × ${formatDistanceMeters(hu * 2)}\n底高 ${zMin.toFixed(1)}m · 顶高 ${zMax.toFixed(1)}m`
          }, false),
          font: '600 24px system-ui, -apple-system, sans-serif',
          scale: 0.5,
          fillColor: Cesium.Color.WHITE,
          showBackground: true,
          backgroundColor: new Cesium.Color(0.05, 0.1, 0.15, 0.84),
          backgroundPadding: new Cesium.Cartesian2(8, 5),
          verticalOrigin: Cesium.VerticalOrigin.BOTTOM,
          pixelOffset: new Cesium.Cartesian2(14, -14),
          disableDepthTestDistance: Number.POSITIVE_INFINITY
        }
      })
      return
    }

    const previewPolylineOpts = {
      positions: new Cesium.CallbackProperty(() => {
        if (mode === 'rectangle') {
          if (rectPreviewCorners.length < 4) return []
          return getClosedDisplayPositions(rectPreviewCorners, Cesium)
        }
        if (movePositions.length < 2) return []
        if (movePositions.length >= 3) return getClosedDisplayPositions(movePositions, Cesium)
        return toDisplayPositions(movePositions, Cesium)
      }, false),
      width: 2.5,
      material: color
    }
    if (clampToTerrain) {
      previewPolylineOpts.clampToGround = true
      previewPolylineOpts.classificationType = Cesium.ClassificationType.TERRAIN
    }

    const lineEnt = v.entities.add({
      polyline: previewPolylineOpts
    })
    previewEntities.push(lineEnt)

    const previewLabelOpts = {
      show: new Cesium.CallbackProperty(() => {
        if (mode === 'rectangle') return rectPreviewCorners.length === 4
        return movePositions.length >= 2
      }, false),
      text: new Cesium.CallbackProperty(() => {
        if (mode === 'rectangle') {
          if (rectPreviewCorners.length < 4) return ''
          const w = Cesium.Cartesian3.distance(rectPreviewCorners[0], rectPreviewCorners[1])
          const h = Cesium.Cartesian3.distance(rectPreviewCorners[1], rectPreviewCorners[2])
          const area = calcPolygonArea(rectPreviewCorners, Cesium)
          return `矩形 ${formatDistanceMeters(w)} × ${formatDistanceMeters(h)}\n面积: ${formatAreaWithMu(area.sqm)}`
        }
        if (movePositions.length < 2) return ''
        const total = calcPerimeterMeters(movePositions, Cesium)
        let txt = `顶点数: ${drawPositions.length} · 周长: ${formatDistanceMeters(total)}`
        if (movePositions.length >= 3) {
          const area = calcPolygonArea(movePositions, Cesium)
          txt += `\n面积: ${formatAreaWithMu(area.sqm)}`
        }
        return txt
      }, false),
      font: '600 24px system-ui, -apple-system, sans-serif',
      scale: 0.5,
      fillColor: Cesium.Color.WHITE,
      showBackground: true,
      backgroundColor: new Cesium.Color(0.08, 0.08, 0.1, 0.82),
      backgroundPadding: new Cesium.Cartesian2(8, 5),
      verticalOrigin: Cesium.VerticalOrigin.BOTTOM,
      pixelOffset: new Cesium.Cartesian2(14, -14),
      disableDepthTestDistance: Number.POSITIVE_INFINITY
    }
    if (clampToTerrain) {
      previewLabelOpts.heightReference = Cesium.HeightReference.CLAMP_TO_GROUND
    }

    previewLabel = v.entities.add({
      position: new Cesium.CallbackProperty(() => {
        const raw =
          mode === 'rectangle'
            ? rectPreviewCorners[2] || rectAnchor || Cesium.Cartesian3.ZERO
            : movePositions[movePositions.length - 1] || Cesium.Cartesian3.ZERO
        return raw === Cesium.Cartesian3.ZERO ? raw : toDisplayPosition(raw, Cesium)
      }, false),
      label: previewLabelOpts
    })
  }

  function refreshPreviewNodes() {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return
    const isBox = drawMode.value === 'box'
    const isPrismDraw = drawMode.value === 'prism'
    // 保留线框预览实体（box 模式下为 6 个：底环+顶环+4竖边；平面/prism 模式为 1 个），重建角点
    const keepCount = isBox ? 6 : 1
    while (previewEntities.length > keepCount) {
      safeRemove(previewEntities.pop())
    }
    const color = Cesium.Color.fromCssColorString(getModeColorHex(nextDrawMode.value, true, isBox || isPrismDraw))
    const clampToTerrain = !isBox && !isPrismDraw && flatGroundMode.value && flatGroundTerrainOn.value
    for (const p of drawPositions) {
      const pointOpts = {
        pixelSize: 8,
        color: Cesium.Color.WHITE,
        outlineColor: color,
        outlineWidth: 2,
        disableDepthTestDistance: Number.POSITIVE_INFINITY
      }
      if (clampToTerrain) {
        pointOpts.heightReference = Cesium.HeightReference.CLAMP_TO_GROUND
      }
      previewEntities.push(
        v.entities.add({
          position: isBox || isPrismDraw ? p : toDisplayPosition(p, Cesium),
          point: pointOpts
        })
      )
    }
  }

  // ── 绘制流程 ──

  function startDrawing(kind = 'polygon', mode = nextDrawMode.value) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return
    stopDrawing(false)
    clearSelectHandler()

    const normalizedKind =
      kind === 'box' ? 'box' : kind === 'prism' ? 'prism' : kind === 'rectangle' ? 'rectangle' : 'polygon'
    // 空间立体体（box / prism）按契约仅支持 cut_inside
    nextDrawMode.value =
      normalizedKind === 'box' || normalizedKind === 'prism'
        ? 'cut_inside'
        : mode === 'cut_inside'
          ? 'cut_inside'
          : 'keep_inside'
    drawMode.value = normalizedKind
    drawPositions = []
    movePositions = []
    rectAnchor = null
    rectPreviewCorners = []
    boxPreview = null
    previewVertexCount.value = 0
    setCanvasCursor('crosshair')

    const modeLabel = nextDrawMode.value === 'keep_inside' ? '保留框内' : '挖掉框内'
    if (drawMode.value === 'box') {
      emitStatus('绘制立体切盒（挖掉框内）：左键定第 1 底角，再次左键定对角，Esc/右键取消')
    } else if (drawMode.value === 'prism') {
      emitStatus('绘制立体多边形（挖掉框内）：左键连续加底面顶点，右键/双击闭合，Esc 取消')
    } else if (drawMode.value === 'rectangle') {
      emitStatus(`绘制矩形（${modeLabel}）：左键定第 1 角点，再次左键定对角点，Esc 取消`)
    } else {
      emitStatus(`绘制多边形（${modeLabel}）：左键加点，右键/双击闭合，Backspace 撤销上一点，Esc 取消`)
    }

    drawHandler = new Cesium.ScreenSpaceEventHandler(v.scene.canvas)

    drawHandler.setInputAction((evt) => {
      if (drawMode.value === 'box') {
        if (!rectAnchor) return
        const pos = pickWorldPosition(evt.endPosition)
        if (!pos) return
        const nextBox = buildBoxFromTwoCorners(rectAnchor, pos, Cesium)
        if (nextBox) {
          boxPreview = nextBox
          ensurePreviewEntities('box')
          requestRender()
        }
        return
      }
      if (drawMode.value === 'rectangle') {
        if (!rectAnchor) return
        const pos = pickWorldPosition(evt.endPosition)
        if (!pos) return
        const corners = buildRectangleCorners(rectAnchor, pos, Cesium)
        if (corners) {
          rectPreviewCorners = corners
          ensurePreviewEntities('rectangle')
          requestRender()
        }
        return
      }
      if (drawPositions.length === 0) return
      const pos = pickWorldPosition(evt.endPosition)
      if (!pos) return
      if (movePositions.length === drawPositions.length) {
        movePositions.push(Cesium.Cartesian3.clone(pos))
      } else {
        movePositions[drawPositions.length] = Cesium.Cartesian3.clone(pos)
      }
      requestRender()
    }, Cesium.ScreenSpaceEventType.MOUSE_MOVE)

    drawHandler.setInputAction((evt) => {
      const pos = pickWorldPosition(evt.position)
      if (!pos) return

      if (drawMode.value === 'box') {
        if (!rectAnchor) {
          rectAnchor = Cesium.Cartesian3.clone(pos)
          drawPositions = [rectAnchor]
          previewVertexCount.value = 1
          ensurePreviewEntities('box')
          refreshPreviewNodes()
          emitStatus('立体切盒已定第 1 底角，移动鼠标并左键定对角')
        } else {
          const nextBox = buildBoxFromTwoCorners(rectAnchor, pos, Cesium)
          if (!nextBox) {
            emitStatus('立体切盒范围过小，请拉大对角距离', true)
            return
          }
          commitNewBox(nextBox)
        }
        return
      }

      if (drawMode.value === 'rectangle') {
        if (!rectAnchor) {
          rectAnchor = Cesium.Cartesian3.clone(pos)
          drawPositions = [rectAnchor]
          previewVertexCount.value = 1
          ensurePreviewEntities('rectangle')
          refreshPreviewNodes()
          emitStatus('矩形已定第 1 角点，移动鼠标并左键定对角点')
        } else {
          const corners = buildRectangleCorners(rectAnchor, pos, Cesium)
          if (!corners) {
            emitStatus('矩形过小，请拉大对角距离', true)
            return
          }
          commitNewShape('rectangle', corners)
        }
        return
      }

      if (drawPositions.length >= MAX_POLYGON_VERTICES) {
        finishDrawing()
        return
      }
      if (drawPositions.length > 0 && Cesium.Cartesian3.distance(drawPositions[drawPositions.length - 1], pos) < MIN_POINT_DISTANCE) {
        return
      }
      drawPositions.push(Cesium.Cartesian3.clone(pos))
      movePositions = drawPositions.map((p) => Cesium.Cartesian3.clone(p))
      previewVertexCount.value = drawPositions.length
      ensurePreviewEntities('polygon')
      refreshPreviewNodes()
      requestRender()
    }, Cesium.ScreenSpaceEventType.LEFT_CLICK)

    drawHandler.setInputAction(() => {
      if (drawMode.value !== 'polygon' && drawMode.value !== 'prism') return
      // 剔除双击产生的重合末点
      while (
        drawPositions.length >= 2 &&
        Cesium.Cartesian3.distance(drawPositions[drawPositions.length - 2], drawPositions[drawPositions.length - 1]) < MIN_POINT_DISTANCE
      ) {
        drawPositions.pop()
      }
      finishDrawing()
    }, Cesium.ScreenSpaceEventType.LEFT_DOUBLE_CLICK)

    drawHandler.setInputAction(() => {
      if (drawMode.value === 'box') {
        stopDrawing(true)
        emitStatus('已取消绘制立体切盒')
        return
      }
      if (drawMode.value === 'rectangle') {
        stopDrawing(true)
        emitStatus('已取消绘制矩形')
        return
      }
      finishDrawing()
    }, Cesium.ScreenSpaceEventType.RIGHT_CLICK)
  }

  function commitNewBox(boxData) {
    const Cesium = getCesium()
    if (!Cesium || !boxData?.box) return
    pushUndoSnapshot()

    const boxCount = shapes.value.filter((s) => s.spatial).length + 1
    const shape = {
      id: createId('box'),
      name: `立体切盒 ${boxCount}`,
      kind: 'box',
      mode: 'cut_inside',
      visible: true,
      spatial: true,
      positions: [],
      zRange: [...boxData.zRange],
      box: {
        centerLonLatHeight: [...boxData.box.centerLonLatHeight],
        halfExtents: [...boxData.box.halfExtents],
        yawRad: boxData.box.yawRad || 0
      },
      areaSqM: 0,
      areaMu: 0,
      perimeterM: 0
    }
    syncBoxShapeGeometry(shape, Cesium)
    updateShapeMetrics(shape)
    shapes.value.push(shape)
    selectedShapeId.value = shape.id
    selectedNodeIndex.value = null

    stopDrawing(true)
    renderShape(shape)
    emitChange()
    const [he, hn, hu] = shape.box.halfExtents
    emitStatus(
      `已添加「${shape.name}」（立体 ${formatDistanceMeters(he * 2)}×${formatDistanceMeters(hn * 2)}×${formatDistanceMeters(hu * 2)} · 按住 Alt+拖上下调整高度）`
    )
  }

  function commitNewShape(kind, positions) {
    const Cesium = getCesium()
    if (!Cesium) return
    pushUndoSnapshot()

    const sameModeCount = shapes.value.filter((s) => !s.spatial && s.mode === nextDrawMode.value).length + 1
    const defaultName = nextDrawMode.value === 'keep_inside' ? `保留框 ${sameModeCount}` : `挖洞框 ${sameModeCount}`
    const shape = {
      id: createId('crop'),
      name: defaultName,
      kind,
      mode: nextDrawMode.value,
      visible: true,
      spatial: false,
      positions: positions.map((p) => Cesium.Cartesian3.clone(p)),
      areaSqM: 0,
      areaMu: 0,
      perimeterM: 0
    }
    updateShapeMetrics(shape)
    shapes.value.push(shape)
    selectedShapeId.value = shape.id
    selectedNodeIndex.value = null

    stopDrawing(true)
    renderShape(shape)
    emitChange()
    emitStatus(
      `已添加「${shape.name}」（${shape.mode === 'keep_inside' ? '保留框内' : '挖掉框内'} · ${shape.positions.length} 点 · ${formatAreaWithMu(shape.areaSqM)}）`
    )
  }

  function commitNewPrism(positions) {
    const Cesium = getCesium()
    if (!Cesium || !Array.isArray(positions) || positions.length < 3) return
    pushUndoSnapshot()

    let minH = Infinity
    let maxH = -Infinity
    for (const p of positions) {
      const c = Cesium.Cartographic.fromCartesian(p)
      const h = c && Number.isFinite(c.height) ? c.height : 0
      if (h < minH) minH = h
      if (h > maxH) maxH = h
    }
    const zMin = roundCoord(minH + DEFAULT_BOX_BOTTOM_OFFSET, 3)
    const zMax = roundCoord(Math.max(maxH + DEFAULT_BOX_TOP_OFFSET, zMin + 0.5), 3)
    const flatPositions = positions.map((p) => {
      const c = Cesium.Cartographic.fromCartesian(p)
      return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, zMin)
    })

    const count = shapes.value.filter((s) => s.spatial).length + 1
    const shape = {
      id: createId('prism'),
      name: `立体多边形 ${count}`,
      kind: 'prism',
      mode: 'cut_inside',
      visible: true,
      spatial: true,
      positions: flatPositions,
      zRange: [zMin, zMax],
      areaSqM: 0,
      areaMu: 0,
      perimeterM: 0
    }
    updateShapeMetrics(shape)
    shapes.value.push(shape)
    selectedShapeId.value = shape.id
    selectedNodeIndex.value = null

    stopDrawing(true)
    renderShape(shape)
    emitChange()
    emitStatus(
      `已添加「${shape.name}」（${flatPositions.length} 边形 · 底 ${zMin.toFixed(1)}m / 顶 ${zMax.toFixed(1)}m · 拖动顶/底中心圆点调高度，右键可删点或删框）`
    )
  }

  function finishDrawing() {
    if (drawMode.value === 'box') {
      if (boxPreview?.box) {
        commitNewBox(boxPreview)
      } else {
        stopDrawing(true)
        emitStatus('已取消绘制立体切盒')
      }
      return
    }
    if (drawMode.value === 'prism') {
      if (drawPositions.length < 3) {
        emitStatus('立体多边形至少需要 3 个顶点才能闭合', true)
        return
      }
      commitNewPrism(drawPositions)
      return
    }
    if (drawMode.value === 'rectangle') {
      if (rectPreviewCorners.length === 4) {
        commitNewShape('rectangle', rectPreviewCorners)
      } else {
        stopDrawing(true)
        emitStatus('已取消绘制矩形')
      }
      return
    }
    if (drawMode.value !== 'polygon') return
    if (drawPositions.length < 3) {
      emitStatus('多边形至少需要 3 个顶点才能闭合', true)
      return
    }
    commitNewShape('polygon', drawPositions)
  }

  function stopDrawing(restoreSelect = true) {
    if (drawHandler) {
      drawHandler.destroy()
      drawHandler = null
    }
    clearPreviewEntities()
    drawMode.value = null
    drawPositions = []
    movePositions = []
    rectAnchor = null
    rectPreviewCorners = []
    boxPreview = null
    previewVertexCount.value = 0
    setCanvasCursor('')
    if (restoreSelect) {
      setupSelectHandler()
    }
    requestRender()
  }

  // ── 选中、拖拽顶点、中点插点 ──

  function clearSelectHandler() {
    if (selectHandler) {
      selectHandler.destroy()
      selectHandler = null
    }
  }

  function resetDragState() {
    isDraggingNode.value = false
    dragShapeId = null
    dragKind = null
    dragNodeIndex = null
    dragIsMid = false
    dragInsertAt = null
    dragMoved = false
    dragSnapshot = null
    dragStartWinY = 0
    dragStartCenterH = 0
    dragStartZMin = 0
    dragStartZMax = 0
    dragStartCenterWC = null
    dragStartPlaneHit = null
    dragStartPositions = null
    dragStartNodePos = null
    dragIsTopCorner = false
    dragBoxStartGeom = null
    dragBoxFixedLocal = null
  }

  function setupSelectHandler() {
    clearSelectHandler()
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium || v.isDestroyed?.() || drawMode.value !== null) return

    selectHandler = new Cesium.ScreenSpaceEventHandler(v.scene.canvas)

    const resolveHitEntity = (screenPos) => {
      let ent = pickCropEntity(screenPos)
      // 屏幕空间容差：顶/底中心升降手柄最优先（22px），其次角点（18px）
      if (selectedShapeId.value) {
        const cur = shapes.value.find((s) => s.id === selectedShapeId.value)
        if (cur && cur.visible !== false) {
          if (cur.spatial && cur.box) {
            const geom = computeBoxCornersWC(cur.box, Cesium)
            if (geom) {
              const [lon, lat] = cur.box.centerLonLatHeight
              const zMin = cur.zRange?.[0] ?? cur.box.centerLonLatHeight[2] - cur.box.halfExtents[2]
              const zMax = cur.zRange?.[1] ?? cur.box.centerLonLatHeight[2] + cur.box.halfExtents[2]
              const topC = Cesium.Cartesian3.fromDegrees(lon, lat, zMax)
              const botC = Cesium.Cartesian3.fromDegrees(lon, lat, zMin)
              const winTopC = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, topC)
              if (winTopC && Cesium.Cartesian2.distance(winTopC, screenPos) <= 22) {
                return { _cropShapeId: cur.id, _cropType: 'boxTopHandle' }
              }
              const winBotC = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, botC)
              if (winBotC && Cesium.Cartesian2.distance(winBotC, screenPos) <= 22) {
                return { _cropShapeId: cur.id, _cropType: 'boxBottomHandle' }
              }
              if (!ent) {
                for (let i = 0; i < 4; i++) {
                  const winB = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.bottom[i])
                  if (winB && Cesium.Cartesian2.distance(winB, screenPos) <= 18) {
                    ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i, _isTopCorner: false }
                    break
                  }
                  const winT = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.top[i])
                  if (winT && Cesium.Cartesian2.distance(winT, screenPos) <= 18) {
                    ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i, _isTopCorner: true }
                    break
                  }
                }
              }
            }
          } else if (cur.spatial && cur.kind === 'prism') {
            const geom = computePrismGeomWC(cur, Cesium)
            if (geom) {
              const winTopC = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.topCenter)
              if (winTopC && Cesium.Cartesian2.distance(winTopC, screenPos) <= 22) {
                return { _cropShapeId: cur.id, _cropType: 'prismTopHandle' }
              }
              const winBotC = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.bottomCenter)
              if (winBotC && Cesium.Cartesian2.distance(winBotC, screenPos) <= 22) {
                return { _cropShapeId: cur.id, _cropType: 'prismBottomHandle' }
              }
              if (!ent) {
                for (let i = 0; i < geom.bottom.length; i++) {
                  const winB = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.bottom[i])
                  if (winB && Cesium.Cartesian2.distance(winB, screenPos) <= 18) {
                    ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i, _isTopCorner: false }
                    break
                  }
                  const winT = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, geom.top[i])
                  if (winT && Cesium.Cartesian2.distance(winT, screenPos) <= 18) {
                    ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i, _isTopCorner: true }
                    break
                  }
                }
              }
            }
          } else if (!ent && cur.positions) {
            for (let i = 0; i < cur.positions.length; i++) {
              const win = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, toHitTestPosition(cur.positions[i], Cesium))
              if (win && Cesium.Cartesian2.distance(win, screenPos) <= 18) {
                ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i }
                break
              }
            }
          }
        }
      }
      return ent
    }

    const intersectHorizontalPlane = (screenPos, refPoint) => {
      const ray = v.camera.getPickRay(screenPos)
      if (!ray || !refPoint) return null
      const normal = Cesium.Ellipsoid.WGS84.geodeticSurfaceNormal(refPoint)
      const plane = Cesium.Plane.fromPointNormal(refPoint, normal)
      let hit = Cesium.IntersectionTests.rayPlane(ray, plane, new Cesium.Cartesian3())
      if (hit) {
        const camPos = v.camera.positionWC
        if (Cesium.Cartesian3.distance(camPos, hit) > Cesium.Cartesian3.distance(camPos, refPoint) * 6) {
          hit = null
        }
      }
      return hit
    }

    const handleLeftDown = (evt, altHeld) => {
      const ent = resolveHitEntity(evt.position)
      if (!ent) return

      const shape = shapes.value.find((s) => s.id === ent._cropShapeId)
      if (!shape) return

      const prevSelected = selectedShapeId.value
      selectedShapeId.value = shape.id
      if (ent._cropType === 'node') {
        selectedNodeIndex.value = ent._nodeIndex
      } else if (ent._cropType !== 'midNode') {
        selectedNodeIndex.value = null
      }
      if (prevSelected !== shape.id) {
        const prevShape = shapes.value.find((s) => s.id === prevSelected)
        if (prevShape) renderShape(prevShape)
      }
      renderShape(shape)

      // 空间立体切盒交互：顶/底手柄直拖调高、Alt+拖整体升降、拖角点水平缩放、拖边线水平平移
      if (shape.spatial && shape.box) {
        const geom = computeBoxCornersWC(shape.box, Cesium)
        if (!geom) return

        if (ent._cropType === 'boxTopHandle' || ent._cropType === 'boxBottomHandle') {
          const isTop = ent._cropType === 'boxTopHandle'
          const [lon, lat] = shape.box.centerLonLatHeight
          const zMin = shape.zRange?.[0] ?? shape.box.centerLonLatHeight[2] - shape.box.halfExtents[2]
          const zMax = shape.zRange?.[1] ?? shape.box.centerLonLatHeight[2] + shape.box.halfExtents[2]
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = ent._cropType
          dragStartWinY = evt.position.y
          dragStartZMin = zMin
          dragStartZMax = zMax
          dragStartCenterWC = Cesium.Cartesian3.fromDegrees(lon, lat, isTop ? zMax : zMin)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('ns-resize')
          return
        }

        if (altHeld && (ent._cropType === 'node' || ent._cropType === 'boxEdge' || ent._cropType === 'boxDrop')) {
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'boxElevate'
          dragStartWinY = evt.position.y
          dragStartCenterH = shape.box.centerLonLatHeight[2]
          dragStartCenterWC = Cesium.Cartesian3.clone(geom.centerWC)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('ns-resize')
          return
        }

        if (ent._cropType === 'node') {
          const [sx, sy] = BOX_CORNER_SIGNS[ent._nodeIndex] || [-1, -1]
          const [he, hn] = shape.box.halfExtents
          const isTop = Boolean(ent._isTopCorner)
          const cornerWC = isTop ? geom.top[ent._nodeIndex] : geom.bottom[ent._nodeIndex]
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'boxResize'
          dragNodeIndex = ent._nodeIndex
          dragIsTopCorner = isTop
          dragBoxStartGeom = geom
          dragBoxFixedLocal = [-sx * he, -sy * hn]
          dragStartPlaneHit = intersectHorizontalPlane(evt.position, cornerWC)
          dragStartNodePos = Cesium.Cartesian3.clone(cornerWC)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('grabbing')
          return
        }

        if (ent._cropType === 'boxEdge') {
          const startHit = intersectHorizontalPlane(evt.position, geom.centerWC)
          if (!startHit) return
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'boxMove'
          dragStartCenterWC = Cesium.Cartesian3.clone(geom.centerWC)
          dragStartCenterH = shape.box.centerLonLatHeight[2]
          dragStartPlaneHit = startHit
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('move')
          return
        }
        return
      }

      // 空间 N 边形立体棱柱交互：顶/底手柄直拖调高、Alt+拖整体升降、拖角点移动轮廓、拖边线平移
      if (shape.spatial && shape.kind === 'prism') {
        const geom = computePrismGeomWC(shape, Cesium)
        if (!geom) return

        if (ent._cropType === 'prismTopHandle' || ent._cropType === 'prismBottomHandle') {
          const isTop = ent._cropType === 'prismTopHandle'
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = ent._cropType
          dragStartWinY = evt.position.y
          dragStartZMin = geom.zMin
          dragStartZMax = geom.zMax
          dragStartCenterWC = Cesium.Cartesian3.clone(isTop ? geom.topCenter : geom.bottomCenter)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('ns-resize')
          return
        }

        if (altHeld && (ent._cropType === 'node' || ent._cropType === 'prismEdge' || ent._cropType === 'boxDrop')) {
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'prismElevate'
          dragStartWinY = evt.position.y
          dragStartZMin = geom.zMin
          dragStartZMax = geom.zMax
          dragStartCenterWC = Cesium.Cartesian3.clone(geom.topCenter)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('ns-resize')
          return
        }

        if (ent._cropType === 'node') {
          const isTop = Boolean(ent._isTopCorner)
          const cornerWC = isTop ? geom.top[ent._nodeIndex] : geom.bottom[ent._nodeIndex]
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'prismNode'
          dragNodeIndex = ent._nodeIndex
          dragIsTopCorner = isTop
          dragStartZMin = geom.zMin
          dragStartZMax = geom.zMax
          dragStartNodePos = Cesium.Cartesian3.clone(cornerWC)
          dragStartPlaneHit = intersectHorizontalPlane(evt.position, cornerWC)
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('grabbing')
          return
        }

        if (ent._cropType === 'prismEdge') {
          const startHit = intersectHorizontalPlane(evt.position, geom.bottomCenter)
          if (!startHit) return
          isDraggingNode.value = true
          dragShapeId = shape.id
          dragKind = 'prismMove'
          dragStartCenterWC = Cesium.Cartesian3.clone(geom.bottomCenter)
          dragStartZMin = geom.zMin
          dragStartPlaneHit = startHit
          dragStartPositions = shape.positions.map((p) => Cesium.Cartesian3.clone(p))
          dragMoved = false
          dragSnapshot = serializeShapesSnapshot()
          saveCameraFlags()
          setCanvasCursor('move')
          return
        }
        return
      }

      // 平面裁剪框原有拖拽逻辑
      if (ent._cropType === 'node' || ent._cropType === 'midNode') {
        isDraggingNode.value = true
        dragShapeId = shape.id
        dragKind = ent._cropType === 'midNode' ? 'planarMid' : 'planarNode'
        dragIsMid = ent._cropType === 'midNode'
        dragNodeIndex = ent._cropType === 'node' ? ent._nodeIndex : null
        dragInsertAt = dragIsMid ? ent._midInsertAt : null
        dragMoved = false
        dragSnapshot = serializeShapesSnapshot()
        saveCameraFlags()
        setCanvasCursor('grabbing')
        enableDragCallbackPolyline(shape)
      }
    }

    const computeVerticalDeltaMeters = (screenEndY) => {
      if (!dragStartCenterWC) return null
      const upDir = Cesium.Ellipsoid.WGS84.geodeticSurfaceNormal(dragStartCenterWC, new Cesium.Cartesian3())
      const upOneWC = Cesium.Cartesian3.add(dragStartCenterWC, upDir, new Cesium.Cartesian3())
      const win0 = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, dragStartCenterWC)
      const win1 = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, upOneWC)
      const dyPx = screenEndY - dragStartWinY
      let deltaMeters = 0
      if (win0 && win1 && Math.abs(win1.y - win0.y) > 0.05) {
        deltaMeters = dyPx / (win1.y - win0.y)
      } else {
        const dist = Cesium.Cartesian3.distance(v.camera.positionWC, dragStartCenterWC)
        const fovy = v.camera.frustum?.fovy || Cesium.Math.toRadians(60)
        const canvasH = Math.max(v.scene.canvas.clientHeight || v.scene.canvas.height || 600, 1)
        const metersPerPx = (2 * dist * Math.tan(fovy * 0.5)) / canvasH
        deltaMeters = -dyPx * metersPerPx
      }
      return Number.isFinite(deltaMeters) ? deltaMeters : null
    }

    const handleMouseMove = (evt) => {
      if (!isDraggingNode.value || !dragShapeId) return
      const shape = shapes.value.find((s) => s.id === dragShapeId)
      if (!shape) return

      // 立体切盒：直接拖顶/底中心手柄单独改顶高 zMax 或底高 zMin
      if ((dragKind === 'boxTopHandle' || dragKind === 'boxBottomHandle') && shape.spatial && shape.box) {
        const deltaMeters = computeVerticalDeltaMeters(evt.endPosition.y)
        if (deltaMeters === null) return
        dragMoved = true
        const minThick = MIN_BOX_HALF_U * 2
        const zMin = dragKind === 'boxBottomHandle' ? Math.min(dragStartZMin + deltaMeters, dragStartZMax - minThick) : dragStartZMin
        const zMax = dragKind === 'boxTopHandle' ? Math.max(dragStartZMax + deltaMeters, dragStartZMin + minThick) : dragStartZMax
        shape.box.centerLonLatHeight[2] = roundCoord((zMin + zMax) * 0.5, 3)
        shape.box.halfExtents[2] = roundCoord(clamp((zMax - zMin) * 0.5, MIN_BOX_HALF_U, MAX_BOX_HALF_U), 3)
        syncBoxShapeGeometry(shape, Cesium)
        updateShapeMetrics(shape)
        emitChange()
        requestRender()
        return
      }

      // 立体棱柱：直接拖顶/底中心手柄单独改顶高 zMax 或底高 zMin
      if ((dragKind === 'prismTopHandle' || dragKind === 'prismBottomHandle') && shape.spatial && shape.kind === 'prism') {
        const deltaMeters = computeVerticalDeltaMeters(evt.endPosition.y)
        if (deltaMeters === null) return
        dragMoved = true
        const minThick = MIN_BOX_HALF_U * 2
        const zMin = dragKind === 'prismBottomHandle' ? Math.min(dragStartZMin + deltaMeters, dragStartZMax - minThick) : dragStartZMin
        const zMax = dragKind === 'prismTopHandle' ? Math.max(dragStartZMax + deltaMeters, dragStartZMin + minThick) : dragStartZMax
        shape.zRange = [roundCoord(zMin, 3), roundCoord(zMax, 3)]
        shape.positions = shape.positions.map((p) => {
          const c = Cesium.Cartographic.fromCartesian(p)
          return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, shape.zRange[0])
        })
        emitChange()
        requestRender()
        return
      }

      // 立体棱柱：Alt+拖整体垂直升降
      if (dragKind === 'prismElevate' && shape.spatial && shape.kind === 'prism') {
        const deltaMeters = computeVerticalDeltaMeters(evt.endPosition.y)
        if (deltaMeters === null) return
        dragMoved = true
        const zMin = roundCoord(dragStartZMin + deltaMeters, 3)
        const zMax = roundCoord(dragStartZMax + deltaMeters, 3)
        shape.zRange = [zMin, zMax]
        shape.positions = shape.positions.map((p) => {
          const c = Cesium.Cartographic.fromCartesian(p)
          return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, zMin)
        })
        emitChange()
        requestRender()
        return
      }

      // 立体棱柱：拖拽单个顶点（使用点击角点真实高程面 + 增量偏移，零跳变/零视差！）
      if (dragKind === 'prismNode' && shape.spatial && shape.kind === 'prism' && dragNodeIndex !== null && dragStartNodePos) {
        const refPos = dragStartNodePos
        const hit = intersectHorizontalPlane(evt.endPosition, refPos)
        if (!hit || !dragStartPlaneHit) return
        const delta = Cesium.Cartesian3.subtract(hit, dragStartPlaneHit, new Cesium.Cartesian3())
        const moved = Cesium.Cartesian3.add(dragStartNodePos, delta, new Cesium.Cartesian3())
        const cc = Cesium.Cartographic.fromCartesian(moved)
        if (!cc) return
        dragMoved = true
        shape.positions[dragNodeIndex] = Cesium.Cartesian3.fromRadians(cc.longitude, cc.latitude, dragStartZMin)
        updateShapeMetrics(shape)
        emitChange()
        requestRender()
        return
      }

      // 立体棱柱：拖边线水平平移
      if (dragKind === 'prismMove' && shape.spatial && shape.kind === 'prism' && dragStartCenterWC && dragStartPlaneHit && dragStartPositions) {
        const hit = intersectHorizontalPlane(evt.endPosition, dragStartCenterWC)
        if (!hit) return
        const delta = Cesium.Cartesian3.subtract(hit, dragStartPlaneHit, new Cesium.Cartesian3())
        dragMoved = true
        shape.positions = dragStartPositions.map((p) => {
          const moved = Cesium.Cartesian3.add(p, delta, new Cesium.Cartesian3())
          const cc = Cesium.Cartographic.fromCartesian(moved)
          return Cesium.Cartesian3.fromRadians(cc.longitude, cc.latitude, dragStartZMin)
        })
        updateShapeMetrics(shape)
        emitChange()
        requestRender()
        return
      }

      // 立体切盒垂直升降（像素映射世界 Up 向量，1:1 跟手）
      if (dragKind === 'boxElevate' && shape.spatial && shape.box && dragStartCenterWC) {
        const deltaMeters = computeVerticalDeltaMeters(evt.endPosition.y)
        if (deltaMeters === null) return
        dragMoved = true
        shape.box.centerLonLatHeight[2] = roundCoord(dragStartCenterH + deltaMeters, 3)
        syncBoxShapeGeometry(shape, Cesium)
        updateShapeMetrics(shape)
        emitChange()
        requestRender()
        return
      }

      // 立体切盒角点缩放（使用被点击角点真实高程面 + 增量偏移，零跳变，严格保持 zRange 与 yawRad）
      if (dragKind === 'boxResize' && shape.spatial && shape.box && dragBoxStartGeom && dragBoxFixedLocal) {
        const refCorner = dragIsTopCorner ? dragBoxStartGeom.top[dragNodeIndex] : dragBoxStartGeom.bottom[dragNodeIndex]
        const rawHit = intersectHorizontalPlane(evt.endPosition, refCorner || dragBoxStartGeom.centerWC)
        if (!rawHit) return
        let hit = rawHit
        if (dragStartNodePos && dragStartPlaneHit) {
          const delta = Cesium.Cartesian3.subtract(rawHit, dragStartPlaneHit, new Cesium.Cartesian3())
          hit = Cesium.Cartesian3.add(dragStartNodePos, delta, new Cesium.Cartesian3())
        }
        const localEnu = Cesium.Matrix4.multiplyByPoint(dragBoxStartGeom.fixedToEnu, hit, new Cesium.Cartesian3())
        const yaw = shape.box.yawRad || 0
        const c = Math.cos(yaw)
        const s = Math.sin(yaw)
        // 旋转 -yaw 进入 box 局部坐标系
        const hitX = localEnu.x * c + localEnu.y * s
        const hitY = -localEnu.x * s + localEnu.y * c
        const [oppX, oppY] = dragBoxFixedLocal
        const newHalfE = clamp(Math.abs(hitX - oppX) * 0.5, MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
        const newHalfN = clamp(Math.abs(hitY - oppY) * 0.5, MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
        const signX = hitX >= oppX ? 1 : -1
        const signY = hitY >= oppY ? 1 : -1
        const newCenterX = oppX + signX * newHalfE
        const newCenterY = oppY + signY * newHalfN
        // 旋转 +yaw 回到 ENU，再转回世界坐标
        const newEnu = new Cesium.Cartesian3(newCenterX * c - newCenterY * s, newCenterX * s + newCenterY * c, 0)
        const newCenterWC = Cesium.Matrix4.multiplyByPoint(dragBoxStartGeom.enuToFixed, newEnu, new Cesium.Cartesian3())
        const cc = Cesium.Cartographic.fromCartesian(newCenterWC)
        if (!cc) return
        dragMoved = true
        const preservedH = shape.box.centerLonLatHeight[2]
        shape.box.centerLonLatHeight = [
          roundCoord(Cesium.Math.toDegrees(cc.longitude), 8),
          roundCoord(Cesium.Math.toDegrees(cc.latitude), 8),
          preservedH
        ]
        shape.box.halfExtents[0] = roundCoord(newHalfE, 3)
        shape.box.halfExtents[1] = roundCoord(newHalfN, 3)
        syncBoxShapeGeometry(shape, Cesium)
        updateShapeMetrics(shape)
        updateShapeEntitiesInPlace(shape)
        emitChange()
        requestRender()
        return
      }

      // 立体切盒水平平移（严格保持 zRange、halfExtents 与 yawRad）
      if (dragKind === 'boxMove' && shape.spatial && shape.box && dragStartCenterWC && dragStartPlaneHit) {
        const hit = intersectHorizontalPlane(evt.endPosition, dragStartCenterWC)
        if (!hit) return
        const delta = Cesium.Cartesian3.subtract(hit, dragStartPlaneHit, new Cesium.Cartesian3())
        const nextCenterWC = Cesium.Cartesian3.add(dragStartCenterWC, delta, new Cesium.Cartesian3())
        const cc = Cesium.Cartographic.fromCartesian(nextCenterWC)
        if (!cc) return
        dragMoved = true
        shape.box.centerLonLatHeight = [
          roundCoord(Cesium.Math.toDegrees(cc.longitude), 8),
          roundCoord(Cesium.Math.toDegrees(cc.latitude), 8),
          dragStartCenterH
        ]
        syncBoxShapeGeometry(shape, Cesium)
        updateShapeMetrics(shape)
        updateShapeEntitiesInPlace(shape)
        emitChange()
        requestRender()
        return
      }

      // 平面节点拖拽逻辑（保持原样）
      const refIdx = dragNodeIndex !== null ? dragNodeIndex : Math.max(0, (dragInsertAt || 1) - 1)
      const refPos = shape.positions[refIdx]
      if (!refPos) return

      const ray = v.camera.getPickRay(evt.endPosition)
      if (!ray) return
      let nextPos = null

      if (flatGroundMode.value) {
        // 平面底图模式：直接与地面/椭球求交以消除高程视差，同时严格保留原 3D 顶点高度
        let groundHit = null
        if (flatGroundTerrainOn.value && v.scene.globe?.show) {
          groundHit = v.scene.globe.pick(ray, v.scene)
        }
        if (!groundHit) {
          groundHit = v.camera.pickEllipsoid(evt.endPosition, v.scene.globe?.ellipsoid)
        }
        if (!groundHit) return
        const hitCarto = Cesium.Cartographic.fromCartesian(groundHit)
        if (!hitCarto) return
        let preservedHeight = 0
        if (dragIsMid) {
          const aIdx = Math.max(0, (dragInsertAt || 1) - 1)
          const bIdx = (dragInsertAt || 1) % shape.positions.length
          const ca = Cesium.Cartographic.fromCartesian(shape.positions[aIdx])
          const cb = Cesium.Cartographic.fromCartesian(shape.positions[bIdx])
          preservedHeight = ((ca?.height || 0) + (cb?.height || 0)) * 0.5
        } else {
          const cr = Cesium.Cartographic.fromCartesian(refPos)
          preservedHeight = cr?.height || 0
        }
        nextPos = Cesium.Cartesian3.fromRadians(hitCarto.longitude, hitCarto.latitude, preservedHeight)
      } else {
        // 局部水平切平面求交，拖拽 1:1 跟手无视差
        const hit = intersectHorizontalPlane(evt.endPosition, refPos)
        nextPos = hit || pickWorldPosition(evt.endPosition)
      }
      if (!nextPos) return

      if (!dragMoved) {
        dragMoved = true
      }

      if (dragIsMid) {
        shape.positions.splice(dragInsertAt, 0, nextPos)
        shape.kind = 'polygon'
        dragNodeIndex = dragInsertAt
        selectedNodeIndex.value = dragInsertAt
        dragIsMid = false
        dragKind = 'planarNode'
        updateShapeMetrics(shape)
        renderShape(shape)
        enableDragCallbackPolyline(shape)
      } else if (dragNodeIndex !== null) {
        shape.positions[dragNodeIndex] = nextPos
        shape.kind = 'polygon'
        updateShapeMetrics(shape)
        updateShapeEntitiesInPlace(shape)
      }
      emitChange()
      requestRender()
    }

    const handleLeftUp = () => {
      if (!isDraggingNode.value) return
      const shape = shapes.value.find((s) => s.id === dragShapeId)
      const finishedKind = dragKind
      const didMove = dragMoved
      const snap = dragSnapshot
      resetDragState()
      restoreCameraFlags()
      setCanvasCursor('')

      if (didMove && snap) {
        pushUndoSnapshot(snap)
      }
      if (shape) {
        updateShapeMetrics(shape)
        renderShape(shape)
        if (didMove) {
          emitChange()
          if (finishedKind === 'boxTopHandle' || finishedKind === 'prismTopHandle') {
            emitStatus(`已调整「${shape.name}」顶高至 ${shape.zRange[1].toFixed(1)}m（厚度 ${(shape.zRange[1] - shape.zRange[0]).toFixed(1)}m）`)
          } else if (finishedKind === 'boxBottomHandle' || finishedKind === 'prismBottomHandle') {
            emitStatus(`已调整「${shape.name}」底高至 ${shape.zRange[0].toFixed(1)}m（厚度 ${(shape.zRange[1] - shape.zRange[0]).toFixed(1)}m）`)
          } else if (finishedKind === 'boxElevate' || finishedKind === 'prismElevate') {
            emitStatus(`已调整「${shape.name}」高度 · 底 ${shape.zRange[0].toFixed(1)}m / 顶 ${shape.zRange[1].toFixed(1)}m`)
          } else if (finishedKind === 'boxMove' || finishedKind === 'prismMove') {
            emitStatus(`已平移「${shape.name}」`)
          } else if (finishedKind === 'boxResize') {
            const [he, hn] = shape.box.halfExtents
            emitStatus(`已调整「${shape.name}」尺寸 · ${formatDistanceMeters(he * 2)} × ${formatDistanceMeters(hn * 2)}`)
          } else {
            emitStatus(`已更新「${shape.name}」顶点 · 面积 ${formatAreaWithMu(shape.areaSqM)}`)
          }
        }
      }
    }

    // 右键菜单：命中顶点或裁剪框时通知 UI 弹出删除菜单
    selectHandler.setInputAction((evt) => {
      if (typeof onContextMenu !== 'function') return
      const ent = resolveHitEntity(evt.position)
      if (!ent) {
        onContextMenu({ show: false })
        return
      }
      const shape = shapes.value.find((s) => s.id === ent._cropShapeId)
      if (!shape) {
        onContextMenu({ show: false })
        return
      }
      selectedShapeId.value = shape.id
      const isNode = ent._cropType === 'node'
      selectedNodeIndex.value = isNode ? ent._nodeIndex : null
      renderShape(shape)
      const rect = v.scene.canvas.getBoundingClientRect()
      const canDeleteNode = isNode && (!shape.spatial || shape.kind === 'prism') && (shape.positions?.length || 0) > 3
      onContextMenu({
        show: true,
        x: rect.left + evt.position.x,
        y: rect.top + evt.position.y,
        shapeId: shape.id,
        shapeName: shape.name,
        nodeIndex: isNode ? ent._nodeIndex : null,
        isNode,
        canDeleteNode
      })
    }, Cesium.ScreenSpaceEventType.RIGHT_CLICK)

    // 同时注册普通与 ALT 修饰键事件（Cesium 会按当前按键严格分发到对应槽位）
    selectHandler.setInputAction((evt) => {
      if (typeof onContextMenu === 'function') onContextMenu({ show: false })
      handleLeftDown(evt, false)
    }, Cesium.ScreenSpaceEventType.LEFT_DOWN)
    selectHandler.setInputAction((evt) => {
      if (typeof onContextMenu === 'function') onContextMenu({ show: false })
      handleLeftDown(evt, true)
    }, Cesium.ScreenSpaceEventType.LEFT_DOWN, Cesium.KeyboardEventModifier.ALT)
    selectHandler.setInputAction(handleMouseMove, Cesium.ScreenSpaceEventType.MOUSE_MOVE)
    selectHandler.setInputAction(handleMouseMove, Cesium.ScreenSpaceEventType.MOUSE_MOVE, Cesium.KeyboardEventModifier.ALT)
    selectHandler.setInputAction(handleLeftUp, Cesium.ScreenSpaceEventType.LEFT_UP)
    selectHandler.setInputAction(handleLeftUp, Cesium.ScreenSpaceEventType.LEFT_UP, Cesium.KeyboardEventModifier.ALT)
  }

  // ── 编辑操作 ──

  function selectShape(id) {
    const prev = selectedShapeId.value
    if (prev === id) return
    selectedShapeId.value = id
    selectedNodeIndex.value = null
    if (prev) {
      const prevShape = shapes.value.find((s) => s.id === prev)
      if (prevShape) renderShape(prevShape)
    }
    const cur = shapes.value.find((s) => s.id === id)
    if (cur) renderShape(cur)
    requestRender()
  }

  function setShapeMode(id, mode) {
    const shape = shapes.value.find((s) => s.id === id)
    if (!shape || shape.mode === mode) return
    if (shape.spatial && mode === 'keep_inside') {
      emitStatus('空间立体盒仅支持「挖掉框内」模式，如需保留框内请先切换为平面模式', true)
      return
    }
    pushUndoSnapshot()
    shape.mode = mode === 'cut_inside' ? 'cut_inside' : 'keep_inside'
    renderShape(shape)
    emitChange()
    emitStatus(`「${shape.name}」已切换为${shape.mode === 'keep_inside' ? '保留框内' : '挖掉框内'}`)
  }

  function setShapeSpatial(id, spatial) {
    const Cesium = getCesium()
    const shape = shapes.value.find((s) => s.id === id)
    if (!Cesium || !shape) return false
    const targetSpatial = Boolean(spatial)
    if (Boolean(shape.spatial) === targetSpatial) return false

    pushUndoSnapshot()

    if (targetSpatial) {
      if (!Array.isArray(shape.positions) || shape.positions.length < 3) return false
      let minH = Infinity
      let maxH = -Infinity
      for (let i = 0; i < shape.positions.length; i++) {
        const c = Cesium.Cartographic.fromCartesian(shape.positions[i])
        const h = c && Number.isFinite(c.height) ? c.height : 0
        if (h < minH) minH = h
        if (h > maxH) maxH = h
      }
      const zMin = roundCoord(minH + DEFAULT_BOX_BOTTOM_OFFSET, 3)
      const zMax = roundCoord(Math.max(maxH + DEFAULT_BOX_TOP_OFFSET, zMin + 0.5), 3)

      // 平面多边形 -> 原样保留全部 N 个顶点转为空间立体棱柱（不再压成矩形包围盒！）
      if (shape.kind === 'polygon' || shape.positions.length > 4) {
        shape.spatial = true
        shape.kind = 'prism'
        shape.mode = 'cut_inside'
        shape.zRange = [zMin, zMax]
        shape.positions = shape.positions.map((p) => {
          const c = Cesium.Cartographic.fromCartesian(p)
          return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, zMin)
        })
        delete shape.box
        selectedNodeIndex.value = null
        updateShapeMetrics(shape)
        renderShape(shape)
        emitChange()
        emitStatus(`「${shape.name}」已转为 ${shape.positions.length} 边形立体多边形（底 ${zMin.toFixed(1)}m / 顶 ${zMax.toFixed(1)}m）`)
        return true
      }

      // 平面矩形 -> 空间立体切盒（支持长/宽/Yaw 调节）
      const frame = computeEnuFrame(shape.positions, Cesium)
      if (!frame) return false
      let minE = Infinity
      let maxE = -Infinity
      let minN = Infinity
      let maxN = -Infinity
      for (let i = 0; i < shape.positions.length; i++) {
        const [e, n] = frame.enuPts[i]
        if (e < minE) minE = e
        if (e > maxE) maxE = e
        if (n < minN) minN = n
        if (n > maxN) maxN = n
      }
      const centerE = (minE + maxE) * 0.5
      const centerN = (minN + maxN) * 0.5
      const halfE = clamp((maxE - minE) * 0.5, MIN_DEFAULT_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
      const halfN = clamp((maxN - minN) * 0.5, MIN_DEFAULT_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
      const hCenter = (zMin + zMax) * 0.5
      const halfU = clamp((zMax - zMin) * 0.5, MIN_BOX_HALF_U, MAX_BOX_HALF_U)
      const centerWC = Cesium.Matrix4.multiplyByPoint(frame.enuToFixed, new Cesium.Cartesian3(centerE, centerN, 0), new Cesium.Cartesian3())
      const cc = Cesium.Cartographic.fromCartesian(centerWC)
      if (!cc) return false

      shape.spatial = true
      shape.kind = 'box'
      shape.mode = 'cut_inside'
      shape.box = {
        centerLonLatHeight: [
          roundCoord(Cesium.Math.toDegrees(cc.longitude), 8),
          roundCoord(Cesium.Math.toDegrees(cc.latitude), 8),
          roundCoord(hCenter, 3)
        ],
        halfExtents: [roundCoord(halfE, 3), roundCoord(halfN, 3), roundCoord(halfU, 3)],
        yawRad: 0
      }
      syncBoxShapeGeometry(shape, Cesium)
      selectedNodeIndex.value = null
      updateShapeMetrics(shape)
      renderShape(shape)
      emitChange()
      emitStatus(`「${shape.name}」已转为空间立体切盒（底 ${shape.zRange[0].toFixed(1)}m / 顶 ${shape.zRange[1].toFixed(1)}m）`)
      return true
    }

    // 空间立体棱柱 -> 平面多边形（原样保留全部 N 个顶点）
    if (shape.kind === 'prism') {
      shape.spatial = false
      shape.kind = 'polygon'
      delete shape.zRange
      selectedNodeIndex.value = null
      updateShapeMetrics(shape)
      renderShape(shape)
      emitChange()
      emitStatus(`「${shape.name}」已转为平面多边形（全高生效）`)
      return true
    }

    // 空间立体切盒 -> 平面矩形（保留 4 个底角坐标）
    const bottomCorners = shape.box ? computeBoxCornersWC(shape.box, Cesium)?.bottom : shape.positions
    shape.spatial = false
    shape.kind = 'rectangle'
    shape.positions = Array.isArray(bottomCorners) ? bottomCorners.map((p) => Cesium.Cartesian3.clone(p)) : shape.positions
    delete shape.zRange
    delete shape.box
    selectedNodeIndex.value = null
    updateShapeMetrics(shape)
    renderShape(shape)
    emitChange()
    emitStatus(`「${shape.name}」已转为平面裁剪框（全高生效）`)
    return true
  }

  function updateBoxParams(id, params = {}, opts = {}) {
    const Cesium = getCesium()
    const shape = shapes.value.find((s) => s.id === id)
    if (!Cesium || !shape || !shape.spatial || !params) return false

    const recordUndo = opts.recordUndo !== false

    // 立体棱柱仅更新底高/顶高 zRange
    if (shape.kind === 'prism') {
      const curZMin = shape.zRange?.[0] ?? 0
      const curZMax = shape.zRange?.[1] ?? 8
      const hasZMin = Number.isFinite(Number(params.zMin))
      const hasZMax = Number.isFinite(Number(params.zMax))
      if (!hasZMin && !hasZMax) return false
      let nextZMin = curZMin
      let nextZMax = curZMax
      if (hasZMin && hasZMax) {
        nextZMin = Number(params.zMin)
        nextZMax = Math.max(Number(params.zMax), nextZMin + MIN_BOX_HALF_U * 2)
      } else if (hasZMin) {
        nextZMin = Math.min(Number(params.zMin), curZMax - MIN_BOX_HALF_U * 2)
      } else {
        nextZMax = Math.max(Number(params.zMax), curZMin + MIN_BOX_HALF_U * 2)
      }
      if (recordUndo) pushUndoSnapshot()
      shape.zRange = [roundCoord(nextZMin, 3), roundCoord(nextZMax, 3)]
      shape.positions = shape.positions.map((p) => {
        const c = Cesium.Cartographic.fromCartesian(p)
        return Cesium.Cartesian3.fromRadians(c.longitude, c.latitude, shape.zRange[0])
      })
      emitChange()
      requestRender()
      return true
    }

    if (!shape.box) return false
    const nextLon =
      Array.isArray(params.centerLonLatHeight) && Number.isFinite(Number(params.centerLonLatHeight[0]))
        ? Number(params.centerLonLatHeight[0])
        : shape.box.centerLonLatHeight[0]
    const nextLat =
      Array.isArray(params.centerLonLatHeight) && Number.isFinite(Number(params.centerLonLatHeight[1]))
        ? Number(params.centerLonLatHeight[1])
        : shape.box.centerLonLatHeight[1]
    let nextH =
      Array.isArray(params.centerLonLatHeight) && Number.isFinite(Number(params.centerLonLatHeight[2]))
        ? Number(params.centerLonLatHeight[2])
        : shape.box.centerLonLatHeight[2]

    const nextHe = Number.isFinite(Number(params.halfE))
      ? clamp(Number(params.halfE), MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
      : shape.box.halfExtents[0]
    const nextHn = Number.isFinite(Number(params.halfN))
      ? clamp(Number(params.halfN), MIN_BOX_HALF_EXTENT, MAX_BOX_HALF_EXTENT)
      : shape.box.halfExtents[1]
    let nextHu = Number.isFinite(Number(params.halfU))
      ? clamp(Number(params.halfU), MIN_BOX_HALF_U, MAX_BOX_HALF_U)
      : shape.box.halfExtents[2]

    const curZMin = shape.zRange?.[0] ?? shape.box.centerLonLatHeight[2] - shape.box.halfExtents[2]
    const curZMax = shape.zRange?.[1] ?? shape.box.centerLonLatHeight[2] + shape.box.halfExtents[2]
    const hasZMin = Number.isFinite(Number(params.zMin))
    const hasZMax = Number.isFinite(Number(params.zMax))
    if (hasZMin && hasZMax) {
      const zMinVal = Number(params.zMin)
      const zMaxVal = Math.max(Number(params.zMax), zMinVal + MIN_BOX_HALF_U * 2)
      nextH = (zMinVal + zMaxVal) * 0.5
      nextHu = clamp((zMaxVal - zMinVal) * 0.5, MIN_BOX_HALF_U, MAX_BOX_HALF_U)
    } else if (hasZMin) {
      const zMinVal = Math.min(Number(params.zMin), curZMax - MIN_BOX_HALF_U * 2)
      nextH = (zMinVal + curZMax) * 0.5
      nextHu = clamp((curZMax - zMinVal) * 0.5, MIN_BOX_HALF_U, MAX_BOX_HALF_U)
    } else if (hasZMax) {
      const zMaxVal = Math.max(Number(params.zMax), curZMin + MIN_BOX_HALF_U * 2)
      nextH = (curZMin + zMaxVal) * 0.5
      nextHu = clamp((zMaxVal - curZMin) * 0.5, MIN_BOX_HALF_U, MAX_BOX_HALF_U)
    }

    const nextYaw = Number.isFinite(Number(params.yawRad)) ? normalizeYawRad(Number(params.yawRad)) : shape.box.yawRad

    if (recordUndo) {
      pushUndoSnapshot()
    }
    shape.box = {
      centerLonLatHeight: [nextLon, nextLat, nextH],
      halfExtents: [nextHe, nextHn, nextHu],
      yawRad: nextYaw
    }
    syncBoxShapeGeometry(shape, Cesium)
    updateShapeMetrics(shape)
    updateShapeEntitiesInPlace(shape)
    emitChange()
    requestRender()
    return true
  }

  function elevateBox(id, deltaMeters) {
    const shape = shapes.value.find((s) => s.id === id)
    const delta = Number(deltaMeters)
    if (!shape || !shape.spatial || !shape.zRange || !Number.isFinite(delta) || Math.abs(delta) < 1e-6) {
      return false
    }
    const nextZMin = shape.zRange[0] + delta
    const nextZMax = shape.zRange[1] + delta
    const ok = updateBoxParams(id, { zMin: nextZMin, zMax: nextZMax }, { recordUndo: true })
    if (ok) {
      const sign = delta > 0 ? '+' : ''
      emitStatus(`「${shape.name}」已${delta > 0 ? '抬升' : '下降'} ${sign}${delta.toFixed(1)}m（底 ${shape.zRange[0].toFixed(1)}m / 顶 ${shape.zRange[1].toFixed(1)}m）`)
    }
    return ok
  }

  function getPrismData(enuFrame = null) {
    const Cesium = getCesium()
    if (!Cesium) return []
    const fixedToEnu = enuFrame?.fixedToEnu || (enuFrame instanceof Cesium.Matrix4 ? enuFrame : null)
    const result = []
    for (const s of shapes.value) {
      if (!s.spatial || s.kind !== 'prism' || s.visible === false || !Array.isArray(s.positions) || s.positions.length < 3) continue
      const geom = computePrismGeomWC(s, Cesium)
      if (!geom) continue
      let zMinEnu = null
      let zMaxEnu = null
      let enuPoly = null
      if (fixedToEnu) {
        const tmp = new Cesium.Cartesian3()
        enuPoly = s.positions.map((p) => {
          Cesium.Matrix4.multiplyByPoint(fixedToEnu, p, tmp)
          return [tmp.x, tmp.y]
        })
        Cesium.Matrix4.multiplyByPoint(fixedToEnu, geom.bottomCenter, tmp)
        zMinEnu = tmp.z
        Cesium.Matrix4.multiplyByPoint(fixedToEnu, geom.topCenter, tmp)
        zMaxEnu = tmp.z
      }
      result.push({
        id: s.id,
        name: s.name,
        positionsWC: s.positions,
        enuPoly,
        anchorLonLat: geom.anchorLonLat,
        zRange: [geom.zMin, geom.zMax],
        zMinEnu,
        zMaxEnu
      })
    }
    return result
  }

  function getBoxObbData(enuFrame = null) {
    const Cesium = getCesium()
    if (!Cesium) return []
    const fixedToEnu = enuFrame?.fixedToEnu || (enuFrame instanceof Cesium.Matrix4 ? enuFrame : null)
    const result = []
    for (const s of shapes.value) {
      if (!s.spatial || s.visible === false || !s.box) continue
      const [lon, lat, h] = s.box.centerLonLatHeight
      const centerWC = Cesium.Cartesian3.fromDegrees(lon, lat, h)
      let enuCenter = null
      if (fixedToEnu) {
        const local = Cesium.Matrix4.multiplyByPoint(fixedToEnu, centerWC, new Cesium.Cartesian3())
        enuCenter = [local.x, local.y, local.z]
      }
      result.push({
        id: s.id,
        name: s.name,
        centerLonLatHeight: [lon, lat, h],
        centerWC,
        enuCenter,
        halfExtents: [...s.box.halfExtents],
        zRange: s.zRange ? [...s.zRange] : [h - s.box.halfExtents[2], h + s.box.halfExtents[2]],
        yawRad: s.box.yawRad
      })
    }
    return result
  }

  function setShapeVisible(id, visible) {
    const shape = shapes.value.find((s) => s.id === id)
    if (!shape) return
    pushUndoSnapshot()
    shape.visible = Boolean(visible)
    renderShape(shape)
    emitChange()
  }

  function renameShape(id, name) {
    const shape = shapes.value.find((s) => s.id === id)
    if (!shape) return
    const clean = String(name || '').trim()
    if (!clean || clean === shape.name) return
    pushUndoSnapshot()
    shape.name = clean.slice(0, 32)
    emitChange()
  }

  function deleteShape(id) {
    const idx = shapes.value.findIndex((s) => s.id === id)
    if (idx === -1) return
    pushUndoSnapshot()
    const [removed] = shapes.value.splice(idx, 1)
    removeShapeEntities(removed.id)
    if (selectedShapeId.value === id) {
      selectedShapeId.value = shapes.value[0]?.id || null
      selectedNodeIndex.value = null
      if (selectedShapeId.value) {
        const next = shapes.value.find((s) => s.id === selectedShapeId.value)
        if (next) renderShape(next)
      }
    }
    emitChange()
    emitStatus(`已删除线框「${removed.name}」`)
  }

  function removeNode(shapeId, nodeIndex) {
    const shape = shapes.value.find((s) => s.id === shapeId)
    if (!shape || nodeIndex === null || nodeIndex === undefined) return false
    if (shape.spatial && shape.kind !== 'prism') {
      emitStatus('立体切盒固定为 4 角矩形，不可单独删点，请删除整个立体盒', true)
      return false
    }
    if (!shape.positions || shape.positions.length <= 3) {
      emitStatus('至少需要保留 3 个顶点，如需移除请删除整个对象', true)
      return false
    }
    if (nodeIndex < 0 || nodeIndex >= shape.positions.length) return false
    pushUndoSnapshot()
    shape.positions.splice(nodeIndex, 1)
    if (!shape.spatial) shape.kind = 'polygon'
    if (selectedShapeId.value === shapeId) selectedNodeIndex.value = null
    updateShapeMetrics(shape)
    renderShape(shape)
    emitChange()
    emitStatus(`已删除顶点，「${shape.name}」剩余 ${shape.positions.length} 个顶点`)
    return true
  }

  function removeSelectedNode() {
    if (!selectedShapeId.value || selectedNodeIndex.value === null) return false
    return removeNode(selectedShapeId.value, selectedNodeIndex.value)
  }

  function undo() {
    // 绘制中：撤销上一个已点击顶点
    if (isDrawing.value) {
      if (drawMode.value === 'box') {
        rectAnchor = null
        boxPreview = null
        drawPositions = []
        previewVertexCount.value = 0
        clearPreviewEntities()
        requestRender()
        emitStatus('已撤销立体切盒起点')
        return true
      }
      if (drawMode.value === 'rectangle') {
        rectAnchor = null
        rectPreviewCorners = []
        drawPositions = []
        previewVertexCount.value = 0
        clearPreviewEntities()
        requestRender()
        emitStatus('已撤销矩形起点')
        return true
      }
      if (drawPositions.length === 0) return false
      drawPositions.pop()
      movePositions = drawPositions.map((p) => getCesium().Cartesian3.clone(p))
      previewVertexCount.value = drawPositions.length
      refreshPreviewNodes()
      requestRender()
      emitStatus(`已撤销上一点（剩余 ${drawPositions.length} 点）`)
      return true
    }

    // 编辑态：回退操作栈并压入重做栈
    if (undoStack.length === 0) return false
    const currentSnap = serializeShapesSnapshot()
    const snap = undoStack.pop()
    undoDepth.value = undoStack.length
    redoStack.push(currentSnap)
    if (redoStack.length > MAX_UNDO_STEPS) {
      redoStack.shift()
    }
    redoDepth.value = redoStack.length
    applySnapshot(snap)
    emitStatus('已撤销上一步裁剪操作')
    return true
  }

  function redo() {
    if (isDrawing.value || redoStack.length === 0) return false
    const currentSnap = serializeShapesSnapshot()
    const snap = redoStack.pop()
    redoDepth.value = redoStack.length
    pushUndoSnapshot(currentSnap, false)
    applySnapshot(snap)
    emitStatus('已重做上一步裁剪操作')
    return true
  }

  function clearAllShapes(recordUndo = true) {
    if (shapes.value.length === 0 && !isDrawing.value) return
    if (recordUndo && shapes.value.length > 0) {
      pushUndoSnapshot()
    }
    stopDrawing(false)
    for (const s of shapes.value) removeShapeEntities(s.id)
    shapes.value = []
    selectedShapeId.value = null
    selectedNodeIndex.value = null
    clearSelectHandler()
    emitChange()
    requestRender()
  }

  function toggleSegmentLabels() {
    showSegmentLabels.value = !showSegmentLabels.value
    renderAllShapes()
  }

  // ── 序列化 / 恢复 ──

  function getShapesData() {
    const Cesium = getCesium()
    if (!Cesium) return []
    return shapes.value.map((s) => {
      if (s.spatial && s.kind === 'prism') {
        const zMin = s.zRange?.[0] ?? 0
        const zMax = s.zRange?.[1] ?? 8
        return {
          id: s.id,
          name: s.name,
          kind: 'prism',
          mode: 'cut_inside',
          visible: s.visible !== false,
          spatial: true,
          wgs84Polygon: positionsToWgs84(s.positions, Cesium),
          zRange: [roundCoord(zMin, 3), roundCoord(zMax, 3)]
        }
      }
      if (s.spatial && s.box) {
        const zMin = s.zRange?.[0] ?? s.box.centerLonLatHeight[2] - s.box.halfExtents[2]
        const zMax = s.zRange?.[1] ?? s.box.centerLonLatHeight[2] + s.box.halfExtents[2]
        return {
          id: s.id,
          name: s.name,
          kind: 'box',
          mode: 'cut_inside',
          visible: s.visible !== false,
          spatial: true,
          wgs84Polygon: positionsToWgs84(s.positions, Cesium),
          zRange: [roundCoord(zMin, 3), roundCoord(zMax, 3)],
          box: {
            centerLonLatHeight: [
              roundCoord(s.box.centerLonLatHeight[0], 8),
              roundCoord(s.box.centerLonLatHeight[1], 8),
              roundCoord(s.box.centerLonLatHeight[2], 3)
            ],
            halfExtents: [
              roundCoord(s.box.halfExtents[0], 3),
              roundCoord(s.box.halfExtents[1], 3),
              roundCoord(s.box.halfExtents[2], 3)
            ],
            yawRad: roundCoord(s.box.yawRad, 6)
          }
        }
      }
      return {
        id: s.id,
        name: s.name,
        kind: s.kind,
        mode: s.mode,
        visible: s.visible !== false,
        spatial: false,
        wgs84Polygon: positionsToWgs84(s.positions, Cesium)
      }
    })
  }

  function loadShapesData(items) {
    const Cesium = getCesium()
    if (!Cesium || !Array.isArray(items)) return
    for (const s of shapes.value) removeShapeEntities(s.id)
    undoStack.length = 0
    undoDepth.value = 0
    redoStack.length = 0
    redoDepth.value = 0

    const loaded = []
    for (const item of items) {
      if (item?.spatial === true && item?.kind === 'prism') {
        const coords = Array.isArray(item?.wgs84Polygon) ? item.wgs84Polygon : []
        let pts = coords
        if (pts.length > 3) {
          const f = pts[0]
          const l = pts[pts.length - 1]
          if (Math.abs(f[0] - l[0]) < 1e-8 && Math.abs(f[1] - l[1]) < 1e-8) pts = pts.slice(0, -1)
        }
        if (pts.length < 3) continue
        const z0 = Array.isArray(item.zRange) && item.zRange.length >= 2 ? Number(item.zRange[0]) : Number(pts[0][2] || 0)
        const z1 = Array.isArray(item.zRange) && item.zRange.length >= 2 ? Number(item.zRange[1]) : z0 + 8
        const zMin = Number.isFinite(z0) ? z0 : 0
        const zMax = Number.isFinite(z1) && z1 > zMin ? z1 : zMin + 8
        const shape = {
          id: item.id || createId('prism'),
          name: item.name || `立体多边形 ${loaded.length + 1}`,
          kind: 'prism',
          mode: 'cut_inside',
          visible: item.visible !== false,
          spatial: true,
          zRange: [zMin, zMax],
          positions: pts.map((c) => Cesium.Cartesian3.fromDegrees(Number(c[0]), Number(c[1]), zMin)),
          areaSqM: 0,
          areaMu: 0,
          perimeterM: 0
        }
        updateShapeMetrics(shape)
        loaded.push(shape)
        continue
      }
      if (item?.spatial === true && item?.box) {
        const c = item.box.centerLonLatHeight
        const he = item.box.halfExtents
        if (!Array.isArray(c) || c.length < 3 || !Array.isArray(he) || he.length < 3) continue
        const lon = Number(c[0])
        const lat = Number(c[1])
        let hCenter = Number(c[2])
        const halfE = Number(he[0])
        const halfN = Number(he[1])
        let halfU = Number(he[2])
        const yawRad = Number(item.box.yawRad) || 0
        if (!Number.isFinite(lon) || !Number.isFinite(lat) || !Number.isFinite(hCenter)) continue
        if (!Number.isFinite(halfE) || !Number.isFinite(halfN) || !Number.isFinite(halfU)) continue
        if (Array.isArray(item.zRange) && item.zRange.length >= 2) {
          const z0 = Number(item.zRange[0])
          const z1 = Number(item.zRange[1])
          if (Number.isFinite(z0) && Number.isFinite(z1) && z1 > z0) {
            hCenter = (z0 + z1) * 0.5
            halfU = Math.max(MIN_BOX_HALF_U, (z1 - z0) * 0.5)
          }
        }
        const shape = {
          id: item.id || createId('box'),
          name: item.name || `立体切盒 ${loaded.length + 1}`,
          kind: 'box',
          mode: 'cut_inside',
          visible: item.visible !== false,
          spatial: true,
          positions: [],
          zRange: [0, 0],
          box: {
            centerLonLatHeight: [lon, lat, hCenter],
            halfExtents: [halfE, halfN, halfU],
            yawRad
          },
          areaSqM: 0,
          areaMu: 0,
          perimeterM: 0
        }
        syncBoxShapeGeometry(shape, Cesium)
        updateShapeMetrics(shape)
        loaded.push(shape)
        continue
      }

      const coords = Array.isArray(item?.wgs84Polygon) ? item.wgs84Polygon : []
      // 去掉末尾闭合重复点
      let pts = coords
      if (pts.length > 3) {
        const f = pts[0]
        const l = pts[pts.length - 1]
        if (Math.abs(f[0] - l[0]) < 1e-8 && Math.abs(f[1] - l[1]) < 1e-8) {
          pts = pts.slice(0, -1)
        }
      }
      if (pts.length < 3) continue
      const shape = {
        id: item.id || createId('crop'),
        name: item.name || (item.mode === 'cut_inside' ? `挖洞框 ${loaded.length + 1}` : `保留框 ${loaded.length + 1}`),
        kind: item.kind === 'rectangle' ? 'rectangle' : 'polygon',
        mode: item.mode === 'cut_inside' ? 'cut_inside' : 'keep_inside',
        visible: item.visible !== false,
        spatial: false,
        positions: pts.map((c) => Cesium.Cartesian3.fromDegrees(Number(c[0]), Number(c[1]), Number(c[2] || 0))),
        areaSqM: 0,
        areaMu: 0,
        perimeterM: 0
      }
      updateShapeMetrics(shape)
      loaded.push(shape)
    }

    shapes.value = loaded
    selectedShapeId.value = loaded[0]?.id || null
    selectedNodeIndex.value = null
    renderAllShapes()
    setupSelectHandler()
  }

  function dispose() {
    resetDragState()
    stopDrawing(false)
    clearSelectHandler()
    restoreCameraFlags()
    for (const s of shapes.value) removeShapeEntities(s.id)
    entityMap.clear()
  }

  onUnmounted(() => {
    dispose()
  })

  return {
    drawMode,
    nextDrawMode,
    shapes,
    selectedShapeId,
    selectedShape,
    selectedNodeIndex,
    isDrawing,
    isDraggingNode,
    previewVertexCount,
    canUndo,
    canRedo,
    showSegmentLabels,
    flatGroundMode,
    flatGroundTerrainOn,
    startDrawing,
    finishDrawing,
    stopDrawing,
    selectShape,
    setShapeMode,
    setShapeSpatial,
    setShapeVisible,
    renameShape,
    deleteShape,
    removeNode,
    removeSelectedNode,
    updateBoxParams,
    elevateBox,
    getGroundReferenceHeight,
    getBoxObbData,
    getPrismData,
    undo,
    redo,
    clearAllShapes,
    toggleSegmentLabels,
    setFlatGroundMode,
    renderAllShapes,
    getShapesData,
    loadShapesData,
    dispose
  }
}
