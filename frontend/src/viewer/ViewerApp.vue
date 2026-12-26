<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref } from 'vue'
import { darkTheme, zhCN } from 'naive-ui'
import { CubeOutline, LocateOutline } from '@vicons/ionicons5'
import { APP_FONT_FAMILY } from '../theme/fonts'
import {
  buildBoundaryGeoJSON,
  computeEnuFrame,
  convexHull2D,
  ensureCCW2D,
  formatAreaWithMu,
  isConvexPolygon2D,
  useCropDrawing
} from './useCropDrawing'

const ION_TOKEN_STORAGE_KEY = 'aeromesh_cesium_ion_token'

const loading = ref(true)
const statusText = ref('初始化中...')
const statusError = ref(false)
const meta = ref(null)

const showMesh = ref(true)
const showPointCloud = ref(false)
const showSplat = ref(false)
const showOrtho = ref(false)
const showSatellite = ref(false)
const terrainMode = ref('none') // 'none' | 'dtm' | 'dsm' | 'global'
const depthTestOn = ref(false)
const altOffset = ref(0)
const snapOffset = ref(null)
const showTokenModal = ref(false)
const tokenInput = ref('')

// 多线框裁剪状态（支持 Mesh/Globe 原生 ClippingPolygonCollection、Splat CustomShader、PointCloud ClippingPlaneCollection）
const showCropPanel = ref(false)
const cropTargets = reactive({
  mesh: true,
  pointCloud: true,
  splat: true,
  terrain: true
})
const cropZMin = ref(-60)
const cropZMax = ref(60)
const cropZBound = ref({ min: -120, max: 120 })
const cropWarnings = ref([])
const cropSaving = ref(false)
const cropSavedExists = ref(false)
const editingShapeId = ref(null)
const editingShapeName = ref('')

const sseOptions = [
  { label: '精细 (8)', value: 8 },
  { label: '标准 (16)', value: 16 },
  { label: '流畅 (24)', value: 24 }
]
const sseIndex = ref(1)

const containerRef = ref(null)
const orbitMode = ref(false)
let viewer = null
let meshTileset = null
let pcTileset = null
let splatTileset = null
let splatBaseTransform = null
let splatUpDir = null
let orthoLayer = null
let satelliteLayer = null
let worldTerrainProvider = null
let terrainBounds = null

// 裁剪内部渲染状态
let cropEnuOriginWC = null
let cropEastWC = null
let cropNorthWC = null
let cropUpWC = null
let cropSplatShader = null
let cropSplatSignature = ''
let cropPreRenderRemove = null

// 轨道相机状态：无论 globe 是否隐藏，都围绕目标中心丝滑旋转/缩放/平移
let orbitTarget = null
let orbitHeading = 0.0
let orbitPitch = -0.35
let orbitRange = 80.0
let activeDrag = null
let lastPointer = { x: 0, y: 0 }
let boundCanvas = null

const themeOverrides = computed(() => ({
  common: {
    fontFamily: APP_FONT_FAMILY,
    primaryColor: '#0A84FF',
    borderRadius: '8px'
  }
}))

function getActiveCropTileset() {
  if (splatTileset && showSplat.value) return splatTileset
  if (meshTileset && showMesh.value) return meshTileset
  if (pcTileset && showPointCloud.value) return pcTileset
  return meshTileset || splatTileset || pcTileset
}

function getReferenceCenter() {
  const refTs = getActiveCropTileset()
  const bs = refTs?.boundingSphere
  if (!bs?.center) return null
  return { center: bs.center, radius: bs.radius || 100 }
}

const cropDrawing = useCropDrawing(() => viewer, {
  getCesium: () => window.Cesium,
  getReferenceCenter,
  onChange: () => {
    applyAllLayerClips()
  },
  onStatus: (msg, isErr) => {
    statusError.value = Boolean(isErr)
    statusText.value = msg
  }
})

const cropShapes = cropDrawing.shapes
const cropActive = computed(() => cropShapes.value.some((s) => s.visible !== false && s.positions?.length >= 3))
const canExportBoundary = computed(() => {
  const sel = cropDrawing.selectedShape.value
  if (sel && sel.mode === 'keep_inside' && sel.positions?.length >= 3) return true
  return cropShapes.value.some((s) => s.mode === 'keep_inside' && s.positions?.length >= 3)
})

function loadStylesheet(href) {
  return new Promise((resolve, reject) => {
    const link = document.createElement('link')
    link.rel = 'stylesheet'
    link.href = href
    link.onload = resolve
    link.onerror = () => reject(new Error(`加载样式失败: ${href}`))
    document.head.appendChild(link)
  })
}

function loadScript(src) {
  return new Promise((resolve, reject) => {
    const script = document.createElement('script')
    script.src = src
    script.onload = resolve
    script.onerror = () => reject(new Error(`加载脚本失败: ${src}`))
    document.head.appendChild(script)
  })
}

function applyOrbitCamera() {
  if (!viewer || !window.Cesium || !orbitTarget) return
  const Cesium = window.Cesium
  const offset = new Cesium.HeadingPitchRange(orbitHeading, orbitPitch, orbitRange)
  viewer.camera.lookAt(orbitTarget, offset)
  viewer.camera.lookAtTransform(Cesium.Matrix4.IDENTITY)
}

function setOrbitMode(enabled) {
  orbitMode.value = enabled
  if (!viewer) return
  const ctrl = viewer.scene.screenSpaceCameraController
  ctrl.enableRotate = !enabled
  ctrl.enableTranslate = !enabled
  ctrl.enableZoom = !enabled
  ctrl.enableTilt = !enabled
  ctrl.enableLook = !enabled
  if (enabled) {
    const activeTs = (meshTileset && showMesh.value) ? meshTileset
      : (splatTileset && showSplat.value) ? splatTileset
      : (pcTileset && showPointCloud.value) ? pcTileset
      : null
    if (activeTs?.boundingSphere?.center) {
      orbitTarget = activeTs.boundingSphere.center.clone()
      orbitRange = Math.max(1.0, (activeTs.boundingSphere.radius || 80) * 1.8)
      orbitPitch = window.Cesium.Math.toRadians(-35)
    } else if (!orbitTarget && viewer.camera.position) {
      orbitTarget = viewer.camera.position.clone()
    }
    applyOrbitCamera()
  }
}

function onPointerDown(e) {
  if (
    !orbitMode.value ||
    cropDrawing.isDrawing.value ||
    cropDrawing.isDraggingNode.value ||
    !orbitTarget ||
    !boundCanvas
  ) {
    return
  }
  if (e.button === 0 && !e.shiftKey) {
    activeDrag = 'orbit'
  } else if (e.button === 2 || e.button === 1 || (e.button === 0 && e.shiftKey)) {
    activeDrag = 'pan'
  } else {
    return
  }
  lastPointer = { x: e.clientX, y: e.clientY }
  boundCanvas.setPointerCapture?.(e.pointerId)
}

function onPointerMove(e) {
  if (!orbitMode.value || !activeDrag || !orbitTarget || !viewer || !window.Cesium) return
  const Cesium = window.Cesium
  const dx = e.clientX - lastPointer.x
  const dy = e.clientY - lastPointer.y
  lastPointer = { x: e.clientX, y: e.clientY }

  if (activeDrag === 'orbit') {
    orbitHeading -= dx * 0.0065
    orbitPitch = Math.max(-Math.PI / 2 + 0.03, Math.min(Math.PI / 2 - 0.03, orbitPitch + dy * 0.0065))
    applyOrbitCamera()
  } else if (activeDrag === 'pan') {
    const panScale = Math.max(orbitRange * 0.0014, 0.02)
    const rightMove = Cesium.Cartesian3.multiplyByScalar(viewer.camera.rightWC, -dx * panScale, new Cesium.Cartesian3())
    const upMove = Cesium.Cartesian3.multiplyByScalar(viewer.camera.upWC, dy * panScale, new Cesium.Cartesian3())
    Cesium.Cartesian3.add(orbitTarget, rightMove, orbitTarget)
    Cesium.Cartesian3.add(orbitTarget, upMove, orbitTarget)
    applyOrbitCamera()
  }
}

function onPointerUp(e) {
  if (activeDrag && boundCanvas) {
    try { boundCanvas.releasePointerCapture?.(e.pointerId) } catch {}
  }
  activeDrag = null
}

function onWheel(e) {
  if (!orbitMode.value || !orbitTarget) return
  e.preventDefault()
  const factor = e.deltaY > 0 ? 1.15 : 1 / 1.15
  orbitRange = Math.max(0.5, Math.min(orbitRange * factor, 500000))
  applyOrbitCamera()
}

function onContextMenu(e) {
  if (orbitMode.value) e.preventDefault()
}

