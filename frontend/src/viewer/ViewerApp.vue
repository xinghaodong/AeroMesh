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
const showOrtho = ref(false)
const terrainMode = ref('none')
const sseOptions = [
  { label: '精细 (8)', value: 8 },
  { label: '标准 (16)', value: 16 },
  { label: '流畅 (24)', value: 24 }
]
const sseIndex = ref(1)

const containerRef = ref(null)
let viewer = null
let meshTileset = null
let pcTileset = null
let orthoLayer = null
let terrainBounds = null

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

function focusTarget(ts) {
  if (!viewer || !ts || !window.Cesium) return
  const Cesium = window.Cesium
  const radius = ts.boundingSphere && ts.boundingSphere.radius > 0 ? ts.boundingSphere.radius : 120
  viewer.zoomTo(ts, new Cesium.HeadingPitchRange(0.0, Cesium.Math.toRadians(-42), radius * 2.2))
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
    if (!meta.value.hasModel && !meta.value.hasPointCloud) {
      throw new Error('该任务尚未生成 3D Tiles 产物')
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
      showPointCloud.value = !meta.value.hasModel
      pcTileset.show = showPointCloud.value
      viewer.scene.primitives.add(pcTileset)
      if (!meta.value.hasModel) focusTarget(pcTileset)
    }

    statusText.value = '已就绪 (KTX2 离线渲染)'
  } catch (err) {
    statusError.value = true
    statusText.value = err?.message || String(err)
  } finally {
    loading.value = false
  }
})

onBeforeUnmount(() => {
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
          <button type="button" class="hud-btn" :disabled="!meta?.hasModel && !meta?.hasPointCloud" @click="focusActive">
            <n-icon size="13"><LocateOutline /></n-icon>
            <span>聚焦</span>
          </button>
          <button type="button" class="hud-btn" :disabled="!meta?.hasModel" @click="cycleSse">
            精度: {{ sseOptions[sseIndex].label }}
          </button>
        </div>

        <span class="hud-status" :class="{ err: statusError }">{{ statusText }}</span>
      </div>

      <div class="viewer-hint">左键旋转 · 右键缩放 · 中键 / Shift+左键平移（127.0.0.1 本地回环离线渲染）</div>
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
</style>
