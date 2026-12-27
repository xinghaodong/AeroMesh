<script setup>
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { darkTheme, zhCN } from 'naive-ui'
import {
  ArrowRedoOutline,
  ArrowUndoOutline,
  CheckmarkOutline,
  ChevronDownOutline,
  CloseOutline,
  CompassOutline,
  CreateOutline,
  CubeOutline,
  CutOutline,
  DownloadOutline,
  EyeOffOutline,
  EyeOutline,
  HelpCircleOutline,
  LayersOutline,
  LocateOutline,
  LockClosedOutline,
  NavigateOutline,
  OptionsOutline,
  SaveOutline,
  ScanOutline,
  ShapesOutline,
  SquareOutline,
  TrashOutline
} from '@vicons/ionicons5'
import { APP_FONT_FAMILY } from '../theme/fonts'
import {
  buildBoundaryGeoJSON,
  computeBoxCornersWC,
  computeEnuFrame,
  convexHull2D,
  ensureCCW2D,
  formatAreaWithMu,
  isConvexPolygon2D,
  useCropDrawing
} from './useCropDrawing'
import {
  createMeshObbCutController,
  createSplatClipController,
  MAX_OBB_BOXES,
  MAX_PRISMS
} from './obbCutShader'

const ION_TOKEN_STORAGE_KEY = 'aeromesh_cesium_ion_token'

// ── 全部响应式状态集中在顶部声明（避免任何 immediate watcher 触发 TDZ） ──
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

const isRawPreview = ref(new URLSearchParams(window.location.search).get('raw') === '1')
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
const inspectorName = ref('')
const customElevateStep = ref(5)
const inspectorYawDeg = ref(0)
const inspectorLenM = ref(10)
const inspectorWidM = ref(10)
const inspectorZMin = ref(0)
const inspectorZMax = ref(8)
const ctxMenu = reactive({
  show: false,
  x: 0,
  y: 0,
  shapeId: null,
  shapeName: '',
  nodeIndex: null,
  isNode: false,
  canDeleteNode: false
})

const sseOptions = [
  { label: '精细 (8)', key: 8, value: 8 },
  { label: '标准 (16)', key: 16, value: 16 },
  { label: '流畅 (24)', key: 24, value: 24 }
]
const sseIndex = ref(1)

const containerRef = ref(null)
const orbitMode = ref(false)

// ── 非响应式 Cesium 实例与渲染状态 ──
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

let cropEnuOriginWC = null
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
    primaryColorHover: '#3399FF',
    primaryColorPressed: '#006EE6',
    borderRadius: '8px',
    borderRadiusSmall: '6px'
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

const meshObbController = createMeshObbCutController(
  () => viewer,
  () => window.Cesium
)
const splatClipController = createSplatClipController(
  () => viewer,
  () => window.Cesium
)

const cropDrawing = useCropDrawing(() => viewer, {
  getCesium: () => window.Cesium,
  getReferenceCenter,
  onChange: () => {
    syncInspectorFields()
    applyAllLayerClips()
  },
  onStatus: (msg, isErr) => {
    statusError.value = Boolean(isErr)
    statusText.value = msg
  },
  onContextMenu: (info) => {
    if (!info?.show || isRawPreview.value) {
      ctxMenu.show = false
      return
    }
    ctxMenu.shapeId = info.shapeId
    ctxMenu.shapeName = info.shapeName || ''
    ctxMenu.nodeIndex = info.nodeIndex
    ctxMenu.isNode = Boolean(info.isNode)
    ctxMenu.canDeleteNode = Boolean(info.canDeleteNode)
    ctxMenu.x = info.x
    ctxMenu.y = info.y
    ctxMenu.show = true
  }
})

const ctxMenuOptions = computed(() => {
  const opts = []
  if (ctxMenu.isNode) {
    opts.push({
      label: '删除该顶点',
      key: 'delete-node',
      disabled: !ctxMenu.canDeleteNode
    })
  }
  opts.push({
    label: `删除「${ctxMenu.shapeName || '该裁剪框'}」`,
    key: 'delete-shape',
    props: { style: 'color: #ff6961' }
  })
  return opts
})

function onSelectCtxMenu(key) {
  const sid = ctxMenu.shapeId
  const nIdx = ctxMenu.nodeIndex
  ctxMenu.show = false
  if (!sid) return
  if (key === 'delete-node' && nIdx !== null && nIdx !== undefined) {
    cropDrawing.removeNode(sid, nIdx)
  } else if (key === 'delete-shape') {
    cropDrawing.deleteShape(sid)
  }
}

const cropShapes = cropDrawing.shapes
const selectedShape = cropDrawing.selectedShape
const cropActive = computed(() =>
  cropShapes.value.some((s) => s.visible !== false && (s.spatial ? Boolean(s.box) || s.positions?.length >= 3 : s.positions?.length >= 3))
)
const hasVisibleSpatialBoxes = computed(() =>
  cropShapes.value.some((s) => s.visible !== false && s.spatial && (Boolean(s.box) || s.positions?.length >= 3))
)
const canExportBoundary = computed(() => {
  const sel = selectedShape.value
  if (sel && !sel.spatial && sel.mode === 'keep_inside' && sel.positions?.length >= 3) return true
  return cropShapes.value.some((s) => !s.spatial && s.mode === 'keep_inside' && s.positions?.length >= 3)
})

const selectedGroundHeight = computed(() => {
  const s = selectedShape.value
  if (!s) return 0
  return cropDrawing.getGroundReferenceHeight(s)
})

const selectedAglBottom = computed(() => {
  const s = selectedShape.value
  if (!s?.spatial || !Array.isArray(s.zRange)) return 0
  return s.zRange[0] - selectedGroundHeight.value
})

const selectedAglTop = computed(() => {
  const s = selectedShape.value
  if (!s?.spatial || !Array.isArray(s.zRange)) return 0
  return s.zRange[1] - selectedGroundHeight.value
})

const splatZRangeModel = computed({
  get: () => [cropZMin.value, cropZMax.value],
  set: (val) => {
    if (!Array.isArray(val) || val.length !== 2) return
    cropZMin.value = Math.min(Number(val[0]), Number(val[1]))
    cropZMax.value = Math.max(Number(val[0]), Number(val[1]))
    splatClipController.updateZRange(cropZMin.value, cropZMax.value)
    viewer?.scene?.requestRender()
  }
})

const drawModeModel = computed({
  get: () => cropDrawing.nextDrawMode.value,
  set: (val) => {
    cropDrawing.nextDrawMode.value = val
  }
})

const sseDropdownOptions = computed(() =>
  sseOptions.map((item) => ({
    label: item.label,
    key: item.key
  }))
)

const exportDropdownOptions = computed(() => [
  {
    label: '导出 boundary GeoJSON',
    key: 'boundary',
    disabled: !canExportBoundary.value
  },
  {
    label: '导出 clip.json',
    key: 'clip',
    disabled: cropShapes.value.length === 0
  }
])

const statusTagType = computed(() => {
  if (statusError.value) return 'error'
  if (isRawPreview.value) return 'warning'
  if (cropSavedExists.value) return 'success'
  return 'default'
})

const statusTagText = computed(() => {
  if (statusError.value) return '异常'
  if (isRawPreview.value) return '只读副本'
  if (cropSavedExists.value) return '已保存'
  return '未保存'
})

const elevatePresets = [-10, -2, -1, 1, 2, 10]

function syncInspectorFields() {
  const s = selectedShape.value
  if (!s) {
    inspectorName.value = ''
    return
  }
  inspectorName.value = s.name || ''
  if (s.spatial && Array.isArray(s.zRange)) {
    inspectorZMin.value = Number(s.zRange[0].toFixed(2))
    inspectorZMax.value = Number(s.zRange[1].toFixed(2))
    if (s.box) {
      const he = Number(s.box.halfExtents?.[0] ?? 5)
      const hn = Number(s.box.halfExtents?.[1] ?? 5)
      inspectorLenM.value = Number((he * 2).toFixed(2))
      inspectorWidM.value = Number((hn * 2).toFixed(2))
      inspectorYawDeg.value = Math.round(((s.box.yawRad || 0) * 180) / Math.PI)
    }
  }
}