function bindOrbitEvents(canvas) {
  boundCanvas = canvas
  canvas.addEventListener('pointerdown', onPointerDown)
  canvas.addEventListener('pointermove', onPointerMove)
  canvas.addEventListener('pointerup', onPointerUp)
  canvas.addEventListener('pointercancel', onPointerUp)
  canvas.addEventListener('wheel', onWheel, { passive: false })
  canvas.addEventListener('contextmenu', onContextMenu)
}

function unbindOrbitEvents() {
  if (!boundCanvas) return
  boundCanvas.removeEventListener('pointerdown', onPointerDown)
  boundCanvas.removeEventListener('pointermove', onPointerMove)
  boundCanvas.removeEventListener('pointerup', onPointerUp)
  boundCanvas.removeEventListener('pointercancel', onPointerUp)
  boundCanvas.removeEventListener('wheel', onWheel)
  boundCanvas.removeEventListener('contextmenu', onContextMenu)
  boundCanvas = null
}

function focusTarget(ts, rangeMultiplier = 2.0) {
  if (!viewer || !ts || !window.Cesium) return
  const Cesium = window.Cesium
  const sphere = ts.boundingSphere
  const radius = sphere && sphere.radius > 0 ? sphere.radius : 120
  if (orbitMode.value && sphere && sphere.center) {
    orbitTarget = Cesium.Cartesian3.clone(sphere.center)
    orbitHeading = 0.0
    orbitPitch = Cesium.Math.toRadians(-30)
    orbitRange = Math.max(1.0, radius * rangeMultiplier)
    applyOrbitCamera()
    return
  }
  viewer.zoomTo(ts, new Cesium.HeadingPitchRange(0.0, Cesium.Math.toRadians(-35), radius * rangeMultiplier))
}

function syncDepthTest() {
  if (!viewer) return
  if (terrainMode.value === 'global') {
    depthTestOn.value = true
  } else {
    // 同源本地 DTM/DSM 与倾斜网格共面时关闭深度测试，避免 z-fighting
    depthTestOn.value = terrainMode.value !== 'none' && !showMesh.value
  }
  viewer.scene.globe.depthTestAgainstTerrain = depthTestOn.value
}

function toggleDepthTest() {
  if (!viewer) return
  depthTestOn.value = !depthTestOn.value
  viewer.scene.globe.depthTestAgainstTerrain = depthTestOn.value
}

function syncGlobeVisibility() {
  if (!viewer) return
  viewer.scene.globe.show = terrainMode.value !== 'none' || showOrtho.value || showSatellite.value
}

function getSavedIonToken() {
  const params = new URLSearchParams(window.location.search)
  const fromQuery = (params.get('ionToken') || '').trim()
  if (fromQuery) return fromQuery
  try {
    const saved = (window.localStorage.getItem(ION_TOKEN_STORAGE_KEY) || '').trim()
    if (saved) return saved
  } catch {}
  return (import.meta.env.VITE_CESIUM_ION_TOKEN || '').trim()
}

function toggleSatellite() {
  if (!viewer || !window.Cesium) return
  const Cesium = window.Cesium
  if (!satelliteLayer) {
    satelliteLayer = viewer.imageryLayers.addImageryProvider(
      new Cesium.UrlTemplateImageryProvider({
        url: 'https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}',
        maximumLevel: 19,
        credit: 'Esri World Imagery'
      }),
      0
    )
    satelliteLayer.show = true
    showSatellite.value = true
    syncGlobeVisibility()
    applyAllLayerClips()
    statusError.value = false
    statusText.value = '已开启卫星底图 (Esri)'
    return
  }
  showSatellite.value = !showSatellite.value
  satelliteLayer.show = showSatellite.value
  syncGlobeVisibility()
  applyAllLayerClips()
  statusError.value = false
  statusText.value = showSatellite.value ? '已开启卫星底图 (Esri)' : '已关闭卫星底图'
}

function applySplatAltOffset(meters) {
  altOffset.value = Math.round(Number(meters) * 2) / 2
  if (!splatTileset || !splatBaseTransform || !splatUpDir || !window.Cesium) return
  const Cesium = window.Cesium
  const shift = Cesium.Cartesian3.multiplyByScalar(splatUpDir, altOffset.value, new Cesium.Cartesian3())
  const m = splatBaseTransform.clone()
  m[12] += shift.x
  m[13] += shift.y
  m[14] += shift.z
  splatTileset.root.transform = m
}

async function sampleSplatTerrainOffset() {
  if (!worldTerrainProvider || !splatTileset || !splatBaseTransform || !window.Cesium) {
    snapOffset.value = null
    return
  }
  const Cesium = window.Cesium
  try {
    const pos = Cesium.Matrix4.getTranslation(splatBaseTransform, new Cesium.Cartesian3())
    const carto = Cesium.Cartographic.fromCartesian(pos)
    if (!carto) return
    const updated = await Cesium.sampleTerrainMostDetailed(worldTerrainProvider, [carto])
    const terrainH = updated[0]?.height
    if (!Number.isFinite(terrainH)) return
    const modelBaseH = Cesium.Cartographic.fromCartesian(pos).height
    snapOffset.value = Math.round((terrainH - modelBaseH) * 10) / 10
  } catch {
    snapOffset.value = null
  }
}

function snapToGlobalTerrain() {
  if (snapOffset.value === null) return
  applySplatAltOffset(snapOffset.value)
  statusError.value = false
  statusText.value = `已贴合全球地形 (${snapOffset.value >= 0 ? '+' : ''}${snapOffset.value.toFixed(1)}m)`
}

async function enableGlobalTerrainWithToken(token) {
  if (!viewer || !window.Cesium) return
  const Cesium = window.Cesium
  const clean = (token || '').trim()
  if (!clean) {
    tokenInput.value = getSavedIonToken()
    showTokenModal.value = true
    return
  }
  try {
    statusError.value = false
    statusText.value = '正在加载全球地形 (Cesium World Terrain)...'
    Cesium.Ion.defaultAccessToken = clean
    worldTerrainProvider = await Cesium.createWorldTerrainAsync({
      requestWaterMask: false,
      requestVertexNormals: true
    })
    try {
      window.localStorage.setItem(ION_TOKEN_STORAGE_KEY, clean)
    } catch {}
    viewer.terrainProvider = worldTerrainProvider
    viewer.scene.globe.material = undefined
    viewer.scene.globe.baseColor = Cesium.Color.fromCssColorString('#0d1b2e')
    viewer.scene.globe.maximumScreenSpaceError = 2
    if (!showSatellite.value && !showOrtho.value) {
      toggleSatellite()
    }
    terrainMode.value = 'global'
    syncGlobeVisibility()
    syncDepthTest()
    await sampleSplatTerrainOffset()
    applyAllLayerClips()
    statusText.value = '已叠加全球地形 (Cesium World Terrain)'
  } catch (err) {
    statusError.value = true
    statusText.value = `全球地形加载失败: ${err?.message || err}`
  }
}

async function confirmIonToken() {
  const clean = tokenInput.value.trim()
  if (!clean) return
  showTokenModal.value = false
  await enableGlobalTerrainWithToken(clean)
}

function clearSavedIonToken() {
  tokenInput.value = ''
  try {
    window.localStorage.removeItem(ION_TOKEN_STORAGE_KEY)
  } catch {}
}

// ---------- 四图层多线框裁剪核心逻辑 ----------

function pointInPoly2D(pt, poly) {
  const [px, py] = pt
  let inside = false
  for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) {
    const [xi, yi] = poly[i]
    const [xj, yj] = poly[j]
    const intersect = ((yi > py) !== (yj > py)) && (px < ((xj - xi) * (py - yi)) / (yj - yi + 1e-12) + xi)
    if (intersect) inside = !inside
  }
  return inside
}

function initCropZBounds() {
  const refTs = getActiveCropTileset()
  const r = Math.max(20, Math.min(refTs?.boundingSphere?.radius || 60, 400))
  cropZBound.value = { min: Math.round(-r * 1.4), max: Math.round(r * 1.4) }
  cropZMin.value = Math.round(-r * 1.2)
  cropZMax.value = Math.round(r * 1.2)
}

