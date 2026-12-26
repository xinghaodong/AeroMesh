// 文件说明：三维查看器多线框裁剪绘制与编辑 Composable（零 element-plus / turf / 业务 API 依赖，适配 Cesium 1.148.1）。
// 交互参考：useMapDrawing.js（绘制、顶点拖拽、中点插点、删除顶点、撤销、右键/双击闭合、面积计算）。
// 关键原则：闭合后的裁剪框不渲染灰黑半透明填充面，只保留发光线框与可拖拽角点，避免挖洞后遮挡洞口。

import { computed, onUnmounted, ref } from 'vue'

const MAX_POLYGON_VERTICES = 32
const MIN_POINT_DISTANCE = 0.25 // 米，过滤重复连击噪点
const MU_PER_SQM = 1 / 666.6666667
const MAX_UNDO_STEPS = 40

// ── 几何计算纯函数（局部 ENU 切平面，无外部依赖） ──

function createId(prefix = 'crop') {
  return `${prefix}_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`
}

export function getModeColorHex(mode, selected = false) {
  if (mode === 'keep_inside') {
    return selected ? '#30d158' : '#28b84e'
  }
  return selected ? '#ff9f0a' : '#e08b06'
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

  const drawMode = ref(null) // null | 'polygon' | 'rectangle'
  const nextDrawMode = ref('keep_inside') // 新画框默认模式：keep_inside | cut_inside
  const shapes = ref([]) // [{ id, name, kind, mode, visible, positions, areaSqM, areaMu, perimeterM }]
  const selectedShapeId = ref(null)
  const selectedNodeIndex = ref(null)
  const isDraggingNode = ref(false)
  const previewVertexCount = ref(0)
  const undoDepth = ref(0)
  const showSegmentLabels = ref(true)

  const isDrawing = computed(() => drawMode.value !== null)
  const canUndo = computed(() => (isDrawing.value ? drawPositions.length > 0 : undoDepth.value > 0))
  const selectedShape = computed(() => shapes.value.find((s) => s.id === selectedShapeId.value) || null)

  // 非响应式存储 Cesium 实体与处理器，避免 Vue Proxy 包装 Cesium 对象
  const entityMap = new Map() // shapeId -> Cesium.Entity[]
  let previewEntities = []
  let previewLabel = null
  let drawPositions = []
  let movePositions = []
  let rectAnchor = null
  let rectPreviewCorners = []
  let drawHandler = null
  let selectHandler = null
  let savedCameraState = null

  // 拖拽状态
  let dragShapeId = null
  let dragNodeIndex = null
  let dragIsMid = false
  let dragInsertAt = null
  let dragMoved = false
  let dragSnapshot = null

  // 撤销栈（保存序列化快照）
  const undoStack = []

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

  function serializeShapesSnapshot() {
    const Cesium = getCesium()
    if (!Cesium) return []
    return shapes.value.map((s) => ({
      id: s.id,
      name: s.name,
      kind: s.kind,
      mode: s.mode,
      visible: s.visible,
      wgs84: positionsToWgs84(s.positions, Cesium)
    }))
  }

  function pushUndoSnapshot(snapshot = null) {
    const snap = snapshot || serializeShapesSnapshot()
    undoStack.push(snap)
    if (undoStack.length > MAX_UNDO_STEPS) {
      undoStack.shift()
    }
    undoDepth.value = undoStack.length
  }

  function applySnapshot(snap) {
    const Cesium = getCesium()
    const v = getViewer()
    if (!Cesium || !v) return
    for (const s of shapes.value) removeShapeEntities(s.id)
    shapes.value = snap.map((item) => {
      const s = {
        id: item.id,
        name: item.name,
        kind: item.kind,
        mode: item.mode,
        visible: item.visible !== false,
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

  function pickWorldPosition(screenPos) {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return null
    const scene = v.scene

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
      const list = v.scene.drillPick(screenPos, 12)
      const nodeHit = list.find((item) => item?.id?._cropShapeId && item.id._cropType === 'node')
      if (nodeHit) return nodeHit.id
      const midHit = list.find((item) => item?.id?._cropShapeId && item.id._cropType === 'midNode')
      if (midHit) return midHit.id
      const bodyHit = list.find((item) => item?.id?._cropShapeId)
      return bodyHit ? bodyHit.id : null
    } catch {
      const single = v.scene.pick(screenPos)
      return single?.id?._cropShapeId ? single.id : null
    }
  }

  // ── 渲染闭合线框（无灰黑半透明遮挡填充，挖洞彻底通透） ──

  function renderShape(shape) {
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

    const closedPos = pos.length >= 3 ? [...pos, pos[0]] : [...pos]

    // 清晰闭合线框（静态坐标数组以便 depthFailMaterial 生效；去掉半像素白描边避免糊化）
    entities.push(
      v.entities.add({
        show,
        polyline: {
          positions: closedPos,
          width: selected ? 2.5 : 2.0,
          material: baseColor.withAlpha(selected ? 1.0 : 0.9),
          depthFailMaterial: baseColor.withAlpha(selected ? 1.0 : 0.9)
        },
        _cropShapeId: shape.id,
        _cropType: 'body'
      })
    )

    // 可拖拽顶点角点
    for (let i = 0; i < pos.length; i++) {
      const isNodeSelected = selected && selectedNodeIndex.value === i
      entities.push(
        v.entities.add({
          show,
          position: pos[i],
          point: {
            pixelSize: isNodeSelected ? 11 : selected ? 9 : 6,
            color: isNodeSelected ? Cesium.Color.fromCssColorString('#ffffff') : selected ? Cesium.Color.WHITE : baseColor,
            outlineColor: isNodeSelected ? Cesium.Color.fromCssColorString('#0a84ff') : baseColor,
            outlineWidth: isNodeSelected ? 3 : 2,
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          },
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
        const mid = Cesium.Cartesian3.midpoint(a, b, new Cesium.Cartesian3())

        entities.push(
          v.entities.add({
            position: mid,
            point: {
              pixelSize: 6,
              color: Cesium.Color.WHITE.withAlpha(0.72),
              outlineColor: baseColor,
              outlineWidth: 1.2,
              disableDepthTestDistance: Number.POSITIVE_INFINITY
            },
            _cropShapeId: shape.id,
            _cropType: 'midNode',
            _midInsertAt: i + 1
          })
        )

        if (showSegmentLabels.value) {
          const dist = Cesium.Cartesian3.distance(a, b)
          entities.push(
            v.entities.add({
              position: mid,
              label: {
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
              },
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
          return cur.positions.length >= 3 ? [...cur.positions, cur.positions[0]] : [...cur.positions]
        }, false)
        break
      }
    }
  }

  function updateShapeEntitiesInPlace(shape) {
    const Cesium = getCesium()
    const list = entityMap.get(shape.id)
    if (!Cesium || !list || !shape.positions) return
    const pos = shape.positions
    const closedPos = pos.length >= 3 ? [...pos, pos[0]] : [...pos]
    for (const e of list) {
      if (e._cropType === 'body' && e.polyline) {
        // 拖拽期使用 CallbackProperty 同步读取 shape.positions，避免赋值静态数组触发异步重建闪烁/断开
        if (!isDraggingNode.value) {
          e.polyline.positions = closedPos
        }
      } else if (e._cropType === 'node' && pos[e._nodeIndex]) {
        e.position = pos[e._nodeIndex]
      } else if (e._cropType === 'midNode') {
        const aIdx = e._midInsertAt - 1
        const bIdx = e._midInsertAt % pos.length
        if (pos[aIdx] && pos[bIdx]) {
          e.position = Cesium.Cartesian3.midpoint(pos[aIdx], pos[bIdx], new Cesium.Cartesian3())
        }
      } else if (e._cropType === 'label') {
        const a = pos[e._segIndex]
        const b = pos[(e._segIndex + 1) % pos.length]
        if (a && b) {
          e.position = Cesium.Cartesian3.midpoint(a, b, new Cesium.Cartesian3())
          e.label.text = formatDistanceMeters(Cesium.Cartesian3.distance(a, b))
        }
      }
    }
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

    const color = Cesium.Color.fromCssColorString(getModeColorHex(nextDrawMode.value, true))

    const lineEnt = v.entities.add({
      polyline: {
        positions: new Cesium.CallbackProperty(() => {
          if (mode === 'rectangle') {
            if (rectPreviewCorners.length < 4) return []
            return [...rectPreviewCorners, rectPreviewCorners[0]]
          }
          if (movePositions.length < 2) return []
          if (movePositions.length >= 3) return [...movePositions, movePositions[0]]
          return [...movePositions]
        }, false),
        width: 2.5,
        material: color
      }
    })
    previewEntities.push(lineEnt)

    previewLabel = v.entities.add({
      position: new Cesium.CallbackProperty(() => {
        if (mode === 'rectangle') {
          return rectPreviewCorners[2] || rectAnchor || Cesium.Cartesian3.ZERO
        }
        return movePositions[movePositions.length - 1] || Cesium.Cartesian3.ZERO
      }, false),
      label: {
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
    })
  }

  function refreshPreviewNodes() {
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium) return
    // 保留第 0 个 polyline 预览实体，重建角点
    while (previewEntities.length > 1) {
      safeRemove(previewEntities.pop())
    }
    const color = Cesium.Color.fromCssColorString(getModeColorHex(nextDrawMode.value, true))
    for (const p of drawPositions) {
      previewEntities.push(
        v.entities.add({
          position: p,
          point: {
            pixelSize: 8,
            color: Cesium.Color.WHITE,
            outlineColor: color,
            outlineWidth: 2,
            disableDepthTestDistance: Number.POSITIVE_INFINITY
          }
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

    nextDrawMode.value = mode === 'cut_inside' ? 'cut_inside' : 'keep_inside'
    drawMode.value = kind === 'rectangle' ? 'rectangle' : 'polygon'
    drawPositions = []
    movePositions = []
    rectAnchor = null
    rectPreviewCorners = []
    previewVertexCount.value = 0
    setCanvasCursor('crosshair')

    const modeLabel = nextDrawMode.value === 'keep_inside' ? '保留框内' : '挖掉框内'
    emitStatus(
      drawMode.value === 'rectangle'
        ? `绘制矩形（${modeLabel}）：左键定第 1 角点，再次左键定对角点，Esc 取消`
        : `绘制多边形（${modeLabel}）：左键加点，右键/双击闭合，Backspace 撤销上一点，Esc 取消`
    )

    drawHandler = new Cesium.ScreenSpaceEventHandler(v.scene.canvas)

    drawHandler.setInputAction((evt) => {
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
      if (drawMode.value !== 'polygon') return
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
      if (drawMode.value === 'rectangle') {
        stopDrawing(true)
        emitStatus('已取消绘制矩形')
        return
      }
      finishDrawing()
    }, Cesium.ScreenSpaceEventType.RIGHT_CLICK)
  }

  function commitNewShape(kind, positions) {
    const Cesium = getCesium()
    if (!Cesium) return
    pushUndoSnapshot()

    const sameModeCount = shapes.value.filter((s) => s.mode === nextDrawMode.value).length + 1
    const defaultName = nextDrawMode.value === 'keep_inside' ? `保留框 ${sameModeCount}` : `挖洞框 ${sameModeCount}`
    const shape = {
      id: createId('crop'),
      name: defaultName,
      kind,
      mode: nextDrawMode.value,
      visible: true,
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

  function finishDrawing() {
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

  function setupSelectHandler() {
    clearSelectHandler()
    const v = getViewer()
    const Cesium = getCesium()
    if (!v || !Cesium || v.isDestroyed?.() || drawMode.value !== null) return

    selectHandler = new Cesium.ScreenSpaceEventHandler(v.scene.canvas)

    selectHandler.setInputAction((evt) => {
      let ent = pickCropEntity(evt.position)

      // 屏幕空间容差：选中线框的顶点附近 18px 内直接命中，避免细点难拖
      if (!ent && selectedShapeId.value) {
        const cur = shapes.value.find((s) => s.id === selectedShapeId.value)
        if (cur && cur.visible !== false && cur.positions) {
          for (let i = 0; i < cur.positions.length; i++) {
            const win = Cesium.SceneTransforms.worldToWindowCoordinates(v.scene, cur.positions[i])
            if (win && Cesium.Cartesian2.distance(win, evt.position) <= 18) {
              ent = { _cropShapeId: cur.id, _cropType: 'node', _nodeIndex: i }
              break
            }
          }
        }
      }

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

      if (ent._cropType === 'node' || ent._cropType === 'midNode') {
        isDraggingNode.value = true
        dragShapeId = shape.id
        dragIsMid = ent._cropType === 'midNode'
        dragNodeIndex = ent._cropType === 'node' ? ent._nodeIndex : null
        dragInsertAt = dragIsMid ? ent._midInsertAt : null
        dragMoved = false
        dragSnapshot = serializeShapesSnapshot()
        saveCameraFlags()
        setCanvasCursor('grabbing')
        enableDragCallbackPolyline(shape)
      }
    }, Cesium.ScreenSpaceEventType.LEFT_DOWN)

    selectHandler.setInputAction((evt) => {
      if (!isDraggingNode.value || !dragShapeId) return
      const shape = shapes.value.find((s) => s.id === dragShapeId)
      if (!shape) return

      const refIdx = dragNodeIndex !== null ? dragNodeIndex : Math.max(0, (dragInsertAt || 1) - 1)
      const refPos = shape.positions[refIdx]
      if (!refPos) return

      // 局部水平切平面求交，拖拽 1:1 跟手无视差
      const ray = v.camera.getPickRay(evt.endPosition)
      if (!ray) return
      const normal = Cesium.Ellipsoid.WGS84.geodeticSurfaceNormal(refPos)
      const plane = Cesium.Plane.fromPointNormal(refPos, normal)
      let hit = Cesium.IntersectionTests.rayPlane(ray, plane, new Cesium.Cartesian3())

      if (hit) {
        const camPos = v.camera.positionWC
        if (Cesium.Cartesian3.distance(camPos, hit) > Cesium.Cartesian3.distance(camPos, refPos) * 6) {
          hit = null
        }
      }
      const nextPos = hit || pickWorldPosition(evt.endPosition)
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
    }, Cesium.ScreenSpaceEventType.MOUSE_MOVE)

    selectHandler.setInputAction(() => {
      if (!isDraggingNode.value) return
      const shape = shapes.value.find((s) => s.id === dragShapeId)
      const didMove = dragMoved
      const snap = dragSnapshot
      isDraggingNode.value = false
      dragShapeId = null
      dragNodeIndex = null
      dragIsMid = false
      dragInsertAt = null
      dragMoved = false
      dragSnapshot = null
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
          emitStatus(`已更新「${shape.name}」顶点 · 面积 ${formatAreaWithMu(shape.areaSqM)}`)
        }
      }
    }, Cesium.ScreenSpaceEventType.LEFT_UP)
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
    pushUndoSnapshot()
    shape.mode = mode === 'cut_inside' ? 'cut_inside' : 'keep_inside'
    renderShape(shape)
    emitChange()
    emitStatus(`「${shape.name}」已切换为${shape.mode === 'keep_inside' ? '保留框内' : '挖掉框内'}`)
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

  function removeSelectedNode() {
    if (!selectedShapeId.value || selectedNodeIndex.value === null) return false
    const shape = shapes.value.find((s) => s.id === selectedShapeId.value)
    if (!shape) return false
    if (shape.positions.length <= 3) {
      emitStatus('线框至少需要保留 3 个顶点，如需移除请删除整个线框', true)
      return false
    }
    pushUndoSnapshot()
    shape.positions.splice(selectedNodeIndex.value, 1)
    shape.kind = 'polygon'
    selectedNodeIndex.value = null
    updateShapeMetrics(shape)
    renderShape(shape)
    emitChange()
    emitStatus(`已删除顶点，「${shape.name}」剩余 ${shape.positions.length} 个顶点`)
    return true
  }

  function undo() {
    // 绘制中：撤销上一个已点击顶点
    if (isDrawing.value) {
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

    // 编辑态：回退操作栈
    if (undoStack.length === 0) return false
    const snap = undoStack.pop()
    undoDepth.value = undoStack.length
    applySnapshot(snap)
    emitStatus('已撤销上一步裁剪操作')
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
    return shapes.value.map((s) => ({
      id: s.id,
      name: s.name,
      kind: s.kind,
      mode: s.mode,
      visible: s.visible !== false,
      wgs84Polygon: positionsToWgs84(s.positions, Cesium)
    }))
  }

  function loadShapesData(items) {
    const Cesium = getCesium()
    if (!Cesium || !Array.isArray(items)) return
    for (const s of shapes.value) removeShapeEntities(s.id)
    undoStack.length = 0
    undoDepth.value = 0

    const loaded = []
    for (const item of items) {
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
    showSegmentLabels,
    startDrawing,
    finishDrawing,
    stopDrawing,
    selectShape,
    setShapeMode,
    setShapeVisible,
    renameShape,
    deleteShape,
    removeSelectedNode,
    undo,
    clearAllShapes,
    toggleSegmentLabels,
    renderAllShapes,
    getShapesData,
    loadShapesData,
    dispose
  }
}