watch(
  () => selectedShape.value?.id,
  () => {
    syncInspectorFields()
  },
  { immediate: true }
)

// ── 资源加载 ──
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

// ── 相机与轨道控制 ──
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
    const activeTs = meshTileset && showMesh.value
      ? meshTileset
      : splatTileset && showSplat.value
        ? splatTileset
        : pcTileset && showPointCloud.value
          ? pcTileset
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

function focusShape(shape) {
  if (!viewer || !window.Cesium || !shape) return
  const Cesium = window.Cesium
  let pts = []
  if (shape.spatial && shape.box) {
    const corners = computeBoxCornersWC(shape.box, Cesium)
    if (corners) pts = [...corners.bottom, ...corners.top]
  } else if (Array.isArray(shape.positions)) {
    pts = shape.positions
  }
  if (pts.length === 0) return
  const bs = Cesium.BoundingSphere.fromPoints(pts)
  const radius = Math.max(8, (bs.radius || 10) * 2.8)
  if (orbitMode.value) {
    orbitTarget = Cesium.Cartesian3.clone(bs.center)
    orbitRange = radius
    applyOrbitCamera()
  } else {
    viewer.camera.flyToBoundingSphere(bs, {
      offset: new Cesium.HeadingPitchRange(0.0, Cesium.Math.toRadians(-35), radius),
      duration: 0.65
    })
  }
  cropDrawing.selectShape(shape.id)
}

// ── 图层与地形控制 ──
function syncDepthTest() {
  if (!viewer) return
  if (terrainMode.value === 'global') {
    depthTestOn.value = true
  } else {
    depthTestOn.value = terrainMode.value !== 'none' && !showMesh.value
  }
  viewer.scene.globe.depthTestAgainstTerrain = depthTestOn.value
}

function setDepthTest(enabled) {
  if (!viewer) return
  depthTestOn.value = Boolean(enabled)
  viewer.scene.globe.depthTestAgainstTerrain = depthTestOn.value
}

function syncFlatGroundMode() {
  const has3D = showMesh.value || showPointCloud.value || showSplat.value
  const terrainOn = terrainMode.value !== 'none'
  const flatGround = !has3D && (showOrtho.value || showSatellite.value || terrainOn)
  cropDrawing.setFlatGroundMode(flatGround, terrainOn)
}