function buildClippingPolygonCollectionForShapes(keepShapes, cutShapes, Cesium, warnings, layerLabel) {
  if (keepShapes.length === 0 && cutShapes.length === 0) return undefined

  // 仅保留框：inverse = true（框外裁掉，保留所有保留框并集）
  if (keepShapes.length > 0 && cutShapes.length === 0) {
    return new Cesium.ClippingPolygonCollection({
      polygons: keepShapes.map((s) => new Cesium.ClippingPolygon({ positions: s.positions })),
      inverse: true
    })
  }

  // 仅挖洞框：inverse = false（挖掉所有挖洞框并集）
  if (keepShapes.length === 0 && cutShapes.length > 0) {
    return new Cesium.ClippingPolygonCollection({
      polygons: cutShapes.map((s) => new Cesium.ClippingPolygon({ positions: s.positions })),
      inverse: false
    })
  }

  // 混合模式（保留外框 + 挖洞内框）：利用 Cesium 1.148.1 原生 ClippingPolygon holes 精确挖洞
  const keepEntries = keepShapes.map((s) => {
    const frame = computeEnuFrame(s.positions, Cesium)
    return { shape: s, frame, holes: [] }
  })

  const unnestedNames = []
  for (const cut of cutShapes) {
    let attached = false
    for (const entry of keepEntries) {
      if (!entry.frame) continue
      const cutEnuPts = cut.positions.map((p) => {
        const local = Cesium.Matrix4.multiplyByPoint(entry.frame.fixedToEnu, p, new Cesium.Cartesian3())
        return [local.x, local.y]
      })
      if (cutEnuPts.every((pt) => pointInPoly2D(pt, entry.frame.enuPts))) {
        entry.holes.push(cut.positions)
        attached = true
        break
      }
    }
    if (!attached) {
      unnestedNames.push(cut.name)
    }
  }

  if (unnestedNames.length > 0) {
    warnings.push(
      `${layerLabel}混合「保留外框 + 挖洞内框」时，原生 ClippingPolygon 要求挖洞框完全位于保留框内；未嵌套框（${unnestedNames.join('、')}）仅在高斯泼溅中生效。`
    )
  }

  return new Cesium.ClippingPolygonCollection({
    polygons: keepEntries.map(
      (entry) =>
        new Cesium.ClippingPolygon({
          positions: entry.shape.positions,
          holes: entry.holes.length > 0 ? entry.holes : undefined
        })
    ),
    inverse: true
  })
}

function buildPointCloudClippingPlanes(activeShapes, Cesium, warnings) {
  if (!pcTileset || activeShapes.length === 0) return undefined
  const keepShapes = activeShapes.filter((s) => s.mode === 'keep_inside')
  const cutShapes = activeShapes.filter((s) => s.mode === 'cut_inside')

  if (activeShapes.length > 1) {
    const primary = keepShapes[0] || cutShapes[0]
    warnings.push(
      `点云原生 ClippingPlane 仅支持单个凸区域，当前已按「${primary.name}」近似（多线框组合在高斯泼溅与倾斜模型中完整生效）。`
    )
  }

  const primary = keepShapes[0] || cutShapes[0]
  const frame = computeEnuFrame(primary.positions, Cesium)
  if (!frame) return undefined

  let poly2D = ensureCCW2D(frame.enuPts)
  if (!isConvexPolygon2D(poly2D)) {
    poly2D = convexHull2D(poly2D)
    warnings.push(`点云仅支持凸多边形裁剪面，凹多边形「${primary.name}」已按凸包近似。`)
  }
  if (poly2D.length < 3) return undefined
  // Cesium 1.148.1 点云上限 34 个裁剪面
  const maxPlanes = 34
  if (poly2D.length > maxPlanes) {
    warnings.push(`点云裁剪面数量上限为 ${maxPlanes}，超出顶点已被截断。`)
    poly2D = poly2D.slice(0, maxPlanes)
  }

  const isKeep = primary.mode === 'keep_inside'
  const planes = []
  for (let i = 0; i < poly2D.length; i++) {
    const a = poly2D[i]
    const b = poly2D[(i + 1) % poly2D.length]
    const dx = b[0] - a[0]
    const dy = b[1] - a[1]
    const len = Math.hypot(dx, dy)
    if (len < 1e-6) continue
    // CCW 边：左法向 (-dy, dx) 指向多边形内部，右法向 (dy, -dx) 指向外部
    const nx = isKeep ? -dy / len : dy / len
    const ny = isKeep ? dx / len : -dx / len
    const distance = -(nx * a[0] + ny * a[1])
    planes.push(new Cesium.ClippingPlane(new Cesium.Cartesian3(nx, ny, 0), distance))
  }

  if (planes.length < 3) return undefined

  const originMatrix = pcTileset.clippingPlanesOriginMatrix || Cesium.Matrix4.IDENTITY
  const invOrigin = Cesium.Matrix4.inverseTransformation(originMatrix, new Cesium.Matrix4())
  const modelMatrix = Cesium.Matrix4.multiply(invOrigin, frame.enuToFixed, new Cesium.Matrix4())

  return new Cesium.ClippingPlaneCollection({
    planes,
    modelMatrix,
    unionClippingRegions: isKeep
  })
}

function updateSharedEnuBasis(activeShapes, Cesium) {
  const allPts = []
  for (const s of activeShapes) {
    for (const p of s.positions) allPts.push(p)
  }
  if (allPts.length === 0) {
    cropEnuOriginWC = null
    cropEastWC = null
    cropNorthWC = null
    cropUpWC = null
    return null
  }
  const frame = computeEnuFrame(allPts, Cesium)
  if (!frame) return null
  cropEnuOriginWC = frame.originWC
  cropEastWC = frame.eastWC
  cropNorthWC = frame.northWC
  cropUpWC = frame.upWC
  return frame
}

function syncSplatCropUniforms() {
  if (!viewer || !window.Cesium || !cropSplatShader || !cropEnuOriginWC) return
  const Cesium = window.Cesium
  const vm = viewer.camera.viewMatrix
  const originEC = Cesium.Matrix4.multiplyByPoint(vm, cropEnuOriginWC, new Cesium.Cartesian3())
  const eastEC4 = Cesium.Matrix4.multiplyByVector(vm, cropEastWC, new Cesium.Cartesian4())
  const northEC4 = Cesium.Matrix4.multiplyByVector(vm, cropNorthWC, new Cesium.Cartesian4())
  const upEC4 = Cesium.Matrix4.multiplyByVector(vm, cropUpWC, new Cesium.Cartesian4())
  cropSplatShader.setUniform('u_originEC', originEC)
  cropSplatShader.setUniform('u_eastEC', new Cesium.Cartesian3(eastEC4.x, eastEC4.y, eastEC4.z))
  cropSplatShader.setUniform('u_northEC', new Cesium.Cartesian3(northEC4.x, northEC4.y, northEC4.z))
  cropSplatShader.setUniform('u_upEC', new Cesium.Cartesian3(upEC4.x, upEC4.y, upEC4.z))
  cropSplatShader.setUniform('u_zMin', Number(cropZMin.value))
  cropSplatShader.setUniform('u_zMax', Number(cropZMax.value))
}

function buildMultiPolySplatShader(keepPolys, cutPolys, Cesium) {
  const fnBlocks = []
  const keepChecks = []
  const cutChecks = []
  let idx = 0

  const addPolyFn = (enuPts) => {
    const fnName = `amInPoly_${idx++}`
    const n = enuPts.length
    const vecDecls = enuPts.map(([e, no]) => `vec2(${e.toFixed(4)}, ${no.toFixed(4)})`).join(', ')
    fnBlocks.push(`
      bool ${fnName}(vec2 p) {
        vec2 poly[${n}] = vec2[${n}](${vecDecls});
        bool inside = false;
        int j = ${n - 1};
        for (int i = 0; i < ${n}; i++) {
          vec2 pi = poly[i];
          vec2 pj = poly[j];
          bool cond = ((pi.y > p.y) != (pj.y > p.y)) &&
            (p.x < (pj.x - pi.x) * (p.y - pi.y) / (pj.y - pi.y + 1e-6) + pi.x);
          if (cond) inside = !inside;
          j = i;
        }
        return inside;
      }
    `)
    return fnName
  }

  for (const poly of keepPolys) {
    keepChecks.push(`${addPolyFn(poly)}(p)`)
  }
  for (const poly of cutPolys) {
    cutChecks.push(`${addPolyFn(poly)}(p)`)
  }

  const baseKeepExpr = keepChecks.length > 0 ? `(${keepChecks.join(' || ')})` : 'true'
  const cutExpr = cutChecks.length > 0 ? `(${cutChecks.join(' || ')})` : 'false'

  const frag = `
    ${fnBlocks.join('\n')}
    void fragmentMain(FragmentInput fsInput, inout czm_modelMaterial material) {
      vec3 d = fsInput.attributes.positionEC - u_originEC;
      float e = dot(d, u_eastEC);
      float n = dot(d, u_northEC);
      float u = dot(d, u_upEC);
      vec2 p = vec2(e, n);
      bool baseKeep = ${baseKeepExpr};
      bool cutOut = ${cutExpr};
      bool inZ = (u >= u_zMin && u <= u_zMax);
      if (!(baseKeep && !cutOut && inZ)) {
        material.alpha = 0.0;
      }
    }
  `

  return new Cesium.CustomShader({
    mode: Cesium.CustomShaderMode.MODIFY_MATERIAL,
    fragmentShaderText: frag,
    uniforms: {
      u_originEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3() },
      u_eastEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(1, 0, 0) },
      u_northEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(0, 1, 0) },
      u_upEC: { type: Cesium.UniformType.VEC3, value: new Cesium.Cartesian3(0, 0, 1) },
      u_zMin: { type: Cesium.UniformType.FLOAT, value: Number(cropZMin.value) },
      u_zMax: { type: Cesium.UniformType.FLOAT, value: Number(cropZMax.value) }
    }
  })
}

