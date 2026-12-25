<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { darkTheme, zhCN } from 'naive-ui'
import { CubeOutline, LocateOutline } from '@vicons/ionicons5'
import { APP_FONT_FAMILY } from '../theme/fonts'

const loading = ref(true)
const statusText = ref('初始化中...')
const statusError = ref(false)
const meta = ref(null)

const showMesh = ref(true)
const showPointCloud = ref(false)
const showSplat = ref(false)
const showOrtho = ref(false)
const terrainMode = ref('none')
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
let orthoLayer = null
let terrainBounds = null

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
  if (!orbitMode.value || !orbitTarget || !boundCanvas) return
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
  // Disable depthTestAgainstTerrain while the 3D mesh is visible to prevent z-fighting with coplanar DTM/DSM.
  viewer.scene.globe.depthTestAgainstTerrain = terrainMode.value !== 'none' && !showMesh.value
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
    if (terrainMode.value === 'none') {
      viewer.scene.globe.show = true
    }
    statusError.value = false
    statusText.value = '已开启正射影像 (DOM)'
    return
  }
  showOrtho.value = !showOrtho.value
  orthoLayer.show = showOrtho.value
  if (terrainMode.value === 'none') {
    viewer.scene.globe.show = showOrtho.value
  }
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
      viewer.scene.globe.show = showOrtho.value
      terrainMode.value = 'none'
      syncDepthTest()
      statusError.value = false
      statusText.value = showOrtho.value ? '已关闭地形（保留正射影像）' : '已关闭地形叠加'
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
    } else {
      viewer.scene.globe.material = Cesium.Material.fromType('ElevationRamp')
    }
    viewer.scene.globe.show = true
    terrainMode.value = mode
    syncDepthTest()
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
      selectionIndicator: false
    })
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
      if (!meta.value.hasModel) {
        focusTarget(splatTileset, 1.1)
      }
    }

    statusText.value = meta.value.hasSplat && !meta.value.hasModel
      ? '已就绪 (SPZ 高斯离线渲染)'
      : '已就绪 (KTX2 离线渲染)'
  } catch (err) {
    statusError.value = true
    statusText.value = err?.message || String(err)
  } finally {
    loading.value = false
  }
})

onBeforeUnmount(() => {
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

      <div v-if="showSplat" class="splat-disclaimer">
        高斯泼溅仅供可视化展示 · 不可量测、非测绘成果
      </div>

      <div class="viewer-hint">
        {{ orbitMode ? '左键围绕旋转 · 滚轮缩放 · 右键 / Shift+左键平移' : '地图漫游：左键拖动 · 滚轮缩放 · 中键 / Ctrl+左键旋转' }}（127.0.0.1 本地回环离线渲染）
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
</style>