function syncGlobeVisibility() {
  if (!viewer) return
  viewer.scene.globe.show = terrainMode.value !== 'none' || showOrtho.value || showSatellite.value
  syncFlatGroundMode()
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

function setSatelliteVisible(visible) {
  if (!viewer || !window.Cesium) return
  const Cesium = window.Cesium
  if (!satelliteLayer && visible) {
    satelliteLayer = viewer.imageryLayers.addImageryProvider(
      new Cesium.UrlTemplateImageryProvider({
        url: 'https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}',
        maximumLevel: 19,
        credit: 'Esri World Imagery'
      }),
      0
    )
  }
  showSatellite.value = Boolean(visible)
  if (satelliteLayer) satelliteLayer.show = showSatellite.value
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
      setSatelliteVisible(true)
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

function setMeshVisible(visible) {
  if (!meshTileset) return
  showMesh.value = Boolean(visible)
  meshTileset.show = showMesh.value
  syncDepthTest()
  syncFlatGroundMode()
}

function setPointCloudVisible(visible) {
  if (!pcTileset) return
  showPointCloud.value = Boolean(visible)
  pcTileset.show = showPointCloud.value
  syncFlatGroundMode()
}

function setSplatVisible(visible) {
  if (!splatTileset) return
  showSplat.value = Boolean(visible)
  splatTileset.show = showSplat.value
  syncFlatGroundMode()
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

function setOrthoVisible(visible) {
  if (!viewer || !window.Cesium || !meta.value?.hasOrthoTiles) return
  if (!orthoLayer && visible) {
    ensureOrthoLayer(terrainBounds)
    syncGlobeVisibility()
    applyAllLayerClips()
    statusError.value = false
    statusText.value = '已开启正射影像 (DOM)'
    return
  }
  showOrtho.value = Boolean(visible)
  if (orthoLayer) orthoLayer.show = showOrtho.value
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

function onSelectSse(key) {
  const idx = sseOptions.findIndex((o) => o.key === key)
  if (idx < 0) return
  sseIndex.value = idx
  const val = sseOptions[idx].value
  if (meshTileset) meshTileset.maximumScreenSpaceError = val
  if (splatTileset) splatTileset.maximumScreenSpaceError = val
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
      statusText.value = showOrtho.value || showSatellite.value ? '已关闭地形（保留底图）' : '已关闭地形叠加'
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

// ── 四图层混合裁剪（平面 ClippingPolygonCollection + 空间 64-OBB CustomShader 共存） ──
function pointInPoly2D(pt, poly) {
  const [px, py] = pt
  let inside = false
  for (let i = 0, j = poly.length - 1; i < poly.length; j = i++) {
    const [xi, yi] = poly[i]
    const [xj, yj] = poly[j]
    const intersect = (yi > py) !== (yj > py) && px < ((xj - xi) * (py - yi)) / (yj - yi + 1e-12) + xi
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

  if (keepShapes.length > 0 && cutShapes.length === 0) {
    return new Cesium.ClippingPolygonCollection({
      polygons: keepShapes.map((s) => new Cesium.ClippingPolygon({ positions: s.positions })),
      inverse: true
    })
  }

  if (keepShapes.length === 0 && cutShapes.length > 0) {
    return new Cesium.ClippingPolygonCollection({
      polygons: cutShapes.map((s) => new Cesium.ClippingPolygon({ positions: s.positions })),
      inverse: false
    })
  }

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
    if (!attached) unnestedNames.push(cut.name)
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

function buildPointCloudClippingPlanes(planarShapes, Cesium, warnings) {
  if (!pcTileset || planarShapes.length === 0) return undefined
  const keepShapes = planarShapes.filter((s) => s.mode === 'keep_inside')
  const cutShapes = planarShapes.filter((s) => s.mode === 'cut_inside')

  if (planarShapes.length > 1) {
    const primary = keepShapes[0] || cutShapes[0]
    warnings.push(`点云预览仅支持单个平面凸区域，已按「${primary.name}」近似。`)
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
  const maxPlanes = 34
  if (poly2D.length > maxPlanes) {
    warnings.push(`点云裁剪面数量上限为 ${maxPlanes}，超出顶点已截断。`)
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

function buildSharedEnuFrame(planarShapes, boxes, prisms, Cesium) {
  const allPts = []
  for (const s of planarShapes) {
    if (Array.isArray(s.positions)) {
      for (const p of s.positions) allPts.push(p)
    }
  }
  for (const b of boxes) {
    if (b.centerWC) allPts.push(b.centerWC)
  }
  for (const pr of prisms) {
    if (Array.isArray(pr.positionsWC)) {
      for (const p of pr.positionsWC) allPts.push(p)
    }
  }
  if (allPts.length === 0) {
    cropEnuOriginWC = null
    return null
  }
  const frame = computeEnuFrame(allPts, Cesium)
  cropEnuOriginWC = frame ? frame.originWC : null
  return frame
}

function applyAllLayerClips() {
  if (!viewer || !window.Cesium) return
  const Cesium = window.Cesium
  const activePlanar = cropShapes.value.filter(
    (s) => s.visible !== false && !s.spatial && s.positions?.length >= 3
  )
  const keepShapes = activePlanar.filter((s) => s.mode === 'keep_inside')
  const cutShapes = activePlanar.filter((s) => s.mode === 'cut_inside')
  const activeBoxes = cropDrawing.getBoxObbData()
  const activePrisms = cropDrawing.getPrismData()
  const hasSpatial = activeBoxes.length > 0 || activePrisms.length > 0
  const warnings = []

  const sharedFrame = buildSharedEnuFrame(activePlanar, activeBoxes, activePrisms, Cesium)

  // 1. 倾斜模型 Cesium3DTileset：
  //    - 平面多边形走原生 ClippingPolygonCollection
  //    - 空间立体盒 / N 边形立体棱柱走 WebGL2 CustomShader + Float TextureUniform + discard（独立管线并存）
  if (meshTileset) {
    if (cropTargets.mesh && activePlanar.length > 0) {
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

    if (cropTargets.mesh && hasSpatial && sharedFrame) {
      const { truncated } = meshObbController.update(meshTileset, activeBoxes, sharedFrame, activePrisms)
      if (truncated) {
        warnings.push(`立体几何实时预览上限为 ${MAX_OBB_BOXES} 盒 / ${MAX_PRISMS} 棱柱，超出部分仅在导出时生效。`)
      }
    } else {
      meshObbController.clear()
    }
  } else {
    meshObbController.clear()
  }

  // 2. 地形 / DOM / 卫星底图：仅平面多边形作用于 2.5D 地球表面
  if (viewer.scene?.globe) {
    if (cropTargets.terrain && activePlanar.length > 0 && viewer.scene.globe.show) {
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
    if (cropTargets.terrain && hasSpatial && viewer.scene.globe.show && activePlanar.length === 0) {
      warnings.push('空间立体几何仅裁剪 3D 模型/高斯泼溅，不影响 2.5D 地形与正射 DOM。')
    }
  }

  // 3. 点云 PointCloud：原生 ClippingPlaneCollection（仅支持单个平面凸包）
  if (pcTileset) {
    if (cropTargets.pointCloud && activePlanar.length > 0) {
      pcTileset.clippingPlanes = buildPointCloudClippingPlanes(activePlanar, Cesium, warnings)
    } else {
      pcTileset.clippingPlanes = undefined
    }
    if (cropTargets.pointCloud && hasSpatial) {
      warnings.push('点云实时预览暂不应用 3D 立体几何；导出真裁剪副本时将精确剔除点云。')
    }
  }

  // 4. 高斯泼溅：混合着色器（平面多边形 + 全局 Z 区间 + 64 路 OBB + 32 路 N 边形棱柱纹理挖除）
  if (splatTileset && cropTargets.splat && sharedFrame && (activePlanar.length > 0 || hasSpatial)) {
    const toEnuPts = (s) =>
      s.positions.map((p) => {
        const local = Cesium.Matrix4.multiplyByPoint(sharedFrame.fixedToEnu, p, new Cesium.Cartesian3())
        return [local.x, local.y]
      })
    const { truncated } = splatClipController.update(splatTileset, {
      keepPolys: keepShapes.map(toEnuPts),
      cutPolys: cutShapes.map(toEnuPts),
      boxes: activeBoxes,
      prisms: activePrisms,
      frame: sharedFrame,
      zMin: cropZMin.value,
      zMax: cropZMax.value
    })
    if (truncated) {
      warnings.push(`高斯泼溅实时预览上限为 ${MAX_OBB_BOXES} 盒 / ${MAX_PRISMS} 棱柱。`)
    }
  } else {
    splatClipController.clear()
  }

  cropWarnings.value = [...new Set(warnings)]
  viewer.scene.requestRender()
}

// ── 裁剪面板与属性检视器操作 ──
function toggleCropPanel() {
  if (isRawPreview.value) {
    showCropPanel.value = false
    statusError.value = false
    statusText.value = '真裁剪副本为只读预览；如需修改或追加线框，请点击主界面的「原版预览/画框」'
    return
  }
  showCropPanel.value = !showCropPanel.value
  if (!showCropPanel.value) {
    cropDrawing.stopDrawing(true)
  }
}

function startDrawShape(kind) {
  if (isRawPreview.value) return
  if (kind === 'box' || kind === 'prism') {
    cropDrawing.startDrawing(kind, 'cut_inside')
    return
  }
  cropDrawing.startDrawing(kind, cropDrawing.nextDrawMode.value)
}

function startRenameShape(shape) {
  editingShapeId.value = shape.id
  editingShapeName.value = shape.name
}

function commitRenameShape(shape) {
  if (editingShapeId.value === shape.id) {
    cropDrawing.renameShape(shape.id, editingShapeName.value)
    if (selectedShape.value?.id === shape.id) {
      inspectorName.value = shape.name
    }
  }
  editingShapeId.value = null
  editingShapeName.value = ''
}

function commitInspectorName() {
  const s = selectedShape.value
  if (!s) return
  const next = (inspectorName.value || '').trim()
  if (next && next !== s.name) {
    cropDrawing.renameShape(s.id, next)
  } else {
    inspectorName.value = s.name
  }
}

function onChangeSpatialMode(val) {
  const s = selectedShape.value
  if (!s) return
  cropDrawing.setShapeSpatial(s.id, val === 'spatial')
}

function onChangePlanarMode(val) {
  const s = selectedShape.value
  if (!s || s.spatial) return
  cropDrawing.setShapeMode(s.id, val)
}

function onUpdateInspectorZMin(val) {
  const s = selectedShape.value
  if (!s?.spatial || !Number.isFinite(val)) return
  inspectorZMin.value = val
  cropDrawing.updateBoxParams(s.id, { zMin: val })
}

function onUpdateInspectorZMax(val) {
  const s = selectedShape.value
  if (!s?.spatial || !Number.isFinite(val)) return
  inspectorZMax.value = val
  cropDrawing.updateBoxParams(s.id, { zMax: val })
}

function onUpdateInspectorSize(axis, val) {
  const s = selectedShape.value
  if (!s?.spatial || !Number.isFinite(val)) return
  const half = Math.max(0.25, Number(val) * 0.5)
  if (axis === 'len') {
    inspectorLenM.value = val
    cropDrawing.updateBoxParams(s.id, { halfE: half })
  } else {
    inspectorWidM.value = val
    cropDrawing.updateBoxParams(s.id, { halfN: half })
  }
}

function onUpdateInspectorYaw(deg) {
  const s = selectedShape.value
  if (!s?.spatial || !Number.isFinite(deg)) return
  inspectorYawDeg.value = deg
  cropDrawing.updateBoxParams(s.id, { yawRad: (deg * Math.PI) / 180 }, { recordUndo: false })
}

function onElevatePreset(delta) {
  const s = selectedShape.value
  if (!s?.spatial) return
  cropDrawing.elevateBox(s.id, delta)
}

function onApplyCustomElevate() {
  const s = selectedShape.value
  const step = Number(customElevateStep.value)
  if (!s?.spatial || !Number.isFinite(step) || step === 0) return
  cropDrawing.elevateBox(s.id, step)
}

function shapeTagType(shape) {
  if (shape.spatial) return 'info'
  return shape.mode === 'keep_inside' ? 'success' : 'warning'
}

function shapeTagLabel(shape) {
  if (shape.spatial) return '立体'
  return shape.mode === 'keep_inside' ? '保留' : '挖洞'
}

function shapeSubtitle(shape) {
  if (shape.spatial && shape.kind === 'prism') {
    const h = Array.isArray(shape.zRange) ? (shape.zRange[1] - shape.zRange[0]).toFixed(1) : '0.0'
    return `${shape.positions?.length || 0}点 · 高 ${h}m`
  }
  if (shape.spatial && shape.box) {
    const l = (shape.box.halfExtents[0] * 2).toFixed(1)
    const w = (shape.box.halfExtents[1] * 2).toFixed(1)
    const h = (shape.box.halfExtents[2] * 2).toFixed(1)
    return `${l}×${w}×${h} m`
  }
  const kindText = shape.kind === 'rectangle' ? '矩形' : `${shape.positions?.length || 0}点`
  return `${kindText} · ${formatAreaWithMu(shape.areaSqM)}`
}

// ── 持久化与导出 ──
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
    if (!res.ok) throw new Error(data?.error || `HTTP ${res.status}`)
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
      syncFlatGroundMode()
      cropDrawing.loadShapesData(clip.shapes)
      applyAllLayerClips()
      statusError.value = false
      statusText.value = `已自动恢复裁剪配置（${clip.shapes.length} 个）`
    }
  } catch (err) {
    statusError.value = true
    statusText.value = `读取裁剪配置失败: ${err?.message || err}`
  }
}

async function saveClipToServer() {
  if (isRawPreview.value) {
    statusError.value = true
    statusText.value = '真裁剪副本为只读预览，无法保存裁剪线框'
    return
  }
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
    if (!res.ok) throw new Error(data?.error || `HTTP ${res.status}`)
    cropSavedExists.value = true
    statusError.value = false
    statusText.value = `已保存裁剪配置（${cropShapes.value.length} 个 · ${data.bytes || 0} B）`
  } catch (err) {
    statusError.value = true
    statusText.value = `保存裁剪配置失败: ${err?.message || err}`
  } finally {
    cropSaving.value = false
  }
}

async function clearAndDeleteClip() {
  if (isRawPreview.value) {
    statusError.value = true
    statusText.value = '真裁剪副本为只读预览，无法清除裁剪线框'
    return
  }
  const uuid = meta.value?.uuid || ''
  cropDrawing.clearAllShapes(false)
  meshObbController.clear()
  splatClipController.clear()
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
    const res = await fetch(`./api/clip?uuid=${encodeURIComponent(uuid)}`, { method: 'DELETE' })
    const data = await res.json().catch(() => ({}))
    if (!res.ok) throw new Error(data?.error || `HTTP ${res.status}`)
    cropSavedExists.value = false
    statusError.value = false
    statusText.value = data.deleted ? '已清除裁剪并删除 clip.json，模型已还原' : '已清除裁剪线框并还原模型'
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

function onSelectExport(key) {
  if (key === 'boundary') exportBoundaryGeoJSON()
  else if (key === 'clip') exportCropJson()
}

function exportCropJson() {
  if (cropShapes.value.length === 0) return
  downloadJsonFile(buildClipPayload(), `clip-${(meta.value?.uuid || 'scene').slice(0, 8)}.json`)
  statusError.value = false
  statusText.value = '已导出 clip.json'
}

function exportBoundaryGeoJSON() {
  const Cesium = window.Cesium
  if (!Cesium) return
  const sel = selectedShape.value
  const targetShape =
    sel && !sel.spatial && sel.mode === 'keep_inside' && sel.positions?.length >= 3
      ? sel
      : cropShapes.value.find((s) => !s.spatial && s.mode === 'keep_inside' && s.positions?.length >= 3)
  if (!targetShape) {
    statusError.value = true
    statusText.value = '请先绘制或选中一个平面「保留框内」外框，再导出 boundary GeoJSON'
    return
  }
  try {
    const geojson = buildBoundaryGeoJSON(targetShape, Cesium)
    downloadJsonFile(geojson, `boundary-${(meta.value?.uuid || 'task').slice(0, 8)}.geojson`)
    statusError.value = false
    statusText.value = `已导出「${targetShape.name}」为 boundary GeoJSON`
  } catch (err) {
    statusError.value = true
    statusText.value = err?.message || String(err)
  }
}

function onKeyDown(e) {
  if (isRawPreview.value) return
  const tag = e.target?.tagName?.toLowerCase()
  if (tag === 'input' || tag === 'textarea') return

  if (e.key === 'Escape' && cropDrawing.isDrawing.value) {
    cropDrawing.stopDrawing(true)
    statusError.value = false
    statusText.value = '已取消绘制'
    return
  }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'z' && showCropPanel.value) {
    if (e.shiftKey) {
      if (cropDrawing.redo()) e.preventDefault()
    } else if (cropDrawing.undo()) {
      e.preventDefault()
    }
    return
  }
  if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'y' && showCropPanel.value) {
    if (cropDrawing.redo()) e.preventDefault()
    return
  }
  if (e.key === 'Backspace' && cropDrawing.isDrawing.value) {
    if (cropDrawing.undo()) e.preventDefault()
    return
  }
  if (
    (e.key === 'Delete' || e.key === 'Backspace') &&
    !cropDrawing.isDrawing.value &&
    cropDrawing.selectedNodeIndex.value !== null
  ) {
    if (cropDrawing.removeSelectedNode()) e.preventDefault()
  }
}

const bottomHintText = computed(() => {
  if (cropDrawing.isDrawing.value) {
    if (cropDrawing.drawMode.value === 'box') return '立体盒：左键定对角点 · 右键/Esc 取消'
    if (cropDrawing.drawMode.value === 'rectangle') return '平面矩形：左键定对角点 · 右键/Esc 取消'
    return '多边形：左键加点 · 右键/双击闭合 · Backspace 撤点 · Esc 取消'
  }
  if (orbitMode.value) return '轨道旋转：左键环绕 · 滚轮缩放 · 右键/Shift+左键平移'
  return '地图漫游：左键拖动 · 滚轮缩放 · 中键/Ctrl+左键旋转'
})

// ── 生命周期 ──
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
    viewer.resolutionScale = Math.min(2.0, window.devicePixelRatio || 1.0)
    viewer.scene.postProcessStages.fxaa.enabled = false
    viewer.scene.globe.show = false
    if (viewer.scene.skyBox) viewer.scene.skyBox.show = false
    if (viewer.scene.skyAtmosphere) viewer.scene.skyAtmosphere.show = false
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
      if (!meta.value.hasModel) focusTarget(splatTileset, 1.1)
    }

    initCropZBounds()
    if (isRawPreview.value) {
      showCropPanel.value = false
      statusText.value = '真裁剪副本只读预览'
    } else {
      statusText.value =
        meta.value.hasSplat && !meta.value.hasModel
          ? '已就绪 (SPZ 高斯离线渲染)'
          : '已就绪 (KTX2 离线渲染)'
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
  meshObbController.dispose()
  splatClipController.dispose()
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

      <!-- ── 1. 顶部极简毛玻璃工具栏 ── -->
      <header class="top-bar">
        <div class="top-group">
          <n-icon size="17" color="#0A84FF"><CubeOutline /></n-icon>
          <span class="brand-title">AeroMesh</span>
          <n-tag v-if="meta?.uuid" size="small" :bordered="false" class="uuid-tag">
            {{ meta.uuid.slice(0, 8) }}
          </n-tag>
        </div>

        <n-divider vertical class="bar-divider" />

        <div class="top-group">
          <!-- 图层弹层 -->
          <n-popover trigger="click" placement="bottom-start" :raw="true" :show-arrow="false">
            <template #trigger>
              <n-button size="small" secondary>
                <template #icon><n-icon><LayersOutline /></n-icon></template>
                图层
              </n-button>
            </template>
            <div class="glass-popover">
              <div class="popover-title">场景图层与地形</div>
              <div class="layer-row" :class="{ disabled: !meta?.hasModel }">
                <span>倾斜模型</span>
                <n-switch size="small" :value="showMesh" :disabled="!meta?.hasModel" @update:value="setMeshVisible" />
              </div>
              <div class="layer-row" :class="{ disabled: !meta?.hasPointCloud }">
                <span>点云</span>
                <n-switch size="small" :value="showPointCloud" :disabled="!meta?.hasPointCloud" @update:value="setPointCloudVisible" />
              </div>
              <div v-if="meta?.hasSplat" class="layer-row">
                <span>高斯泼溅</span>
                <n-switch size="small" :value="showSplat" @update:value="setSplatVisible" />
              </div>
              <div v-if="meta?.hasOrthoTiles" class="layer-row">
                <span>正射 DOM</span>
                <n-switch size="small" :value="showOrtho" @update:value="setOrthoVisible" />
              </div>
              <div v-if="meta?.hasTerrainDtm" class="layer-row">
                <span>地形 DTM</span>
                <n-switch size="small" :value="terrainMode === 'dtm'" @update:value="(v) => setTerrainMode(v ? 'dtm' : 'none')" />
              </div>
              <div v-if="meta?.hasTerrainDsm" class="layer-row">
                <span>地形 DSM</span>
                <n-switch size="small" :value="terrainMode === 'dsm'" @update:value="(v) => setTerrainMode(v ? 'dsm' : 'none')" />
              </div>
              <div class="layer-row">
                <span>卫星底图 (Esri)</span>
                <n-switch size="small" :value="showSatellite" @update:value="setSatelliteVisible" />
              </div>
              <div class="layer-row">
                <span>全球地形</span>
                <n-switch size="small" :value="terrainMode === 'global'" @update:value="(v) => setTerrainMode(v ? 'global' : 'none')" />
              </div>
              <div v-if="terrainMode === 'global'" class="layer-row">
                <span>深度遮挡</span>
                <n-switch size="small" :value="depthTestOn" @update:value="setDepthTest" />
              </div>
              <n-button
                v-if="terrainMode === 'global' && showSplat && snapOffset !== null"
                size="tiny"
                secondary
                block
                style="margin-top: 6px"
                @click="snapToGlobalTerrain"
              >
                贴合全球地形 ({{ snapOffset >= 0 ? '+' : '' }}{{ snapOffset.toFixed(1) }}m)
              </n-button>
            </div>
          </n-popover>

          <!-- 多框裁剪主按钮 -->
          <n-button
            v-if="!isRawPreview"
            size="small"
            :type="showCropPanel || cropActive ? 'primary' : 'default'"
            :secondary="!(showCropPanel || cropActive)"
            :disabled="!meta?.hasModel && !meta?.hasPointCloud && !meta?.hasSplat"
            @click="toggleCropPanel"
          >
            <template #icon><n-icon><CutOutline /></n-icon></template>
            多框裁剪{{ cropShapes.length > 0 ? ` (${cropShapes.length})` : '' }}
          </n-button>

          <n-button
            size="small"
            secondary
            :disabled="!meta?.hasModel && !meta?.hasPointCloud && !meta?.hasSplat"
            @click="focusActive"
          >
            <template #icon><n-icon><LocateOutline /></n-icon></template>
            聚焦
          </n-button>

          <n-dropdown
            trigger="click"
            :options="sseDropdownOptions"
            @select="onSelectSse"
          >
            <n-button size="small" secondary :disabled="!meta?.hasModel && !meta?.hasSplat">
              <template #icon><n-icon><OptionsOutline /></n-icon></template>
              {{ sseOptions[sseIndex].label }}
              <n-icon size="13" style="margin-left: 4px"><ChevronDownOutline /></n-icon>
            </n-button>
          </n-dropdown>

          <n-button
            size="small"
            :type="orbitMode ? 'primary' : 'default'"
            :secondary="!orbitMode"
            @click="setOrbitMode(!orbitMode)"
          >
            <template #icon>
              <n-icon><CompassOutline v-if="orbitMode" /><NavigateOutline v-else /></n-icon>
            </template>
            {{ orbitMode ? '轨道' : '漫游' }}
          </n-button>
        </div>

        <n-divider vertical class="bar-divider" />

        <n-tooltip trigger="hover" placement="bottom-end">
          <template #trigger>
            <n-tag size="small" :type="statusTagType" :bordered="false" class="status-tag">
              <template v-if="isRawPreview" #icon>
                <n-icon size="12"><LockClosedOutline /></n-icon>
              </template>
              {{ statusTagText }}
            </n-tag>
          </template>
          <span>{{ statusText }}</span>
        </n-tooltip>
      </header>

      <!-- ── 2. 左侧裁剪列表抽屉 (~280px) ── -->
      <transition name="slide-left">
        <aside v-if="showCropPanel && !isRawPreview" class="drawer-left glass-panel">
          <div class="drawer-header">
            <div class="drawer-title">
              <n-icon size="15" color="#0A84FF"><CutOutline /></n-icon>
              <span>裁剪管理</span>
              <n-tag v-if="cropShapes.length > 0" size="tiny" :bordered="false" round>
                {{ cropShapes.length }}
              </n-tag>
            </div>
            <n-button quaternary circle size="tiny" @click="toggleCropPanel">
              <template #icon><n-icon><CloseOutline /></n-icon></template>
            </n-button>
          </div>

          <div class="drawer-body">
            <!-- 新建区域 -->
            <div class="section-block">
              <div class="section-head">
                <span class="section-label">新建裁剪</span>
                <n-radio-group v-model:value="drawModeModel" size="small">
                  <n-radio-button value="keep_inside">保留</n-radio-button>
                  <n-radio-button value="cut_inside">挖洞</n-radio-button>
                </n-radio-group>
              </div>
              <div class="draw-btn-grid">
                <n-button
                  size="small"
                  :type="cropDrawing.drawMode.value === 'rectangle' ? 'primary' : 'default'"
                  :secondary="cropDrawing.drawMode.value !== 'rectangle'"
                  @click="startDrawShape('rectangle')"
                >
                  <template #icon><n-icon><SquareOutline /></n-icon></template>
                  平面矩形
                </n-button>
                <n-button
                  size="small"
                  :type="cropDrawing.drawMode.value === 'polygon' ? 'primary' : 'default'"
                  :secondary="cropDrawing.drawMode.value !== 'polygon'"
                  @click="startDrawShape('polygon')"
                >
                  <template #icon><n-icon><ShapesOutline /></n-icon></template>
                  多边形
                </n-button>
                <n-button
                  size="small"
                  :type="cropDrawing.drawMode.value === 'box' ? 'info' : 'default'"
                  :secondary="cropDrawing.drawMode.value !== 'box'"
                  @click="startDrawShape('box')"
                >
                  <template #icon><n-icon><CubeOutline /></n-icon></template>
                  立体盒
                </n-button>
                <n-button
                  size="small"
                  :type="cropDrawing.drawMode.value === 'prism' ? 'info' : 'default'"
                  :secondary="cropDrawing.drawMode.value !== 'prism'"
                  @click="startDrawShape('prism')"
                >
                  <template #icon><n-icon><LayersOutline /></n-icon></template>
                  立体多边形
                </n-button>
              </div>

              <div v-if="cropDrawing.isDrawing.value" class="drawing-actions">
                <n-button size="small" type="primary" style="flex: 1" @click="cropDrawing.finishDrawing()">
                  <template #icon><n-icon><CheckmarkOutline /></n-icon></template>
                  完成 ({{ cropDrawing.previewVertexCount.value }})
                </n-button>
                <n-button size="small" secondary @click="cropDrawing.stopDrawing(true)">
                  <template #icon><n-icon><CloseOutline /></n-icon></template>
                  取消
                </n-button>
              </div>
            </div>

            <!-- 编辑工具栏 -->
            <div class="tool-row">
              <n-tooltip>
                <template #trigger>
                  <n-button size="tiny" secondary :disabled="!cropDrawing.canUndo.value" @click="cropDrawing.undo()">
                    <template #icon><n-icon><ArrowUndoOutline /></n-icon></template>
                  </n-button>
                </template>
                撤销 (Ctrl+Z)
              </n-tooltip>
              <n-tooltip>
                <template #trigger>
                  <n-button size="tiny" secondary :disabled="!cropDrawing.canRedo.value" @click="cropDrawing.redo()">
                    <template #icon><n-icon><ArrowRedoOutline /></n-icon></template>
                  </n-button>
                </template>
                重做 (Ctrl+Y)
              </n-tooltip>
              <n-tooltip>
                <template #trigger>
                  <n-button
                    size="tiny"
                    secondary
                    :disabled="cropDrawing.selectedNodeIndex.value === null"
                    @click="cropDrawing.removeSelectedNode()"
                  >
                    <template #icon><n-icon><TrashOutline /></n-icon></template>
                  </n-button>
                </template>
                删除选中顶点 (Delete)
              </n-tooltip>
              <n-tooltip>
                <template #trigger>
                  <n-button
                    size="tiny"
                    :type="cropDrawing.showSegmentLabels.value ? 'primary' : 'default'"
                    :secondary="!cropDrawing.showSegmentLabels.value"
                    @click="cropDrawing.toggleSegmentLabels()"
                  >
                    <template #icon><n-icon><ScanOutline /></n-icon></template>
                  </n-button>
                </template>
                边长标注开关
              </n-tooltip>

              <div style="flex: 1"></div>

              <n-popover trigger="click" placement="right-start" :raw="true" :show-arrow="false">
                <template #trigger>
                  <n-button size="tiny" quaternary circle>
                    <template #icon><n-icon size="15"><HelpCircleOutline /></n-icon></template>
                  </n-button>
                </template>
                <div class="glass-popover shortcut-pop">
                  <div class="popover-title">快捷操作</div>
                  <div class="shortcut-item"><kbd>Ctrl+Z</kbd><span>撤销上一步</span></div>
                  <div class="shortcut-item"><kbd>Ctrl+Y</kbd><span>重做</span></div>
                  <div class="shortcut-item"><kbd>Delete</kbd><span>删除选中顶点</span></div>
                  <div class="shortcut-item"><kbd>Esc</kbd><span>取消当前绘制</span></div>
                  <div class="shortcut-item"><kbd>Alt+拖动</kbd><span>升降立体切盒</span></div>
                  <div class="shortcut-note">实时预览裁剪不修改源成果；如需物理裁切，请在主界面导出真裁剪副本。</div>
                </div>
              </n-popover>
            </div>

            <!-- 形状列表 -->
            <div class="shape-list">
              <div v-if="cropShapes.length === 0" class="shape-empty">
                暂无线框。可使用「保留 / 挖洞」绘制平面区域，或使用「立体盒」精确挖除悬空杂物。
              </div>

              <div
                v-for="shape in cropShapes"
                :key="shape.id"
                class="shape-item"
                :class="{
                  selected: cropDrawing.selectedShapeId.value === shape.id,
                  hidden: shape.visible === false
                }"
                @click="cropDrawing.selectShape(shape.id)"
              >
                <n-tag
                  size="tiny"
                  :type="shapeTagType(shape)"
                  :bordered="false"
                  class="shape-tag"
                  :title="shape.spatial ? '立体切盒（可在右侧切回平面）' : '点击切换保留/挖洞'"
                  @click.stop="!shape.spatial && cropDrawing.setShapeMode(shape.id, shape.mode === 'keep_inside' ? 'cut_inside' : 'keep_inside')"
                >
                  {{ shapeTagLabel(shape) }}
                </n-tag>

                <div class="shape-info">
                  <n-input
                    v-if="editingShapeId === shape.id"
                    v-model:value="editingShapeName"
                    size="tiny"
                    autofocus
                    @click.stop
                    @keyup.enter="commitRenameShape(shape)"
                    @blur="commitRenameShape(shape)"
                  />
                  <span
                    v-else
                    class="shape-name"
                    title="双击重命名"
                    @dblclick.stop="startRenameShape(shape)"
                  >
                    {{ shape.name }}
                  </span>
                  <span class="shape-sub">{{ shapeSubtitle(shape) }}</span>
                </div>

                <div class="shape-actions" @click.stop>
                  <n-button
                    quaternary
                    circle
                    size="tiny"
                    :title="shape.visible === false ? '显示' : '隐藏'"
                    @click="cropDrawing.setShapeVisible(shape.id, shape.visible === false)"
                  >
                    <template #icon>
                      <n-icon size="14">
                        <EyeOffOutline v-if="shape.visible === false" />
                        <EyeOutline v-else />
                      </n-icon>
                    </template>
                  </n-button>
                  <n-button quaternary circle size="tiny" title="定位" @click="focusShape(shape)">
                    <template #icon><n-icon size="14"><LocateOutline /></n-icon></template>
                  </n-button>
                  <n-button
                    quaternary
                    circle
                    size="tiny"
                    type="error"
                    title="删除"
                    @click="cropDrawing.deleteShape(shape.id)"
                  >
                    <template #icon><n-icon size="14"><TrashOutline /></n-icon></template>
                  </n-button>
                </div>
              </div>
            </div>

            <!-- 警告提示 -->
            <n-alert
              v-if="cropWarnings.length > 0"
              type="warning"
              :show-icon="true"
              class="crop-alert"
            >
              <div v-for="(w, i) in cropWarnings" :key="i" class="alert-line">{{ w }}</div>
            </n-alert>
          </div>

          <!-- 底部操作栏 -->
          <div class="drawer-footer">
            <n-button
              type="primary"
              size="small"
              style="flex: 1"
              :loading="cropSaving"
              :disabled="cropShapes.length === 0 || cropSaving"
              @click="saveClipToServer"
            >
              <template #icon><n-icon><SaveOutline /></n-icon></template>
              {{ cropSavedExists ? '覆盖保存' : '保存裁剪' }}
            </n-button>

            <n-dropdown
              trigger="click"
              placement="top-end"
              :options="exportDropdownOptions"
              @select="onSelectExport"
            >
              <n-button size="small" secondary :disabled="cropShapes.length === 0">
                <template #icon><n-icon><DownloadOutline /></n-icon></template>
                导出
              </n-button>
            </n-dropdown>

            <n-popconfirm
              positive-text="确认清除"
              negative-text="取消"
              @positive-click="clearAndDeleteClip"
            >
              <template #trigger>
                <n-button
                  size="small"
                  secondary
                  type="error"
                  :disabled="(cropShapes.length === 0 && !cropSavedExists) || cropSaving"
                  title="清除全部并删除服务端 clip.json"
                >
                  <template #icon><n-icon><TrashOutline /></n-icon></template>
                </n-button>
              </template>
              将清除当前所有线框并删除已保存的 clip.json，还原原始预览效果，是否继续？
            </n-popconfirm>
          </div>
        </aside>
      </transition>

      <!-- ── 3. 右侧选中对象属性检视抽屉 (~272px) ── -->
      <transition name="slide-right">
        <aside v-if="selectedShape && !isRawPreview" class="drawer-right glass-panel">
          <div class="drawer-header">
            <div class="drawer-title">
              <n-tag size="tiny" :type="shapeTagType(selectedShape)" :bordered="false">
                {{ shapeTagLabel(selectedShape) }}
              </n-tag>
              <span>属性检视</span>
            </div>
            <div style="display: flex; align-items: center; gap: 2px">
              <n-button
                quaternary
                circle
                size="tiny"
                type="error"
                title="删除此对象"
                @click="cropDrawing.deleteShape(selectedShape.id)"
              >
                <template #icon><n-icon size="14"><TrashOutline /></n-icon></template>
              </n-button>
              <n-button
                quaternary
                circle
                size="tiny"
                title="关闭检视"
                @click="cropDrawing.selectShape(null)"
              >
                <template #icon><n-icon size="14"><CloseOutline /></n-icon></template>
              </n-button>
            </div>
          </div>

          <div class="drawer-body">
            <!-- 名称 -->
            <div class="field-block">
              <span class="field-label">名称</span>
              <n-input
                v-model:value="inspectorName"
                size="small"
                placeholder="输入裁剪框名称"
                @keyup.enter="commitInspectorName"
                @blur="commitInspectorName"
              >
                <template #prefix><n-icon size="13"><CreateOutline /></n-icon></template>
              </n-input>
            </div>

            <!-- 空间模式切换 -->
            <div class="field-block">
              <span class="field-label">裁剪模式</span>
              <n-radio-group
                size="small"
                :value="selectedShape.spatial ? 'spatial' : 'planar'"
                class="full-radio"
                @update:value="onChangeSpatialMode"
              >
                <n-radio-button value="planar">平面（全高）</n-radio-button>
                <n-radio-button value="spatial">空间（立体）</n-radio-button>
              </n-radio-group>
            </div>

            <!-- 平面框专属信息 -->
            <template v-if="!selectedShape.spatial">
              <div class="field-block">
                <span class="field-label">作用语义</span>
                <n-radio-group
                  size="small"
                  :value="selectedShape.mode"
                  class="full-radio"
                  @update:value="onChangePlanarMode"
                >
                  <n-radio-button value="keep_inside">保留框内</n-radio-button>
                  <n-radio-button value="cut_inside">挖掉框内</n-radio-button>
                </n-radio-group>
              </div>
              <div class="metric-grid">
                <div class="metric-card">
                  <span class="metric-label">顶点数</span>
                  <span class="metric-val">{{ selectedShape.positions?.length || 0 }}</span>
                </div>
                <div class="metric-card">
                  <span class="metric-label">面积</span>
                  <span class="metric-val">{{ (selectedShape.areaSqM || 0).toFixed(1) }} m²</span>
                </div>
              </div>
              <div class="inspector-tip">
                拖拽角点微调轮廓，拖动边中点插点；切换至「空间（立体）」可按高程精确挖除局部悬空物。
              </div>
            </template>

            <!-- 空间立体切盒专属参数 -->
            <template v-else>
              <div class="metric-grid">
                <div class="metric-card">
                  <span class="metric-label">底高 ASL / AGL</span>
                  <span class="metric-val">
                    {{ selectedShape.zRange[0].toFixed(1) }} / {{ selectedAglBottom.toFixed(1) }}m
                  </span>
                </div>
                <div class="metric-card">
                  <span class="metric-label">顶高 ASL / AGL</span>
                  <span class="metric-val">
                    {{ selectedShape.zRange[1].toFixed(1) }} / {{ selectedAglTop.toFixed(1) }}m
                  </span>
                </div>
              </div>

              <div class="dual-input">
                <div class="field-block">
                  <span class="field-label">底高 (m)</span>
                  <n-input-number
                    size="small"
                    :value="inspectorZMin"
                    :step="0.5"
                    :show-button="false"
                    @update:value="onUpdateInspectorZMin"
                  />
                </div>
                <div class="field-block">
                  <span class="field-label">顶高 (m)</span>
                  <n-input-number
                    size="small"
                    :value="inspectorZMax"
                    :step="0.5"
                    :show-button="false"
                    @update:value="onUpdateInspectorZMax"
                  />
                </div>
              </div>

              <div class="field-block">
                <span class="field-label">整体升降 (m)</span>
                <div class="pill-row">
                  <n-button
                    v-for="d in elevatePresets"
                    :key="d"
                    size="tiny"
                    secondary
                    @click="onElevatePreset(d)"
                  >
                    {{ d > 0 ? `+${d}` : d }}
                  </n-button>
                </div>
                <div class="custom-elevate-row">
                  <n-input-number
                    v-model:value="customElevateStep"
                    size="tiny"
                    :step="1"
                    placeholder="步长 m"
                    style="flex: 1"
                  >
                    <template #suffix>m</template>
                  </n-input-number>
                  <n-button size="tiny" type="primary" secondary @click="onApplyCustomElevate">
                    应用
                  </n-button>
                </div>
              </div>

              <template v-if="selectedShape.kind === 'box'">
                <div class="dual-input">
                  <div class="field-block">
                    <span class="field-label">东西长 (m)</span>
                    <n-input-number
                      size="small"
                      :value="inspectorLenM"
                      :min="0.5"
                      :step="0.5"
                      :show-button="false"
                      @update:value="(v) => onUpdateInspectorSize('len', v)"
                    />
                  </div>
                  <div class="field-block">
                    <span class="field-label">南北宽 (m)</span>
                    <n-input-number
                      size="small"
                      :value="inspectorWidM"
                      :min="0.5"
                      :step="0.5"
                      :show-button="false"
                      @update:value="(v) => onUpdateInspectorSize('wid', v)"
                    />
                  </div>
                </div>

                <div class="field-block">
                  <div class="section-head">
                    <span class="field-label">旋转角 (Yaw)</span>
                    <span class="yaw-val">{{ inspectorYawDeg }}°</span>
                  </div>
                  <n-slider
                    :value="inspectorYawDeg"
                    :min="-180"
                    :max="180"
                    :step="1"
                    :tooltip="false"
                    @update:value="onUpdateInspectorYaw"
                  />
                </div>
              </template>
              <div v-else class="metric-grid">
                <div class="metric-card">
                  <span class="metric-label">底面顶点</span>
                  <span class="metric-val">{{ selectedShape.positions?.length || 0 }} 点</span>
                </div>
                <div class="metric-card">
                  <span class="metric-label">柱体高度</span>
                  <span class="metric-val">{{ (selectedShape.zRange[1] - selectedShape.zRange[0]).toFixed(1) }} m</span>
                </div>
              </div>

              <div class="inspector-tip">
                拖顶/底中心圆点调高度，拖角点调水平形状，拖边线平移，<kbd>Alt</kbd>+拖整体升降；右键可删顶点或删框。
              </div>
            </template>

            <n-divider style="margin: 4px 0" />

            <!-- 生效图层开关 -->
            <div class="field-block">
              <span class="field-label">生效图层（全局）</span>
              <div class="target-grid">
                <div class="target-row" :class="{ disabled: !meta?.hasModel }">
                  <span>倾斜模型</span>
                  <n-switch
                    v-model:value="cropTargets.mesh"
                    size="small"
                    :disabled="!meta?.hasModel"
                    @update:value="applyAllLayerClips"
                  />
                </div>
                <div class="target-row" :class="{ disabled: !meta?.hasPointCloud }">
                  <span>点云</span>
                  <n-switch
                    v-model:value="cropTargets.pointCloud"
                    size="small"
                    :disabled="!meta?.hasPointCloud"
                    @update:value="applyAllLayerClips"
                  />
                </div>
                <div class="target-row" :class="{ disabled: !meta?.hasSplat }">
                  <span>高斯泼溅</span>
                  <n-switch
                    v-model:value="cropTargets.splat"
                    size="small"
                    :disabled="!meta?.hasSplat"
                    @update:value="applyAllLayerClips"
                  />
                </div>
                <div class="target-row">
                  <span>地形/底图</span>
                  <n-switch
                    v-model:value="cropTargets.terrain"
                    size="small"
                    @update:value="applyAllLayerClips"
                  />
                </div>
              </div>
              <div v-if="hasVisibleSpatialBoxes" class="sub-hint">
                立体盒不作用于 2.5D 地形与正射 DOM。
              </div>
            </div>

            <!-- 高斯全局 Z 范围 -->
            <div v-if="meta?.hasSplat && cropTargets.splat && cropActive" class="field-block">
              <div class="section-head">
                <span class="field-label">高斯全局高程</span>
                <span class="yaw-val">{{ cropZMin.toFixed(0) }} ~ {{ cropZMax.toFixed(0) }}m</span>
              </div>
              <n-slider
                v-model:value="splatZRangeModel"
                range
                :min="cropZBound.min"
                :max="cropZBound.max"
                :step="0.5"
                :tooltip="false"
              />
            </div>
          </div>
        </aside>
      </transition>

      <!-- ── 右键上下文菜单（删除顶点 / 删除裁剪框） ── -->
      <n-dropdown
        placement="bottom-start"
        trigger="manual"
        :x="ctxMenu.x"
        :y="ctxMenu.y"
        :options="ctxMenuOptions"
        :show="ctxMenu.show"
        :on-clickoutside="() => (ctxMenu.show = false)"
        @select="onSelectCtxMenu"
      />

      <!-- ── 底部提示与声明 ── -->
      <div v-if="showSplat" class="splat-disclaimer">
        高斯泼溅仅供可视化展示 · 不可量测、非测绘成果
      </div>

      <div class="viewer-hint">
        {{ bottomHintText }} · 127.0.0.1
      </div>

      <!-- ── Ion Token 弹窗 ── -->
      <n-modal v-model:show="showTokenModal" preset="card" title="配置 Cesium Ion Token（全球地形）" style="width: 440px">
        <div class="modal-desc">
          全球地形（Cesium World Terrain）需要你自己的 Cesium Ion Access Token。Token 仅保存在本机浏览器 localStorage，不会写入仓库或上传服务器。
        </div>
        <n-input
          v-model:value="tokenInput"
          type="password"
          show-password-on="click"
          placeholder="粘贴 Cesium Ion Token..."
          @keyup.enter="confirmIonToken"
        />
        <div class="modal-actions">
          <n-button size="small" quaternary @click="clearSavedIonToken">清空已存</n-button>
          <n-button size="small" @click="showTokenModal = false">取消</n-button>
          <n-button size="small" type="primary" :disabled="!tokenInput.trim()" @click="confirmIonToken">保存并加载</n-button>
        </div>
      </n-modal>

      <!-- 初始化加载遮罩 -->
      <div v-if="loading" class="loading-pill">
        <n-spin size="small" />
        <span>{{ statusText }}</span>
      </div>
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

/* ── 顶部极简毛玻璃栏 ── */
.top-bar {
  position: fixed;
  top: 12px;
  left: 50%;
  transform: translateX(-50%);
  z-index: 30;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 6px 12px;
  border-radius: 12px;
  background: rgba(24, 24, 28, 0.84);
  backdrop-filter: blur(16px);
  border: 1px solid rgba(255, 255, 255, 0.11);
  box-shadow: 0 10px 30px rgba(0, 0, 0, 0.4);
  max-width: calc(100vw - 24px);
}

.top-group {
  display: flex;
  align-items: center;
  gap: 6px;
}

.brand-title {
  font-size: 13px;
  font-weight: 600;
  color: #f5f5f7;
  letter-spacing: 0.2px;
}

.uuid-tag {
  font-family: Consolas, monospace;
  font-size: 11px;
  color: #98989d;
}

.bar-divider {
  margin: 0 2px;
  height: 16px;
  background-color: rgba(255, 255, 255, 0.14);
}

.status-tag {
  flex-shrink: 0;
  cursor: default;
}

/* ── 弹层与毛玻璃抽屉 ── */
.glass-popover {
  width: 224px;
  padding: 12px;
  border-radius: 10px;
  background: rgba(26, 26, 30, 0.94);
  backdrop-filter: blur(18px);
  border: 1px solid rgba(255, 255, 255, 0.12);
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.48);
  color: #f5f5f7;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.popover-title {
  font-size: 11.5px;
  font-weight: 600;
  color: #98989d;
  margin-bottom: 2px;
}

.layer-row,
.target-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
  color: #e5e5ea;
}

.layer-row.disabled,
.target-row.disabled {
  opacity: 0.42;
}

.glass-panel {
  position: fixed;
  top: 64px;
  z-index: 25;
  display: flex;
  flex-direction: column;
  border-radius: 12px;
  background: rgba(24, 24, 28, 0.88);
  backdrop-filter: blur(18px);
  border: 1px solid rgba(255, 255, 255, 0.11);
  box-shadow: 0 12px 36px rgba(0, 0, 0, 0.46);
  color: #f5f5f7;
  max-height: calc(100vh - 110px);
  overflow: hidden;
}

.drawer-left {
  left: 14px;
  width: 304px;
}

.drawer-right {
  right: 14px;
  width: 272px;
}

.drawer-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  padding: 10px 12px;
  border-bottom: 1px solid rgba(255, 255, 255, 0.08);
}

.drawer-title {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: 13px;
  font-weight: 600;
}

.drawer-body {
  padding: 10px 12px;
  display: flex;
  flex-direction: column;
  gap: 10px;
  overflow-y: auto;
}

.drawer-footer {
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 10px 12px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
}

/* ── 左侧抽屉内部 ── */
.section-block,
.field-block {
  display: flex;
  flex-direction: column;
  gap: 6px;
}

.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.section-label,
.field-label {
  font-size: 11.5px;
  color: #98989d;
}

.draw-btn-grid {
  display: grid;
  grid-template-columns: repeat(2, 1fr);
  gap: 5px;
}

.draw-btn-grid :deep(.n-button) {
  padding: 0 4px;
  font-size: 11px;
}

.drawing-actions {
  display: flex;
  gap: 6px;
}

.tool-row {
  display: flex;
  align-items: center;
  gap: 4px;
  padding-top: 4px;
  border-top: 1px solid rgba(255, 255, 255, 0.06);
}

.shape-list {
  display: flex;
  flex-direction: column;
  gap: 5px;
  max-height: 290px;
  overflow-y: auto;
}

.shape-empty {
  padding: 16px 10px;
  border-radius: 8px;
  border: 1px dashed rgba(255, 255, 255, 0.14);
  font-size: 11.5px;
  line-height: 1.5;
  color: #8e8e93;
  text-align: center;
}

.shape-item {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 6px 8px;
  border-radius: 8px;
  border: 1px solid rgba(255, 255, 255, 0.07);
  background: rgba(255, 255, 255, 0.035);
  cursor: pointer;
  transition: background 0.15s ease, border-color 0.15s ease;
}

.shape-item:hover {
  background: rgba(255, 255, 255, 0.07);
}

.shape-item.selected {
  border-color: rgba(10, 132, 255, 0.72);
  background: rgba(10, 132, 255, 0.13);
}

.shape-item.hidden {
  opacity: 0.5;
}

.shape-tag {
  flex-shrink: 0;
  cursor: pointer;
}

.shape-info {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 1px;
}

.shape-name {
  font-size: 12px;
  font-weight: 500;
  color: #f5f5f7;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.shape-sub {
  font-size: 10.5px;
  color: #98989d;
  font-variant-numeric: tabular-nums;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.shape-actions {
  display: flex;
  align-items: center;
  gap: 1px;
  flex-shrink: 0;
}

.crop-alert {
  font-size: 11px;
  padding: 6px 8px;
}

.alert-line {
  line-height: 1.4;
}

.shortcut-pop {
  width: 230px;
}

.shortcut-item {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 11.5px;
  color: #e5e5ea;
}

.shortcut-pop kbd,
.inspector-tip kbd {
  padding: 1px 5px;
  border-radius: 4px;
  font-family: Consolas, monospace;
  font-size: 10.5px;
  background: rgba(255, 255, 255, 0.1);
  border: 1px solid rgba(255, 255, 255, 0.16);
  color: #f5f5f7;
}

.shortcut-note {
  margin-top: 4px;
  padding-top: 6px;
  border-top: 1px solid rgba(255, 255, 255, 0.08);
  font-size: 10.5px;
  line-height: 1.45;
  color: #8e8e93;
}

/* ── 右侧属性检视 ── */
.full-radio {
  display: flex;
  width: 100%;
}

.full-radio :deep(.n-radio-button) {
  flex: 1;
  text-align: center;
}

.metric-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px;
}

.metric-card {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 6px 8px;
  border-radius: 7px;
  background: rgba(255, 255, 255, 0.045);
  border: 1px solid rgba(255, 255, 255, 0.07);
}

.metric-label {
  font-size: 10px;
  color: #8e8e93;
}

.metric-val {
  font-size: 12px;
  font-weight: 600;
  color: #f5f5f7;
  font-variant-numeric: tabular-nums;
}

.dual-input {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 8px;
}

.pill-row {
  display: grid;
  grid-template-columns: repeat(6, 1fr);
  gap: 4px;
}

.pill-row :deep(.n-button) {
  padding: 0;
  font-size: 10.5px;
  font-variant-numeric: tabular-nums;
}

.custom-elevate-row {
  display: flex;
  align-items: center;
  gap: 6px;
}

.yaw-val {
  font-size: 11px;
  font-weight: 500;
  color: #e5e5ea;
  font-variant-numeric: tabular-nums;
}

.target-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 6px 12px;
}

.sub-hint,
.inspector-tip {
  font-size: 10.5px;
  line-height: 1.45;
  color: #8e8e93;
}

.inspector-tip {
  padding: 6px 8px;
  border-radius: 6px;
  background: rgba(10, 132, 255, 0.09);
  border: 1px solid rgba(10, 132, 255, 0.22);
  color: #b7d7ff;
}

/* ── 底部提示与声明 ── */
.viewer-hint {
  position: fixed;
  bottom: 12px;
  left: 14px;
  z-index: 20;
  padding: 4px 10px;
  border-radius: 8px;
  font-size: 11px;
  background: rgba(24, 24, 28, 0.78);
  color: rgba(245, 245, 247, 0.86);
  border: 1px solid rgba(255, 255, 255, 0.1);
  backdrop-filter: blur(8px);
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

.loading-pill {
  position: fixed;
  top: 50%;
  left: 50%;
  transform: translate(-50%, -50%);
  z-index: 40;
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 18px;
  border-radius: 999px;
  background: rgba(24, 24, 28, 0.88);
  backdrop-filter: blur(12px);
  border: 1px solid rgba(255, 255, 255, 0.12);
  color: #f5f5f7;
  font-size: 12.5px;
}

.modal-desc {
  font-size: 12px;
  color: #98989d;
  margin-bottom: 10px;
  line-height: 1.5;
}

.modal-actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
  margin-top: 14px;
}

/* ── 抽屉滑动动画 ── */
.slide-left-enter-active,
.slide-left-leave-active,
.slide-right-enter-active,
.slide-right-leave-active {
  transition: transform 0.2s cubic-bezier(0.22, 1, 0.36, 1), opacity 0.2s ease;
}

.slide-left-enter-from,
.slide-left-leave-to {
  opacity: 0;
  transform: translateX(-16px);
}

.slide-right-enter-from,
.slide-right-leave-to {
  opacity: 0;
  transform: translateX(16px);
}
</style>