function clearSplatShader() {
  if (cropPreRenderRemove) {
    cropPreRenderRemove()
    cropPreRenderRemove = null
  }
  cropSplatShader = null
  cropSplatSignature = ''
  if (splatTileset) {
    splatTileset.customShader = undefined
  }
}

function applyAllLayerClips() {
  if (!viewer || !window.Cesium) return
  const Cesium = window.Cesium
  const activeShapes = cropShapes.value.filter((s) => s.visible !== false && s.positions?.length >= 3)
  const keepShapes = activeShapes.filter((s) => s.mode === 'keep_inside')
  const cutShapes = activeShapes.filter((s) => s.mode === 'cut_inside')
  const warnings = []

  // 1. 倾斜模型 Cesium3DTileset：原生 ClippingPolygonCollection（支持多边形与 holes）
  if (meshTileset) {
    if (cropTargets.mesh && activeShapes.length > 0) {
      if (Cesium.ClippingPolygonCollection.isSupported(viewer.scene)) {
        meshTileset.clippingPolygons = buildClippingPolygonCollectionForShapes(
          keepShapes,
          cutShapes,
          Cesium,
          warnings,
          '倾斜模型'
        )
      } else {
        warnings.push('当前 WebGL 环境不支持倾斜模型原生 ClippingPolygon。')
      }
    } else {
      meshTileset.clippingPolygons = undefined
    }
  }

  // 2. 地形 Globe：原生 globe.clippingPolygons
  if (viewer.scene?.globe) {
    if (cropTargets.terrain && activeShapes.length > 0 && viewer.scene.globe.show) {
      if (Cesium.ClippingPolygonCollection.isSupported(viewer.scene)) {
        viewer.scene.globe.clippingPolygons = buildClippingPolygonCollectionForShapes(
          keepShapes,
          cutShapes,
          Cesium,
          warnings,
          '地形'
        )
      }
    } else {
      viewer.scene.globe.clippingPolygons = undefined
    }
  }

  // 3. 点云 PointCloud：原生 ClippingPlaneCollection（仅支持单个凸包区域）
  if (pcTileset) {
    if (cropTargets.pointCloud && activeShapes.length > 0) {
      pcTileset.clippingPlanes = buildPointCloudClippingPlanes(activeShapes, Cesium, warnings)
    } else {
      pcTileset.clippingPlanes = undefined
    }
  }

  // 4. 高斯泼溅 GaussianSplatPrimitive：CustomShader 眼坐标高精度 + 多线框组合 + 高度上下限
  if (splatTileset) {
    if (cropTargets.splat && activeShapes.length > 0) {
      const frame = updateSharedEnuBasis(activeShapes, Cesium)
      if (frame) {
        const toEnuPts = (s) =>
          s.positions.map((p) => {
            const local = Cesium.Matrix4.multiplyByPoint(frame.fixedToEnu, p, new Cesium.Cartesian3())
            return [local.x, local.y]
          })
        const keepEnu = keepShapes.map(toEnuPts)
        const cutEnu = cutShapes.map(toEnuPts)
        const sig = JSON.stringify({
          o: [frame.originWC.x.toFixed(2), frame.originWC.y.toFixed(2), frame.originWC.z.toFixed(2)],
          k: keepEnu.map((p) => p.map(([x, y]) => [x.toFixed(3), y.toFixed(3)])),
          c: cutEnu.map((p) => p.map(([x, y]) => [x.toFixed(3), y.toFixed(3)]))
        })
        if (sig !== cropSplatSignature || !cropSplatShader) {
          cropSplatSignature = sig
          cropSplatShader = buildMultiPolySplatShader(keepEnu, cutEnu, Cesium)
          splatTileset.customShader = cropSplatShader
        }
        syncSplatCropUniforms()
        if (!cropPreRenderRemove) {
          cropPreRenderRemove = viewer.scene.preRender.addEventListener(() => {
            syncSplatCropUniforms()
          })
        }
      }
    } else {
      clearSplatShader()
    }
  } else {
    updateSharedEnuBasis(activeShapes, Cesium)
  }

  // 去重警告信息
  cropWarnings.value = [...new Set(warnings)]
  viewer.scene.requestRender()
}

function updateCropHeights() {
  if (cropZMin.value > cropZMax.value) {
    const tmp = cropZMin.value
    cropZMin.value = cropZMax.value
    cropZMax.value = tmp
  }
  syncSplatCropUniforms()
  viewer?.scene?.requestRender()
}

function toggleCropPanel() {
  showCropPanel.value = !showCropPanel.value
  if (!showCropPanel.value) {
    cropDrawing.stopDrawing(true)
  }
}

function startRenameShape(shape) {
  editingShapeId.value = shape.id
  editingShapeName.value = shape.name
}

function commitRenameShape(shape) {
  if (editingShapeId.value === shape.id) {
    cropDrawing.renameShape(shape.id, editingShapeName.value)
  }
  editingShapeId.value = null
  editingShapeName.value = ''
}

function buildClipPayload() {
  const Cesium = window.Cesium
  const originC = cropEnuOriginWC && Cesium ? Cesium.Cartographic.fromCartesian(cropEnuOriginWC) : null
  return {
    version: 2,
    uuid: meta.value?.uuid || '',
    updatedAt: new Date().toISOString(),
    targets: {
      mesh: Boolean(cropTargets.mesh),
      pointCloud: Boolean(cropTargets.pointCloud),
      splat: Boolean(cropTargets.splat),
      terrain: Boolean(cropTargets.terrain)
    },
    zRangeRelativeToOrigin: [Number(cropZMin.value), Number(cropZMax.value)],
    originLonLatHeight: originC
      ? [
          Number(Cesium.Math.toDegrees(originC.longitude).toFixed(8)),
          Number(Cesium.Math.toDegrees(originC.latitude).toFixed(8)),
          Number((originC.height || 0).toFixed(3))
        ]
      : null,
    shapes: cropDrawing.getShapesData()
  }
}

async function loadClipFromServer() {
  const uuid = meta.value?.uuid || ''
  if (!uuid) return
  try {
    const res = await fetch(`./api/clip?uuid=${encodeURIComponent(uuid)}`)
    const data = await res.json().catch(() => ({}))
    if (!res.ok) {
      throw new Error(data?.error || `HTTP ${res.status}`)
    }
    if (!data?.exists || !data?.clip) {
      cropSavedExists.value = false
      return
    }
    const clip = data.clip
    cropSavedExists.value = true
    if (clip.targets && typeof clip.targets === 'object') {
      cropTargets.mesh = clip.targets.mesh !== false
      cropTargets.pointCloud = clip.targets.pointCloud !== false
      cropTargets.splat = clip.targets.splat !== false
      cropTargets.terrain = clip.targets.terrain !== false
    }
    if (Array.isArray(clip.zRangeRelativeToOrigin) && clip.zRangeRelativeToOrigin.length === 2) {
      const z0 = Number(clip.zRangeRelativeToOrigin[0])
      const z1 = Number(clip.zRangeRelativeToOrigin[1])
      if (Number.isFinite(z0) && Number.isFinite(z1)) {
        cropZMin.value = Math.min(z0, z1)
        cropZMax.value = Math.max(z0, z1)
        cropZBound.value = {
          min: Math.min(cropZBound.value.min, Math.floor(cropZMin.value - 10)),
          max: Math.max(cropZBound.value.max, Math.ceil(cropZMax.value + 10))
        }
      }
    }
    if (Array.isArray(clip.shapes) && clip.shapes.length > 0) {
      cropDrawing.loadShapesData(clip.shapes)
      applyAllLayerClips()
      statusError.value = false
      statusText.value = `已自动恢复保存的裁剪线框（${clip.shapes.length} 个）`
    }
  } catch (err) {
    statusError.value = true
    statusText.value = `读取裁剪配置失败: ${err?.message || err}`
  }
}

async function saveClipToServer() {
  const uuid = meta.value?.uuid || ''
  if (!uuid || cropShapes.value.length === 0) return
  cropSaving.value = true
  try {
    const payload = buildClipPayload()
    const res = await fetch(`./api/clip?uuid=${encodeURIComponent(uuid)}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) {
      throw new Error(data?.error || `HTTP ${res.status}`)
    }
    cropSavedExists.value = true
    statusError.value = false
    statusText.value = `已保存裁剪配置（${cropShapes.value.length} 个线框 · ${data.bytes || 0} B）`
  } catch (err) {
    statusError.value = true
    statusText.value = `保存裁剪配置失败: ${err?.message || err}`
  } finally {
    cropSaving.value = false
  }
}

async function clearAndDeleteClip() {
  const uuid = meta.value?.uuid || ''
  cropDrawing.clearAllShapes(false)
  clearSplatShader()
  if (meshTileset) meshTileset.clippingPolygons = undefined
  if (pcTileset) pcTileset.clippingPlanes = undefined
  if (viewer?.scene?.globe) viewer.scene.globe.clippingPolygons = undefined
  cropWarnings.value = []
  initCropZBounds()

  if (!uuid) {
    statusError.value = false
    statusText.value = '已清除所有裁剪线框并还原模型'
    return
  }

  cropSaving.value = true
  try {
    const res = await fetch(`./api/clip?uuid=${encodeURIComponent(uuid)}`, {
      method: 'DELETE'
    })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) {
      throw new Error(data?.error || `HTTP ${res.status}`)
    }
    cropSavedExists.value = false
    statusError.value = false
    statusText.value = data.deleted ? '已清除裁剪并删除已保存的 clip.json，模型已还原' : '已清除裁剪线框并还原模型'
  } catch (err) {
    statusError.value = true
    statusText.value = `删除服务端裁剪配置失败: ${err?.message || err}`
  } finally {
    cropSaving.value = false
  }
}

function downloadJsonFile(obj, filename) {
  const blob = new Blob([JSON.stringify(obj, null, 2)], { type: 'application/json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = filename
  a.click()
  URL.revokeObjectURL(url)
}

function exportCropJson() {
  if (cropShapes.value.length === 0) return
  const payload = buildClipPayload()
  downloadJsonFile(payload, `clip-${(meta.value?.uuid || 'scene').slice(0, 8)}.json`)
  statusError.value = false
  statusText.value = '已导出 clip.json'
}

function exportBoundaryGeoJSON() {
  const Cesium = window.Cesium
  if (!Cesium) return
  const sel = cropDrawing.selectedShape.value
  const targetShape =
    sel && sel.mode === 'keep_inside' && sel.positions?.length >= 3
      ? sel
      : cropShapes.value.find((s) => s.mode === 'keep_inside' && s.positions?.length >= 3)
  if (!targetShape) {
    statusError.value = true
    statusText.value = '请先绘制或选中一个「保留框内」外框，再导出 boundary GeoJSON'
    return
  }
  try {
    const geojson = buildBoundaryGeoJSON(targetShape, Cesium)
    downloadJsonFile(geojson, `boundary-${(meta.value?.uuid || 'task').slice(0, 8)}.geojson`)
    statusError.value = false
    statusText.value = `已导出「${targetShape.name}」为 boundary GeoJSON（可供新建任务重跑建模）`
  } catch (err) {
    statusError.value = true
    statusText.value = err?.message || String(err)
  }
}

function onKeyDown(e) {
  const tag = e.target?.tagName?.toLowerCase()
  if (tag === 'input' || tag === 'textarea') return

  if (e.key === 'Escape' && cropDrawing.isDrawing.value) {
    cropDrawing.stopDrawing(true)
    statusError.value = false
    statusText.value = '已取消绘制'
    return
  }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'z' && showCropPanel.value) {
    if (cropDrawing.undo()) {
      e.preventDefault()
    }
    return
  }
  if (e.key === 'Backspace' && cropDrawing.isDrawing.value) {
    if (cropDrawing.undo()) {
      e.preventDefault()
    }
    return
  }
  if ((e.key === 'Delete' || e.key === 'Backspace') && !cropDrawing.isDrawing.value && cropDrawing.selectedNodeIndex.value !== null) {
    if (cropDrawing.removeSelectedNode()) {
      e.preventDefault()
    }
  }
}

function toggleMesh() {
  if (!meshTileset) return
  showMesh.value = !showMesh.value
  meshTileset.show = showMesh.value
  syncDepthTest()
}

function togglePointCloud() {
  if (!pcTileset) return
  showPointCloud.value = !showPointCloud.value
  pcTileset.show = showPointCloud.value
}

function toggleSplat() {
  if (!splatTileset) return
  showSplat.value = !showSplat.value
  splatTileset.show = showSplat.value
  if (showSplat.value && !showMesh.value && !showPointCloud.value) {
    focusTarget(splatTileset, 1.1)
  }
}

async function fetchExtentBounds(extentUrl) {
  if (!extentUrl) return null
  try {
    const res = await fetch(extentUrl)
    if (!res.ok) return null
    const ext = await res.json()
    const b = Array.isArray(ext?.rawBounds) ? ext.rawBounds : Array.isArray(ext?.bounds) ? ext.bounds : null
    if (b && b.length === 4 && b.every(Number.isFinite)) return b
  } catch {
    return null
  }
  return null
}

function ensureOrthoLayer(bounds) {
  if (!viewer || !window.Cesium || !meta.value?.hasOrthoTiles) return null
  const Cesium = window.Cesium
  if (orthoLayer) {
    viewer.imageryLayers.remove(orthoLayer, false)
    orthoLayer = null
  }
  const opts = {
    url: meta.value.orthoTilesUrl,
    tilingScheme: new Cesium.WebMercatorTilingScheme(),
    minimumLevel: Number.isFinite(meta.value.orthoMinZoom) ? meta.value.orthoMinZoom : 5,
    maximumLevel: Number.isFinite(meta.value.orthoMaxZoom) ? meta.value.orthoMaxZoom : 22
  }
  if (bounds) {
    opts.rectangle = Cesium.Rectangle.fromDegrees(bounds[0], bounds[1], bounds[2], bounds[3])
  }
  orthoLayer = viewer.imageryLayers.addImageryProvider(new Cesium.UrlTemplateImageryProvider(opts))
  orthoLayer.show = true
  showOrtho.value = true
  return orthoLayer
}

function toggleOrtho() {
  if (!viewer || !window.Cesium || !meta.value?.hasOrthoTiles) return
  if (!orthoLayer) {
    ensureOrthoLayer(terrainBounds)
    syncGlobeVisibility()
    applyAllLayerClips()
    statusError.value = false
    statusText.value = '已开启正射影像 (DOM)'
    return
  }
  showOrtho.value = !showOrtho.value
  orthoLayer.show = showOrtho.value
  syncGlobeVisibility()
  applyAllLayerClips()
}

function focusActive() {
  if (meshTileset && showMesh.value) focusTarget(meshTileset)
  else if (splatTileset && showSplat.value) focusTarget(splatTileset, 1.1)
  else if (pcTileset && showPointCloud.value) focusTarget(pcTileset)
  else if (terrainBounds && window.Cesium) {
    const Cesium = window.Cesium
    viewer.camera.flyTo({
      destination: Cesium.Rectangle.fromDegrees(terrainBounds[0], terrainBounds[1], terrainBounds[2], terrainBounds[3]),
      duration: 0.6
    })
  }
}

function cycleSse() {
  sseIndex.value = (sseIndex.value + 1) % sseOptions.length
  if (meshTileset) {
    meshTileset.maximumScreenSpaceError = sseOptions[sseIndex.value].value
  }
  if (splatTileset) {
    splatTileset.maximumScreenSpaceError = sseOptions[sseIndex.value].value
  }
}

async function setTerrainMode(mode) {
  if (!viewer || !window.Cesium || !meta.value) return
  const Cesium = window.Cesium
  if (mode === terrainMode.value) mode = 'none'
  try {
    if (mode === 'none') {
      viewer.terrainProvider = new Cesium.EllipsoidTerrainProvider()
      viewer.scene.globe.material = undefined
      terrainMode.value = 'none'
      syncGlobeVisibility()
      syncDepthTest()
      applyAllLayerClips()
      statusError.value = false
      statusText.value = (showOrtho.value || showSatellite.value) ? '已关闭地形（保留底图）' : '已关闭地形叠加'
      return
    }
    if (mode === 'global') {
      await enableGlobalTerrainWithToken(getSavedIonToken())
      return
    }
    const url = mode === 'dtm' ? meta.value.terrainDtmUrl : meta.value.terrainDsmUrl
    const extentUrl = mode === 'dtm' ? meta.value.terrainDtmExtentUrl : meta.value.terrainDsmExtentUrl
    statusError.value = false
    statusText.value = `加载本地地形 (${mode.toUpperCase()})...`
    const [provider, bounds] = await Promise.all([
      Cesium.CesiumTerrainProvider.fromUrl(url, { requestVertexNormals: false }),
      fetchExtentBounds(extentUrl)
    ])
    terrainBounds = bounds
    viewer.terrainProvider = provider
    viewer.scene.globe.baseColor = Cesium.Color.fromCssColorString('#1e222a')
    if (meta.value.hasOrthoTiles) {
      viewer.scene.globe.material = undefined
      ensureOrthoLayer(bounds)
    } else if (!showSatellite.value) {
      viewer.scene.globe.material = Cesium.Material.fromType('ElevationRamp')
    } else {
      viewer.scene.globe.material = undefined
    }
    terrainMode.value = mode
    syncGlobeVisibility()
    syncDepthTest()
    applyAllLayerClips()
    statusText.value = meta.value.hasOrthoTiles
      ? `已叠加本地地形 (${mode.toUpperCase()}) + 正射 DOM`
      : `已叠加本地地形 (${mode.toUpperCase()})`
  } catch (err) {
    statusError.value = true
    statusText.value = `地形加载失败: ${err?.message || err}`
  }
}

onMounted(async () => {
  try {
    const params = new URLSearchParams(window.location.search)
    const uuid = params.get('uuid') || ''
    const res = await fetch(`./api/meta?uuid=${encodeURIComponent(uuid)}`)
    if (!res.ok) {
      throw new Error(`获取任务元数据失败 (HTTP ${res.status})`)
    }
    meta.value = await res.json()

    if (!meta.value.cesiumReady) {
      throw new Error('未检测到离线 CesiumJS 资源，请先执行 frontend 构建')
    }
    if (!meta.value.hasModel && !meta.value.hasPointCloud && !meta.value.hasSplat) {
      throw new Error('该任务尚未生成 3D Tiles 或高斯泼溅产物')
    }

    window.CESIUM_BASE_URL = meta.value.cesiumBaseUrl
    await Promise.all([
      loadStylesheet(`${meta.value.cesiumBaseUrl}Widgets/widgets.css`),
      loadScript(`${meta.value.cesiumBaseUrl}Cesium.js`)
    ])

    const Cesium = window.Cesium
    Cesium.RequestScheduler.maximumRequestsPerServer = 18
    Cesium.Ion.defaultAccessToken = ''

    viewer = new Cesium.Viewer(containerRef.value, {
      baseLayer: false,
      baseLayerPicker: false,
      geocoder: false,
      homeButton: false,
      sceneModePicker: false,
      navigationHelpButton: false,
      timeline: false,
      animation: false,
      fullscreenButton: false,
      infoBox: false,
      selectionIndicator: false,
      useBrowserRecommendedResolution: false,
      msaaSamples: 4
    })
    // 按屏幕 DPR 提升清晰度并限制上限，配合 msaaSamples=4 关闭 FXAA 避免糊化细线与文字
    viewer.resolutionScale = Math.min(2.0, window.devicePixelRatio || 1.0)
    viewer.scene.postProcessStages.fxaa.enabled = false
    viewer.scene.globe.show = false
    if (viewer.scene.skyBox) viewer.scene.skyBox.show = false
    if (viewer.scene.sun) viewer.scene.sun.show = false
    if (viewer.scene.moon) viewer.scene.moon.show = false
    viewer.scene.backgroundColor = Cesium.Color.fromCssColorString('#14161b')
    viewer.scene.screenSpaceCameraController.minimumZoomDistance = 1
    viewer.scene.light = new Cesium.DirectionalLight({
      direction: new Cesium.Cartesian3(0.35, 0.35, -0.87),
      intensity: 1.6
    })
    viewer.screenSpaceEventHandler.removeInputAction(Cesium.ScreenSpaceEventType.LEFT_DOUBLE_CLICK)
    window.addEventListener('keydown', onKeyDown)
    bindOrbitEvents(viewer.canvas)
    setOrbitMode(false)

    if (meta.value.hasModel) {
      statusText.value = '加载倾斜模型...'
      meshTileset = await Cesium.Cesium3DTileset.fromUrl(meta.value.modelUrl, {
        cacheBytes: 1024 * 1024 * 1024,
        maximumCacheOverflowBytes: 512 * 1024 * 1024,
        maximumScreenSpaceError: sseOptions[sseIndex.value].value,
        skipLevelOfDetail: true,
        baseScreenSpaceError: 1024,
        skipScreenSpaceErrorFactor: 16,
        skipLevels: 1,
        cullWithChildrenBounds: false,
        cullRequestsWhileMoving: true,
        cullRequestsWhileMovingMultiplier: 60.0
      })
      viewer.scene.primitives.add(meshTileset)
      showMesh.value = true
      focusTarget(meshTileset)
    } else {
      showMesh.value = false
    }

    if (meta.value.hasPointCloud) {
      pcTileset = await Cesium.Cesium3DTileset.fromUrl(meta.value.pointCloudUrl, {
        cacheBytes: 512 * 1024 * 1024,
        maximumScreenSpaceError: 12,
        cullWithChildrenBounds: false
      })
      pcTileset.pointCloudShading = new Cesium.PointCloudShading({
        attenuation: true,
        geometricErrorScale: 1.0
      })
      showPointCloud.value = !meta.value.hasModel && !meta.value.hasSplat
      pcTileset.show = showPointCloud.value
      viewer.scene.primitives.add(pcTileset)
      if (!meta.value.hasModel && !meta.value.hasSplat) focusTarget(pcTileset)
    }

    if (meta.value.hasSplat) {
      statusText.value = meta.value.hasModel ? '加载高斯泼溅图层...' : '加载高斯泼溅...'
      splatTileset = await Cesium.Cesium3DTileset.fromUrl(meta.value.splatUrl, {
        cacheBytes: 1024 * 1024 * 1024,
        maximumCacheOverflowBytes: 512 * 1024 * 1024,
        maximumScreenSpaceError: sseOptions[sseIndex.value].value,
        skipLevelOfDetail: true,
        baseScreenSpaceError: 1024,
        skipScreenSpaceErrorFactor: 16,
        skipLevels: 1,
        cullWithChildrenBounds: false,
        cullRequestsWhileMoving: true,
        cullRequestsWhileMovingMultiplier: 60.0
      })
      showSplat.value = !meta.value.hasModel
      splatTileset.show = showSplat.value
      viewer.scene.primitives.add(splatTileset)
      splatBaseTransform = splatTileset.root.transform.clone()
      const basePos = Cesium.Matrix4.getTranslation(splatBaseTransform, new Cesium.Cartesian3())
      splatUpDir = Cesium.Cartesian3.normalize(basePos, new Cesium.Cartesian3())
      if (!meta.value.hasModel) {
        focusTarget(splatTileset, 1.1)
      }
    }

    initCropZBounds()
    const isRawPreview = new URLSearchParams(window.location.search).get('raw') === '1'
    if (isRawPreview) {
      statusText.value = '真裁剪副本预览（未叠加 clip.json，显示真实物理文件）'
    } else {
      statusText.value = meta.value.hasSplat && !meta.value.hasModel
        ? '已就绪 (SPZ 高斯离线渲染)'
        : '已就绪 (KTX2 离线渲染)'
      // 启动自动恢复已持久化的 clip.json
      if (meta.value.hasClip) {
        await loadClipFromServer()
      }
    }
  } catch (err) {
    statusError.value = true
    statusText.value = err?.message || String(err)
  } finally {
    loading.value = false
  }
})

onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeyDown)
  cropDrawing.dispose()
  clearSplatShader()
  unbindOrbitEvents()
  if (viewer && !viewer.isDestroyed()) {
    viewer.destroy()
  }
})
</script>

<template>
  <n-config-provider :theme="darkTheme" :theme-overrides="themeOverrides" :locale="zhCN">
    <div class="viewer-page">
      <div ref="containerRef" class="cesium-box"></div>

      <div class="viewer-hud">
        <div class="hud-brand">
          <n-icon size="16" color="#0a84ff"><CubeOutline /></n-icon>
          <span class="hud-title">AeroMesh 三维预览</span>
          <span v-if="meta?.uuid" class="hud-uuid">{{ meta.uuid.slice(0, 8) }}</span>
        </div>

        <div class="hud-controls">
          <button type="button" class="hud-btn" :class="{ active: showMesh }" :disabled="!meta?.hasModel" @click="toggleMesh">
            倾斜模型
          </button>
          <button type="button" class="hud-btn" :class="{ active: showPointCloud }" :disabled="!meta?.hasPointCloud" @click="togglePointCloud">
            点云
          </button>
          <button
            v-if="meta?.hasSplat"
            type="button"
            class="hud-btn"
            :class="{ active: showSplat }"
            @click="toggleSplat"
          >
            高斯泼溅
          </button>
          <button
            v-if="meta?.hasOrthoTiles"
            type="button"
            class="hud-btn"
            :class="{ active: showOrtho }"
            @click="toggleOrtho"
          >
            正射 DOM
          </button>
          <button
            v-if="meta?.hasTerrainDtm"
            type="button"
            class="hud-btn"
            :class="{ active: terrainMode === 'dtm' }"
            @click="setTerrainMode('dtm')"
          >
            地形 DTM
          </button>
          <button
            v-if="meta?.hasTerrainDsm"
            type="button"
            class="hud-btn"
            :class="{ active: terrainMode === 'dsm' }"
            @click="setTerrainMode('dsm')"
          >
            地形 DSM
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: showSatellite }"
            @click="toggleSatellite"
          >
            卫星底图
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: terrainMode === 'global' }"
            @click="setTerrainMode('global')"
          >
            全球地形
          </button>
          <button
            v-if="terrainMode === 'global' && showSplat && snapOffset !== null"
            type="button"
            class="hud-btn"
            @click="snapToGlobalTerrain"
          >
            贴合地形 ({{ snapOffset >= 0 ? '+' : '' }}{{ snapOffset.toFixed(1) }}m)
          </button>
          <button
            v-if="terrainMode === 'global'"
            type="button"
            class="hud-btn"
            :class="{ active: depthTestOn }"
            @click="toggleDepthTest"
          >
            深度遮挡
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: showCropPanel || cropActive }"
            :disabled="!meta?.hasModel && !meta?.hasPointCloud && !meta?.hasSplat"
            @click="toggleCropPanel"
          >
            多框裁剪{{ cropShapes.length > 0 ? ` (${cropShapes.length})` : '' }}
          </button>
          <button type="button" class="hud-btn" :disabled="!meta?.hasModel && !meta?.hasPointCloud && !meta?.hasSplat" @click="focusActive">
            <n-icon size="13"><LocateOutline /></n-icon>
            <span>聚焦</span>
          </button>
          <button type="button" class="hud-btn" :disabled="!meta?.hasModel && !meta?.hasSplat" @click="cycleSse">
            精度: {{ sseOptions[sseIndex].label }}
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: orbitMode }"
            @click="setOrbitMode(!orbitMode)"
          >
            {{ orbitMode ? '轨道旋转' : '地图漫游' }}
          </button>
        </div>

        <span class="hud-status" :class="{ err: statusError }">{{ statusText }}</span>
      </div>

      <div v-if="showCropPanel" class="crop-panel">
        <div class="crop-banner">
          视觉裁剪，源文件未改动；裁切面看到模型内部空心属正常现象
        </div>

        <!-- 绘制模式与工具栏 -->
        <div class="crop-row">
          <span class="crop-label">新建:</span>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: cropDrawing.nextDrawMode.value === 'keep_inside' }"
            @click="cropDrawing.nextDrawMode.value = 'keep_inside'"
          >
            保留框内
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: cropDrawing.nextDrawMode.value === 'cut_inside' }"
            @click="cropDrawing.nextDrawMode.value = 'cut_inside'"
          >
            挖掉框内
          </button>
          <span class="crop-divider"></span>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: cropDrawing.drawMode.value === 'rectangle' }"
            @click="cropDrawing.startDrawing('rectangle', cropDrawing.nextDrawMode.value)"
          >
            画矩形
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: cropDrawing.drawMode.value === 'polygon' }"
            @click="cropDrawing.startDrawing('polygon', cropDrawing.nextDrawMode.value)"
          >
            画多边形
          </button>
          <button
            v-if="cropDrawing.isDrawing.value"
            type="button"
            class="hud-btn active"
            @click="cropDrawing.finishDrawing()"
          >
            完成 ({{ cropDrawing.previewVertexCount.value }})
          </button>
        </div>

        <!-- 顶点编辑与撤销 -->
        <div class="crop-row">
          <button type="button" class="hud-btn" :disabled="!cropDrawing.canUndo.value" @click="cropDrawing.undo()">
            撤销
          </button>
          <button
            type="button"
            class="hud-btn"
            :disabled="cropDrawing.selectedNodeIndex.value === null"
            @click="cropDrawing.removeSelectedNode()"
          >
            删除选中顶点
          </button>
          <button
            type="button"
            class="hud-btn"
            :class="{ active: cropDrawing.showSegmentLabels.value }"
            @click="cropDrawing.toggleSegmentLabels()"
          >
            边长标注
          </button>
          <span v-if="cropDrawing.selectedShape.value" class="crop-meta">
            已选「{{ cropDrawing.selectedShape.value.name }}」· {{ cropDrawing.selectedShape.value.positions.length }} 点
          </span>
        </div>

        <!-- 4 类图层独立裁剪开关 -->
        <div class="crop-row crop-layers">
          <span class="crop-label">生效图层:</span>
          <label class="crop-check">
            <input v-model="cropTargets.mesh" type="checkbox" :disabled="!meta?.hasModel" @change="applyAllLayerClips" />
            <span>倾斜模型</span>
          </label>
          <label class="crop-check">
            <input v-model="cropTargets.pointCloud" type="checkbox" :disabled="!meta?.hasPointCloud" @change="applyAllLayerClips" />
            <span>点云</span>
          </label>
          <label class="crop-check">
            <input v-model="cropTargets.splat" type="checkbox" :disabled="!meta?.hasSplat" @change="applyAllLayerClips" />
            <span>高斯泼溅</span>
          </label>
          <label class="crop-check">
            <input v-model="cropTargets.terrain" type="checkbox" @change="applyAllLayerClips" />
            <span>地形</span>
          </label>
        </div>

        <!-- 高斯泼溅高度上下限 -->
        <div v-if="meta?.hasSplat && cropTargets.splat && cropActive" class="crop-row crop-sliders">
          <span class="crop-label">高斯高度:</span>
          <label>
            <span>底 {{ cropZMin }}m</span>
            <input v-model.number="cropZMin" type="range" :min="cropZBound.min" :max="cropZBound.max" step="0.5" @input="updateCropHeights" />
          </label>
          <label>
            <span>顶 {{ cropZMax }}m</span>
            <input v-model.number="cropZMax" type="range" :min="cropZBound.min" :max="cropZBound.max" step="0.5" @input="updateCropHeights" />
          </label>
        </div>

        <!-- 裁剪线框列表 -->
        <div class="crop-list">
          <div v-if="cropShapes.length === 0" class="crop-empty">
            暂无线框。建议先画 1 个「保留框内」外框，再叠加多个「挖掉框内」内框去除飘浮杂物。
          </div>
          <div
            v-for="shape in cropShapes"
            :key="shape.id"
            class="crop-item"
            :class="{ selected: cropDrawing.selectedShapeId.value === shape.id, hidden: shape.visible === false }"
            @click="cropDrawing.selectShape(shape.id)"
          >
            <button
              type="button"
              class="mini-btn"
              :title="shape.visible === false ? '显示线框' : '隐藏线框'"
              @click.stop="cropDrawing.setShapeVisible(shape.id, shape.visible === false)"
            >
              {{ shape.visible === false ? '隐' : '显' }}
            </button>
            <button
              type="button"
              class="mode-tag"
              :class="shape.mode"
              title="点击切换保留/挖洞"
              @click.stop="cropDrawing.setShapeMode(shape.id, shape.mode === 'keep_inside' ? 'cut_inside' : 'keep_inside')"
            >
              {{ shape.mode === 'keep_inside' ? '保留' : '挖洞' }}
            </button>
            <div class="crop-item-info">
              <input
                v-if="editingShapeId === shape.id"
                v-model="editingShapeName"
                type="text"
                class="rename-input"
                @click.stop
                @keyup.enter="commitRenameShape(shape)"
                @blur="commitRenameShape(shape)"
              />
              <span v-else class="crop-item-name" title="双击重命名" @dblclick.stop="startRenameShape(shape)">
                {{ shape.name }}
              </span>
              <span class="crop-item-sub">
                {{ shape.kind === 'rectangle' ? '矩形' : `${shape.positions.length}点` }} · {{ formatAreaWithMu(shape.areaSqM) }}
              </span>
            </div>
            <button type="button" class="mini-btn" title="重命名" @click.stop="startRenameShape(shape)">
              改
            </button>
            <button type="button" class="mini-btn danger" title="删除线框" @click.stop="cropDrawing.deleteShape(shape.id)">
              删
            </button>
          </div>
        </div>

        <!-- 能力限制与近似提示 -->
        <div v-if="cropWarnings.length > 0" class="crop-warnings">
          <div v-for="(w, i) in cropWarnings" :key="i" class="crop-warn-item">⚠ {{ w }}</div>
        </div>

        <!-- 持久化与导出 -->
        <div class="crop-row crop-actions">
          <button
            type="button"
            class="hud-btn active"
            :disabled="cropShapes.length === 0 || cropSaving"
            @click="saveClipToServer"
          >
            {{ cropSaving ? '处理中...' : (cropSavedExists ? '覆盖保存' : '保存裁剪') }}
          </button>
          <button
            type="button"
            class="hud-btn"
            :disabled="!canExportBoundary"
            title="将选中（或首个）保留外框规范导出为 CRS84 单 Polygon GeoJSON，供新建任务重跑建模"
            @click="exportBoundaryGeoJSON"
          >
            导出 boundary GeoJSON
          </button>
          <button
            type="button"
            class="hud-btn"
            :disabled="cropShapes.length === 0"
            @click="exportCropJson"
          >
            导出 clip.json
          </button>
          <button
            type="button"
            class="hud-btn danger-btn"
            :disabled="(cropShapes.length === 0 && !cropSavedExists) || cropSaving"
            @click="clearAndDeleteClip"
          >
            一键清除还原
          </button>
        </div>

        <div class="crop-note">
          拖拽角点可直接微调位置，拖边中点可插点；闭合线框不填充灰面，挖洞彻底通透。快捷键：Ctrl+Z 撤销、Delete 删选中顶点、Esc 取消绘制。
        </div>
      </div>

      <div v-if="showSplat" class="splat-disclaimer">
        高斯泼溅仅供可视化展示 · 不可量测、非测绘成果
      </div>

      <div class="viewer-hint">
        {{ cropDrawing.isDrawing.value ? (cropDrawing.drawMode.value === 'rectangle' ? '画矩形：左键定对角点 · 右键/Esc 取消' : '画多边形：左键加点 · 右键/双击闭合 · Backspace 撤点 · Esc 取消') : (orbitMode ? '左键围绕旋转 · 滚轮缩放 · 右键 / Shift+左键平移' : '地图漫游：左键拖动 · 滚轮缩放 · 中键 / Ctrl+左键旋转') }}（127.0.0.1 本地回环）
      </div>

      <n-modal v-model:show="showTokenModal" preset="card" title="配置 Cesium Ion Token（全球地形）" style="width: 440px">
        <div style="font-size: 12px; color: #98989d; margin-bottom: 10px; line-height: 1.5">
          全球地形（Cesium World Terrain）需要你自己的 Cesium Ion Access Token。Token 仅保存在本机浏览器 localStorage，不会写入仓库或上传服务器。
        </div>
        <n-input v-model:value="tokenInput" type="password" show-password-on="click" placeholder="粘贴 Cesium Ion Token..." @keyup.enter="confirmIonToken" />
        <div style="display: flex; justify-content: flex-end; gap: 8px; margin-top: 14px">
          <n-button size="small" quaternary @click="clearSavedIonToken">清空已存</n-button>
          <n-button size="small" @click="showTokenModal = false">取消</n-button>
          <n-button size="small" type="primary" :disabled="!tokenInput.trim()" @click="confirmIonToken">保存并加载</n-button>
        </div>
      </n-modal>
    </div>
  </n-config-provider>
</template>

<style scoped>
.viewer-page {
  position: relative;
  width: 100vw;
  height: 100vh;
  overflow: hidden;
  background: #14161b;
  font-family: var(--am-font-sans, sans-serif);
}

.cesium-box {
  width: 100%;
  height: 100%;
}

.viewer-page :deep(.cesium-widget-credits) {
  display: none !important;
}

.viewer-hud {
  position: fixed;
  top: 14px;
  left: 14px;
  z-index: 20;
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 10px;
  padding: 7px 12px;
  border-radius: 10px;
  background: rgba(28, 28, 30, 0.86);
  backdrop-filter: blur(12px);
  border: 1px solid rgba(255, 255, 255, 0.12);
  color: #f5f5f7;
  font-size: 12px;
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.35);
}

.hud-brand,
.hud-controls {
  display: flex;
  align-items: center;
  gap: 6px;
}

.hud-title {
  font-weight: 600;
}

.hud-uuid {
  font-family: Consolas, monospace;
  font-size: 11px;
  color: #98989d;
}

.hud-btn {
  height: 25px;
  padding: 0 10px;
  border-radius: 6px;
  border: 1px solid rgba(255, 255, 255, 0.12);
  background: rgba(255, 255, 255, 0.08);
  color: #f5f5f7;
  font-size: 11.5px;
  font-family: inherit;
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
}

.hud-btn:hover:not(:disabled) {
  background: rgba(255, 255, 255, 0.16);
}

.hud-btn.active {
  background: #0a84ff;
  border-color: transparent;
  color: #ffffff;
}

.hud-btn.danger-btn:not(:disabled) {
  color: #ff6961;
  border-color: rgba(255, 69, 58, 0.35);
}

.hud-btn:disabled {
  opacity: 0.4;
  cursor: not-allowed;
}

.hud-status {
  font-size: 11px;
  color: #30d158;
}

.hud-status.err {
  color: #ff453a;
}

.viewer-hint {
  position: fixed;
  bottom: 12px;
  left: 14px;
  z-index: 20;
  padding: 4px 10px;
  border-radius: 8px;
  font-size: 11px;
  background: rgba(28, 28, 30, 0.72);
  color: #98989d;
  border: 1px solid rgba(255, 255, 255, 0.08);
}

.splat-disclaimer {
  position: fixed;
  bottom: 12px;
  right: 14px;
  z-index: 20;
  padding: 4px 10px;
  border-radius: 8px;
  font-size: 11px;
  font-weight: 500;
  background: rgba(255, 159, 10, 0.16);
  color: #ffd60a;
  border: 1px solid rgba(255, 214, 10, 0.35);
  backdrop-filter: blur(8px);
}

.crop-panel {
  position: fixed;
  top: 62px;
  left: 14px;
  z-index: 20;
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding: 10px 12px;
  border-radius: 10px;
  background: rgba(24, 24, 28, 0.9);
  backdrop-filter: blur(14px);
  border: 1px solid rgba(255, 255, 255, 0.12);
  color: #f5f5f7;
  font-size: 11.5px;
  box-shadow: 0 8px 28px rgba(0, 0, 0, 0.42);
  width: 500px;
  max-width: calc(100vw - 28px);
  max-height: calc(100vh - 116px);
  overflow-y: auto;
}

.crop-banner {
  padding: 5px 8px;
  border-radius: 6px;
  background: rgba(10, 132, 255, 0.14);
  border: 1px solid rgba(10, 132, 255, 0.32);
  color: #9ecbff;
  font-size: 11px;
  line-height: 1.4;
}

.crop-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
}

.crop-label {
  color: #98989d;
  font-size: 11px;
}

.crop-meta {
  font-size: 11px;
  color: #aeaeb2;
  margin-left: auto;
}

.crop-divider {
  width: 1px;
  height: 16px;
  background: rgba(255, 255, 255, 0.14);
  margin: 0 2px;
}

.crop-layers {
  gap: 10px;
}

.crop-check {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  cursor: pointer;
  color: #e5e5ea;
  font-size: 11.5px;
}

.crop-check input:disabled + span {
  opacity: 0.4;
}

.crop-sliders label {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  font-variant-numeric: tabular-nums;
  color: #d1d1d6;
}

.crop-sliders input[type='range'] {
  width: 120px;
}

.crop-list {
  display: flex;
  flex-direction: column;
  gap: 5px;
  max-height: 185px;
  overflow-y: auto;
  padding-right: 2px;
}

.crop-empty {
  padding: 10px;
  border-radius: 6px;
  border: 1px dashed rgba(255, 255, 255, 0.14);
  color: #8e8e93;
  font-size: 11px;
  text-align: center;
  line-height: 1.45;
}

.crop-item {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 5px 7px;
  border-radius: 7px;
  border: 1px solid rgba(255, 255, 255, 0.08);
  background: rgba(255, 255, 255, 0.04);
  cursor: pointer;
}

.crop-item.selected {
  border-color: rgba(10, 132, 255, 0.7);
  background: rgba(10, 132, 255, 0.12);
}

.crop-item.hidden {
  opacity: 0.55;
}

.crop-item-info {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.crop-item-name {
  font-weight: 500;
  color: #f5f5f7;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.crop-item-sub {
  font-size: 10.5px;
  color: #98989d;
  font-variant-numeric: tabular-nums;
}

.rename-input {
  height: 20px;
  padding: 0 5px;
  border-radius: 4px;
  border: 1px solid #0a84ff;
  background: rgba(0, 0, 0, 0.45);
  color: #ffffff;
  font-size: 11.5px;
  outline: none;
}

.mode-tag {
  height: 20px;
  padding: 0 6px;
  border-radius: 4px;
  border: none;
  font-size: 10.5px;
  font-weight: 600;
  cursor: pointer;
  color: #111114;
}

.mode-tag.keep_inside {
  background: #30d158;
}

.mode-tag.cut_inside {
  background: #ff9f0a;
}

.mini-btn {
  height: 20px;
  padding: 0 5px;
  border-radius: 4px;
  border: 1px solid rgba(255, 255, 255, 0.14);
  background: rgba(255, 255, 255, 0.06);
  color: #d1d1d6;
  font-size: 10.5px;
  cursor: pointer;
}

.mini-btn:hover {
  background: rgba(255, 255, 255, 0.16);
}

.mini-btn.danger:hover {
  color: #ff6961;
  border-color: rgba(255, 69, 58, 0.45);
}

.crop-warnings {
  display: flex;
  flex-direction: column;
  gap: 3px;
  padding: 6px 8px;
  border-radius: 6px;
  background: rgba(255, 159, 10, 0.12);
  border: 1px solid rgba(255, 159, 10, 0.35);
  color: #ffd60a;
  font-size: 11px;
  line-height: 1.4;
}

.crop-actions {
  padding-top: 2px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
}

.crop-note {
  font-size: 10.5px;
  line-height: 1.45;
  color: #8e8e93;
}
</style>
