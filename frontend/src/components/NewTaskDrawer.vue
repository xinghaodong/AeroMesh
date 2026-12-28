<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { OptionsOutline } from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'
import AdvancedOptionsDrawer from './AdvancedOptionsDrawer.vue'
import InfoTip from './InfoTip.vue'

const TIERS = [
  { key: 'fast', label: '极速预览', badge: 'Fast', desc: '仅快速输出 3D Tiles，适合现场快检与低配试跑', color: '#30d158' },
  { key: 'standard', label: '标准三维', badge: 'Standard', desc: '均衡输出 3D Tiles + GLB + DSM/DTM + 正射 DOM', color: '#0a84ff' },
  { key: 'fine', label: '精细三维', badge: 'Fine', desc: '更高点云与网格细节（内存与耗时明显增加）', color: '#7c5cff' }
]

const FALLBACK_DEFAULTS = {
  fast: {
    'feature-quality': 'low',
    'pc-quality': 'lowest',
    'mesh-octree-depth': 9,
    'mesh-size': 150000,
    '3d-tiles-leaf': 64,
    '3d-tiles-max-finest': 6,
    '3d-tiles-max-texture-size': 1024
  },
  standard: {
    'feature-quality': 'medium',
    'pc-quality': 'low',
    'mesh-octree-depth': 10,
    'mesh-size': 300000,
    'orthophoto-resolution': 5,
    'dem-resolution': 5,
    '3d-tiles-leaf': 32,
    '3d-tiles-max-finest': 8,
    '3d-tiles-max-texture-size': 2048
  },
  fine: {
    'feature-quality': 'high',
    'pc-quality': 'medium',
    'mesh-octree-depth': 11,
    'mesh-size': 500000,
    'orthophoto-resolution': 5,
    'dem-resolution': 5,
    '3d-tiles-leaf': 16,
    '3d-tiles-max-finest': 8,
    '3d-tiles-max-texture-size': 2048
  }
}

const store = useAppStore()
const taskName = ref('')
const photoDir = ref('')
const photoCount = ref(0)
const preset = ref('standard')
const customOptions = ref({})
const showAdvanced = ref(false)
const focusOption = ref('')
const estimate = ref(null)
const splitManuallyEdited = ref(false)
const boundaryMeta = ref(null)
const boundaryError = ref('')
const boundaryLoading = ref(false)
let estimateTimer = null
let estimateSeq = 0
let boundarySyncSeq = 0

// Sliding capsule drag state
const trackRef = ref(null)
const isDragging = ref(false)
const dragRatio = ref(1 / 2)

const tierIndex = computed(() => {
  const idx = TIERS.findIndex((t) => t.key === preset.value)
  return idx >= 0 ? idx : 1
})

const currentTier = computed(() => TIERS[tierIndex.value])

const thumbStyle = computed(() => {
  const pct = isDragging.value ? dragRatio.value * 200 : tierIndex.value * 100
  return {
    transform: `translateX(${pct}%)`,
    '--tier-color': currentTier.value.color
  }
})

const activeBase = computed(() => {
  return store.optionsCatalog?.presetDefaults?.[preset.value] || FALLBACK_DEFAULTS[preset.value] || FALLBACK_DEFAULTS.standard
})

function effectiveVal(name) {
  if (Object.prototype.hasOwnProperty.call(customOptions.value || {}, name)) {
    return customOptions.value[name]
  }
  return activeBase.value[name]
}

function isOverridden(name) {
  return Object.prototype.hasOwnProperty.call(customOptions.value || {}, name)
}

function formatVertices(v) {
  const n = Number(v)
  if (!Number.isFinite(n) || n <= 0) return '-'
  return n >= 1000 ? `${Math.round(n / 1000)}k` : String(n)
}

const coreChips = computed(() => {
  const chips = [
    { name: 'feature-quality', label: '特征', value: effectiveVal('feature-quality') || '-' },
    { name: 'pc-quality', label: '点云', value: effectiveVal('pc-quality') || '-' },
    { name: 'mesh-octree-depth', label: '深度', value: effectiveVal('mesh-octree-depth') ?? '-' },
    { name: 'mesh-size', label: '顶点', value: formatVertices(effectiveVal('mesh-size')) },
    { name: '3d-tiles-max-texture-size', label: '贴图', value: effectiveVal('3d-tiles-max-texture-size') ?? 2048 },
    { name: '3d-tiles-leaf', label: '瓦片', value: `${effectiveVal('3d-tiles-leaf') ?? 32}m` },
    { name: '3d-tiles-max-finest', label: '层级', value: `≤${effectiveVal('3d-tiles-max-finest') ?? 8}` }
  ]
  if (preset.value !== 'fast' || isOverridden('orthophoto-resolution') || isOverridden('dem-resolution')) {
    chips.push({ name: 'orthophoto-resolution', label: '正射', value: `${effectiveVal('orthophoto-resolution') ?? 5}cm` })
    chips.push({ name: 'dem-resolution', label: 'DEM', value: `${effectiveVal('dem-resolution') ?? 5}cm` })
  }
  return chips.map((c) => ({ ...c, modified: isOverridden(c.name) }))
})

const splitEnabled = computed(() => {
  const n = Number(effectiveVal('split'))
  return Number.isFinite(n) && n > 0 && n < 999999
})

const opensfmOnlyEnabled = computed({
  get: () => effectiveVal('end-with') === 'opensfm',
  set: (val) => {
    setCustomOption('end-with', val ? 'opensfm' : null)
  }
})

const KEEP_SOURCE_MESH_KEY = 'aeromesh-keep-source-mesh'
const keepSourceMeshEnabled = computed({
  get: () => Boolean(customOptions.value?.[KEEP_SOURCE_MESH_KEY]),
  set: (val) => {
    const next = { ...(customOptions.value || {}) }
    if (val) next[KEEP_SOURCE_MESH_KEY] = true
    else delete next[KEEP_SOURCE_MESH_KEY]
    customOptions.value = next
  }
})

const overrideCount = computed(() => Object.keys(customOptions.value || {}).length)

const optionSpecMap = computed(() => {
  const map = Object.create(null)
  for (const item of store.optionsCatalog?.options || []) {
    map[item.name] = item
  }
  return map
})

function effectiveCatalogVal(name, fallback) {
  if (Object.prototype.hasOwnProperty.call(customOptions.value || {}, name)) {
    return customOptions.value[name]
  }
  if (Object.prototype.hasOwnProperty.call(activeBase.value || {}, name)) {
    return activeBase.value[name]
  }
  if (optionSpecMap.value[name] && optionSpecMap.value[name].defaultValue !== undefined) {
    return optionSpecMap.value[name].defaultValue
  }
  return fallback
}

const boundaryRawValue = computed(() => {
  const raw = customOptions.value?.boundary
  return raw === null || raw === undefined ? '' : String(raw).trim()
})

const hasBoundary = computed(() => boundaryRawValue.value.length > 0)

const effectiveCropValue = computed(() => {
  const n = Number(effectiveCatalogVal('crop', 3))
  return Number.isFinite(n) ? n : 3
})

const effectiveAutoBoundary = computed(() => {
  const v = effectiveCatalogVal('auto-boundary', false)
  return v === true || v === 'true'
})

const hasBoundaryCropConflict = computed(
  () => hasBoundary.value && (effectiveCropValue.value > 0 || effectiveAutoBoundary.value)
)

const boundaryConflictReason = computed(() => {
  const parts = []
  if (effectiveCropValue.value > 0) {
    parts.push(`crop = ${effectiveCropValue.value}（预设默认内缩裁剪）`)
  }
  if (effectiveAutoBoundary.value) {
    parts.push('auto-boundary = true（自动边界裁剪）')
  }
  return parts.join('，且 ')
})

function formatAreaSqM(val) {
  const n = Number(val)
  if (!Number.isFinite(n) || n <= 0) return '0'
  return n >= 10000 ? Math.round(n).toLocaleString('zh-CN') : n.toFixed(1)
}

function formatAreaMu(val) {
  const n = Number(val)
  if (!Number.isFinite(n) || n <= 0) return '0'
  return n.toFixed(2)
}

function selectPreset(next) {
  if (preset.value === next) return
  // 切换质量档位时重置画质覆盖项，但保留显式分块与已导入的建模范围设置。
  const kept = {}
  if (splitEnabled.value) {
    for (const k of ['split', 'split-overlap', 'merge']) {
      if (Object.prototype.hasOwnProperty.call(customOptions.value, k)) {
        kept[k] = customOptions.value[k]
      }
    }
  }
  if (Object.prototype.hasOwnProperty.call(customOptions.value, 'boundary')) {
    for (const k of ['boundary', 'crop', 'auto-boundary']) {
      if (Object.prototype.hasOwnProperty.call(customOptions.value, k)) {
        kept[k] = customOptions.value[k]
      }
    }
  }
  preset.value = next
  customOptions.value = kept
}

async function importBoundaryFile() {
  boundaryError.value = ''
  boundaryLoading.value = true
  try {
    const res = await store.selectAndParseBoundaryFile()
    if (!res?.normalizedGeoJson) return
    boundaryMeta.value = res
    setCustomOption('boundary', res.normalizedGeoJson)
  } catch (err) {
    boundaryError.value = err?.message || String(err)
  } finally {
    boundaryLoading.value = false
  }
}

function clearBoundary() {
  boundarySyncSeq++
  boundaryMeta.value = null
  boundaryError.value = ''
  const next = { ...(customOptions.value || {}) }
  delete next.boundary
  customOptions.value = next
}

function exportBoundaryGeoJSON() {
  const text = boundaryMeta.value?.normalizedGeoJson || boundaryRawValue.value
  if (!text) return
  const blob = new Blob([text], { type: 'application/geo+json;charset=utf-8' })
  const url = URL.createObjectURL(blob)
  const link = document.createElement('a')
  link.href = url
  link.download = 'boundary.geojson'
  document.body.appendChild(link)
  link.click()
  document.body.removeChild(link)
  URL.revokeObjectURL(url)
}

function resolveBoundaryCropConflict() {
  const next = { ...(customOptions.value || {}) }
  next.crop = 0
  next['auto-boundary'] = false
  customOptions.value = next
}

async function syncBoundaryFromCustomOption(raw) {
  const text = raw === null || raw === undefined ? '' : String(raw).trim()
  if (!text) {
    boundarySyncSeq++
    boundaryMeta.value = null
    boundaryError.value = ''
    return
  }
  if (boundaryMeta.value?.normalizedGeoJson === text) {
    boundaryError.value = ''
    return
  }
  const reqId = ++boundarySyncSeq
  try {
    const res = await store.parseBoundaryText(text)
    if (reqId !== boundarySyncSeq) return
    boundaryMeta.value = res
    boundaryError.value = ''
  } catch (err) {
    if (reqId !== boundarySyncSeq) return
    boundaryMeta.value = null
    boundaryError.value = err?.message || String(err)
  }
}

function setCustomOption(name, val) {
  const next = { ...(customOptions.value || {}) }
  const baseVal = activeBase.value[name]
  if (val === null || val === undefined || val === '' || String(val) === String(baseVal ?? '')) {
    delete next[name]
  } else {
    next[name] = val
  }
  customOptions.value = next
}

function onManualSplitChange(val) {
  splitManuallyEdited.value = true
  setCustomOption('split', val)
}

function applyRecommendedSplit() {
  const rec = Number(estimate.value?.recommendedSplit)
  if (!Number.isFinite(rec) || rec <= 0) return
  splitManuallyEdited.value = false
  setCustomOption('split', rec)
}

function toggleSplit(enabled) {
  const next = { ...(customOptions.value || {}) }
  splitManuallyEdited.value = false
  if (enabled) {
    const rec = Number(estimate.value?.recommendedSplit)
    if (Number.isFinite(rec) && rec > 0) {
      next.split = rec
    } else {
      const curSplit = Number(effectiveVal('split'))
      if (!Number.isFinite(curSplit) || curSplit <= 0 || curSplit >= 999999) {
        next.split = 250
      }
    }
    const curOverlap = Number(effectiveVal('split-overlap'))
    if (!Number.isFinite(curOverlap) || curOverlap <= 0) {
      next['split-overlap'] = 150
    }
    if (!next.merge) {
      next.merge = 'all'
    }
  } else {
    delete next.split
    delete next['split-overlap']
    delete next.merge
  }
  customOptions.value = next
}

function openAdvanced(targetOption = '') {
  focusOption.value = targetOption
  showAdvanced.value = true
}

function ratioFromEvent(e) {
  const el = trackRef.value
  if (!el) return 0.5
  const rect = el.getBoundingClientRect()
  if (rect.width <= 0) return 0.5
  const raw = (e.clientX - rect.left) / rect.width
  // Map track width into thumb center positions [0..1]
  return Math.max(0, Math.min(1, (raw - 1 / 6) / (2 / 3)))
}

function indexFromRatio(r) {
  if (r < 0.25) return 0
  if (r > 0.75) return 2
  return 1
}

function onTrackPointerDown(e) {
  if (e.button !== 0 && e.pointerType === 'mouse') return
  isDragging.value = true
  dragRatio.value = ratioFromEvent(e)
  const targetIdx = indexFromRatio(dragRatio.value)
  selectPreset(TIERS[targetIdx].key)
  window.addEventListener('pointermove', onTrackPointerMove)
  window.addEventListener('pointerup', onTrackPointerUp)
}

function onTrackPointerMove(e) {
  if (!isDragging.value) return
  dragRatio.value = ratioFromEvent(e)
  const targetIdx = indexFromRatio(dragRatio.value)
  if (TIERS[targetIdx].key !== preset.value) {
    selectPreset(TIERS[targetIdx].key)
  }
}

function onTrackPointerUp() {
  if (!isDragging.value) return
  isDragging.value = false
  window.removeEventListener('pointermove', onTrackPointerMove)
  window.removeEventListener('pointerup', onTrackPointerUp)
}

async function scanPhotoCount(dir) {
  photoCount.value = dir?.trim() ? await store.countPhotosInDir(dir) : 0
}

async function pickPhotoDir() {
  const picked = await store.pickDirectory(photoDir.value)
  if (picked) {
    photoDir.value = picked
    splitManuallyEdited.value = false
    await scanPhotoCount(picked)
  }
}

function scheduleEstimate() {
  clearTimeout(estimateTimer)
  if (!photoCount.value || photoCount.value <= 0) {
    estimateSeq++
    estimate.value = null
    return
  }
  const reqId = ++estimateSeq
  const snapCount = photoCount.value
  const snapPreset = preset.value
  const snapOpts = { ...(customOptions.value || {}) }
  estimateTimer = setTimeout(async () => {
    const res = await store.estimateTask(snapCount, snapPreset, snapOpts)
    if (reqId !== estimateSeq || photoCount.value <= 0 || !res) return
    estimate.value = res
    const rec = Number(res.recommendedSplit)
    if (splitEnabled.value && !splitManuallyEdited.value && Number.isFinite(rec) && rec > 0) {
      const cur = Number(customOptions.value?.split)
      if (cur !== rec) {
        customOptions.value = { ...(customOptions.value || {}), split: rec }
      }
    }
  }, 150)
}

watch(
  [photoCount, preset, customOptions],
  () => {
    scheduleEstimate()
  },
  { deep: true }
)

watch(
  () => customOptions.value?.boundary,
  (val) => {
    syncBoundaryFromCustomOption(val)
  }
)

watch(
  () => store.droppedFolderEvent,
  (ev) => {
    if (!ev?.dir) return
    photoDir.value = ev.dir
    photoCount.value = Number(ev.count || 0)
    splitManuallyEdited.value = false
    scheduleEstimate()
  }
)

watch(
  () => store.showNewTask,
  (open) => {
    if (open) {
      store.loadOptionsCatalog()
      if (store.droppedFolderEvent?.dir && !photoDir.value) {
        photoDir.value = store.droppedFolderEvent.dir
        photoCount.value = Number(store.droppedFolderEvent.count || 0)
      }
      scheduleEstimate()
    }
  }
)

async function submit(keepOpen) {
  if (boundaryError.value) {
    store.newTaskError = `建模范围校验未通过：${boundaryError.value}`
    return
  }
  const ok = await store.enqueueTask(taskName.value, photoDir.value, preset.value, customOptions.value)
  if (!ok) return
  taskName.value = ''
  photoDir.value = ''
  photoCount.value = 0
  customOptions.value = {}
  boundaryMeta.value = null
  boundaryError.value = ''
  splitManuallyEdited.value = false
  estimate.value = null
  if (!keepOpen) {
    store.showNewTask = false
  }
}

onBeforeUnmount(() => {
  clearTimeout(estimateTimer)
  window.removeEventListener('pointermove', onTrackPointerMove)
  window.removeEventListener('pointerup', onTrackPointerUp)
})
</script>

<template>
  <n-drawer v-model:show="store.showNewTask" :width="530" placement="right">
    <n-drawer-content title="新建三维重建任务">
      <n-alert v-if="store.newTaskError" type="error" :bordered="false" style="margin-bottom: 12px">
        {{ store.newTaskError }}
      </n-alert>


      <div class="am-group-card">
        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">任务名称</div>
            <div class="am-row-desc">留空默认使用文件夹名</div>
          </div>
          <div class="am-row-control">
            <n-input v-model:value="taskName" size="small" placeholder="例如：测区 A-01" />
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">航拍照片目录</div>
            <div class="am-row-desc">
              {{ photoCount > 0 ? `已识别 ${photoCount} 张照片（含子目录）` : '支持拖入文件夹（自动扫描多航线子目录）' }}
            </div>
          </div>
          <div class="am-row-control am-path-control">
            <n-input
              v-model:value="photoDir"
              size="small"
              placeholder="选择或直接拖入照片文件夹..."
              @blur="scanPhotoCount(photoDir)"
            />
            <button type="button" class="am-pill-btn" @click="pickPhotoDir">选择</button>
          </div>
        </div>
      </div>

      <div class="am-section-title" style="margin-top: 14px">建模质量档位（可点击或左右拖动）</div>
      <div class="am-group-card am-card-pad">
        <div
          ref="trackRef"
          class="am-tier-track"
          :class="{ dragging: isDragging }"
          role="slider"
          :aria-valuenow="tierIndex"
          aria-valuemin="0"
          aria-valuemax="2"
          @pointerdown="onTrackPointerDown"
        >
          <div class="am-tier-thumb" :style="thumbStyle"></div>
          <button
            v-for="t in TIERS"
            :key="t.key"
            type="button"
            class="am-tier-stop"
            :class="{ active: preset === t.key }"
            @click.stop="selectPreset(t.key)"
          >
            <span>{{ t.label }}</span>
          </button>
        </div>

        <div class="am-tier-desc-row">
          <span class="am-tier-dot" :style="{ backgroundColor: currentTier.color }"></span>
          <span class="am-small am-secondary">{{ currentTier.desc }}</span>
        </div>

        <div class="am-param-chips">
          <button
            v-for="chip in coreChips"
            :key="chip.name"
            type="button"
            class="am-param-chip"
            :class="{ modified: chip.modified }"
            :title="`点击跳转到高级参数微调 ${chip.name}`"
            @click="openAdvanced(chip.name)"
          >
            <span v-if="chip.modified" class="am-opt-mod-dot"></span>
            <span class="am-param-chip-k">{{ chip.label }}</span>
            <span class="am-param-chip-v am-mono">{{ chip.value }}</span>
          </button>
          <span v-if="preset === 'fast'" class="am-param-chip muted" title="极速预览预设默认不产出正射与 DEM">
            不出正射/DEM
          </span>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between">
          <div style="min-width: 0">
            <div class="am-row-title am-title-with-tip">
              <span>大场景分块(Split / Merge)</span>
              <InfoTip text="按本机内存自动推荐分块阈值，防大图 OOM；开启后可搭配任意质量档位，小图测试可设 10 / 20m。" />
            </div>
            <div class="am-row-desc">
              {{
                splitEnabled
                  ? '已开启，可自由搭配任意质量档位'
                  : (estimate?.recommendedSplitReason || '按本机内存自动推荐分块阈值')
              }}
            </div>
          </div>
          <n-switch :value="splitEnabled" @update:value="toggleSplit" />
        </div>

        <div v-if="splitEnabled" class="am-split-quick-grid">
          <div class="am-split-field">
            <span class="am-small am-secondary">分片阈值 (张)</span>
            <n-input-number
              size="small"
              :value="Number(effectiveVal('split')) || estimate?.recommendedSplit || 250"
              :min="10"
              :max="5000"
              :step="10"
              @update:value="onManualSplitChange"
            />
          </div>
          <div class="am-split-field">
            <span class="am-small am-secondary">重叠半径 (米)</span>
            <n-input-number
              size="small"
              :value="Number(effectiveVal('split-overlap')) || 150"
              :min="10"
              :max="1000"
              :step="10"
              @update:value="(v) => setCustomOption('split-overlap', v)"
            />
          </div>
          <div class="am-split-field">
            <span class="am-small am-secondary">合并范围</span>
            <n-select
              size="small"
              :value="String(effectiveVal('merge') || 'all')"
              :options="[
                { label: 'all（全部）', value: 'all' },
                { label: 'pointcloud', value: 'pointcloud' },
                { label: 'orthophoto', value: 'orthophoto' },
                { label: 'dem', value: 'dem' }
              ]"
              @update:value="(v) => setCustomOption('merge', v)"
            />
          </div>
        </div>
        <div v-if="splitEnabled && estimate?.recommendedSplit > 0" class="am-split-hint-row">
          <span v-if="!splitManuallyEdited" class="am-split-hint">
            {{ estimate.recommendedSplitReason || `已按本机内存自动推荐 ${estimate.recommendedSplit} 张` }}
          </span>
          <span v-else-if="Number(effectiveVal('split')) !== estimate.recommendedSplit" class="am-split-hint">
            当前为手动阈值 ·
            <button type="button" class="am-split-reset-link" @click="applyRecommendedSplit">
              恢复推荐 ({{ estimate.recommendedSplit }})
            </button>
          </span>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between" style="gap: 12px">
          <div style="min-width: 0">
            <div class="am-row-title am-title-with-tip">
              <span>建模范围(可选)</span>
              <InfoTip text="支持单 Polygon 的 GeoJSON 或 KML（WGS84 经纬度），内洞将被忽略；建议比目标区域外扩 10~20 米，避免贴边缺面。" />
            </div>
            <div class="am-row-desc">
              {{
                hasBoundary
                  ? (boundaryMeta?.sourceName ? `已导入：${boundaryMeta.sourceName}` : '已配置自定义 WGS84 边界')
                  : 'GeoJSON / KML（WGS84）'
              }}
            </div>
          </div>
          <div class="am-row-compact" style="flex-shrink: 0">
            <button type="button" class="am-pill-btn" :disabled="boundaryLoading" @click="importBoundaryFile">
              {{ boundaryLoading ? '解析中...' : hasBoundary ? '重新导入' : '导入边界文件' }}
            </button>
            <button v-if="hasBoundary" type="button" class="am-pill-btn" @click="exportBoundaryGeoJSON">
              导出
            </button>
            <button v-if="hasBoundary" type="button" class="am-pill-btn danger" @click="clearBoundary">
              清除
            </button>
          </div>
        </div>

        <n-alert v-if="boundaryError" type="error" :bordered="false" style="margin-top: 10px">
          {{ boundaryError }}
        </n-alert>

        <div v-if="boundaryMeta?.info" class="am-boundary-summary">
          <div class="am-boundary-stats">
            <span>独立顶点：<strong>{{ boundaryMeta.info.vertexCount }}</strong> 个</span>
            <span>
              面积：<strong>{{ formatAreaSqM(boundaryMeta.info.areaSqM) }}</strong> m²
              （约 <strong>{{ formatAreaMu(boundaryMeta.info.areaMu) }}</strong> 亩）
            </span>
          </div>
          <div v-if="boundaryMeta.info.hasInnerRings" class="am-boundary-warn-line">
            提示：检测到多边形内洞，ODX 引擎仅取外环作为建模范围。
          </div>
          <div
            v-for="(w, idx) in boundaryMeta.info.warnings || []"
            :key="idx"
            class="am-boundary-warn-line"
          >
            {{ w }}
          </div>
        </div>

        <div v-if="hasBoundaryCropConflict" class="am-boundary-conflict">
          <div class="am-boundary-conflict-text">
            <strong>检测到裁剪参数冲突：</strong>
            当前 {{ boundaryConflictReason }}。ODX 仅在 <code>crop = 0</code> 时才使用 <code>--boundary</code> 导出
            <code>bounds.gpkg</code>；同时启用会导致两个阶段各自裁剪，而非简单叠加。
          </div>
          <button
            type="button"
            class="am-pill-btn solid-accent"
            style="flex-shrink: 0"
            @click="resolveBoundaryCropConflict"
          >
            设为 crop=0 且关闭自动边界
          </button>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between" style="gap: 12px">
          <div style="min-width: 0">
            <div class="am-row-title am-title-with-tip">
              <span>保留源网格(真裁剪用)</span>
              <InfoTip text="默认关闭以节省约 15%~20% 硬盘；开启后保留 odm_texturing，支持后续导出第三方软件可用的真裁剪 3D Tiles。" />
            </div>
            <div class="am-row-desc">多占约 15%~20% 硬盘</div>
          </div>
          <n-switch v-model:value="keepSourceMeshEnabled" style="flex-shrink: 0" />
        </div>
      </div>

      <div class="am-group-card" style="margin-top: 12px">
        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title am-title-with-tip">
              <span>高级 ODX 参数</span>
              <InfoTip text="可自定义滤波、相机模型、裁剪边界、导出格式等全部 ODX 高级参数。" />
            </div>
            <div class="am-row-desc">
              {{ overrideCount > 0 ? `已覆盖 ${overrideCount} 项` : '全量高级参数' }}
            </div>
          </div>
          <div class="am-row-control am-row-end">
            <button type="button" class="am-pill-btn" @click="openAdvanced('')">
              <n-icon size="13"><OptionsOutline /></n-icon>
              <span>{{ overrideCount > 0 ? `调整 (${overrideCount})` : '配置参数' }}</span>
            </button>
          </div>
        </div>
      </div>

      <div v-if="estimate" class="am-group-card am-card-pad am-estimate-card" style="margin-top: 12px">
        <div class="am-between" style="margin-bottom: 8px">
          <span class="am-row-title">资源与耗时预估</span>
          <span class="am-est-badge" :class="estimate.ramRisk">
            {{ estimate.ramRiskLabel }}
          </span>
        </div>
        <div class="am-est-grid">
          <div class="am-est-item">
            <span class="am-est-k">预计耗时</span>
            <span class="am-est-v">{{ estimate.durationText }}</span>
          </div>
          <div class="am-est-item">
            <span class="am-est-k am-title-with-tip">
              <span>进程峰值内存</span>
              <InfoTip placement="top" max-width="310px">
                <div>仅估算任务进程工作集峰值，不含 Windows 系统及其他常驻软件占用。</div>
                <div v-if="estimate.hostCommitLimitGb > 0" style="margin-top: 4px">
                  物理 {{ estimate.hostRamGb }} GB + 页面文件 {{ estimate.hostPageFileGb }} GB = 提交上限 {{ estimate.hostCommitLimitGb }} GB<template v-if="estimate.hostCommitAvailGb > 0">（当前可用提交约 {{ estimate.hostCommitAvailGb }} GB）</template>
                </div>
              </InfoTip>
            </span>
            <span class="am-est-v">
              {{ estimate.ramPeakMinGb }}~{{ estimate.ramPeakMaxGb }} GB
              <span v-if="estimate.hostRamGb > 0" class="am-secondary">
                / {{ estimate.hostRamGb }} GB<template v-if="estimate.parallelTasks > 1"> ({{ estimate.parallelTasks }}并发)</template>
              </span>
            </span>
          </div>
          <div class="am-est-item">
            <span class="am-est-k">显存参考</span>
            <span class="am-est-v">{{ estimate.vramAdvice }}</span>
          </div>
          <div class="am-est-item">
            <span class="am-est-k">预计磁盘</span>
            <span class="am-est-v">
              <template v-if="estimate.peakDiskMaxGb > 0">
                峰值 {{ estimate.peakDiskMinGb }}~{{ estimate.peakDiskMaxGb }} GB
                <span class="am-secondary">· 成品 {{ estimate.diskMinGb }}~{{ estimate.diskMaxGb }} GB</span>
              </template>
              <template v-else>{{ estimate.diskMinGb }}~{{ estimate.diskMaxGb }} GB</template>
            </span>
          </div>
        </div>
        <div class="am-est-meta">
          <span>预期产出：{{ (estimate.expectedOutputs || []).join(' · ') }}</span>
          <span v-if="estimate.hostGpu"> · 显卡 {{ estimate.hostGpu }}</span>
          <span v-if="estimate.splitActive"> · 预计拆为 {{ estimate.estimatedSubmodels }} 个子模型</span>
          <span v-if="estimate.calibratedSamples > 0">
            · 已结合 {{ estimate.calibratedSamples }} 条本机历史校准（×{{ estimate.calibrationFactor }}）
          </span>
        </div>
        <div v-if="estimate.advice" class="am-est-advice" :class="estimate.ramRisk">
          <span>{{ estimate.advice }}</span>
          <button
            v-if="(estimate.ramRisk === 'danger' || estimate.ramRisk === 'warn') && !splitEnabled && photoCount >= 180"
            type="button"
            class="am-pill-btn solid-accent"
            style="margin-left: 8px; flex-shrink: 0"
            @click="toggleSplit(true)"
          >
            一键分块
          </button>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between">
          <div style="min-width: 0">
            <div class="am-row-title am-title-with-tip">
              <span>仅跑空三(自动衔接高斯)</span>
              <InfoTip text="跳过稠密点云、网格、贴图与正射；空三完成后自动调用高斯扩展包生成 SPZ 3D Tiles。" />
            </div>
            <div class="am-row-desc">省 80%+ 时间，直出 SPZ</div>
          </div>
          <n-switch v-model:value="opensfmOnlyEnabled" size="small" />
        </div>
      </div>

      <div class="am-drawer-actions">
        <button
          type="button"
          class="am-pill-btn solid-accent"
          style="flex: 1; justify-content: center"
          :disabled="!photoDir || !store.isEngineRunning || store.taskSubmitting"
          @click="submit(false)"
        >
          加入队列
        </button>
        <button
          type="button"
          class="am-pill-btn"
          :disabled="!photoDir || !store.isEngineRunning || store.taskSubmitting"
          @click="submit(true)"
        >
          入队并继续添加
        </button>
      </div>
    </n-drawer-content>
  </n-drawer>

  <AdvancedOptionsDrawer
    v-model:show="showAdvanced"
    :preset="preset"
    :focus-option="focusOption"
    v-model:overrides="customOptions"
  />
</template>

<style scoped>
.am-est-badge {
  font-size: 11px;
  font-weight: 600;
  padding: 2px 8px;
  border-radius: 999px;
  line-height: 1.4;
}
.am-est-badge.safe {
  color: #30d158;
  background: rgba(48, 209, 88, 0.14);
}
.am-est-badge.warn {
  color: #ff9f0a;
  background: rgba(255, 159, 10, 0.16);
}
.am-est-badge.danger {
  color: #ff453a;
  background: rgba(255, 69, 58, 0.16);
}
.am-est-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px 12px;
}
.am-est-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}
.am-est-k {
  font-size: 11px;
  color: var(--am-text-tertiary);
}
.am-est-v {
  font-size: 12px;
  font-weight: 500;
  color: var(--am-text-primary);
  line-height: 1.35;
}
.am-est-meta {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--am-border);
  font-size: 11px;
  color: var(--am-text-secondary);
  line-height: 1.5;
}
.am-est-advice {
  margin-top: 8px;
  padding: 7px 9px;
  border-radius: 8px;
  font-size: 11.5px;
  line-height: 1.45;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.am-est-advice.warn {
  color: #ff9f0a;
  background: rgba(255, 159, 10, 0.12);
}
.am-est-advice.danger {
  color: #ff6961;
  background: rgba(255, 69, 58, 0.13);
}
.am-split-hint-row {
  margin-top: 8px;
  line-height: 1.45;
}
.am-split-hint {
  font-size: 11px;
  color: var(--am-text-tertiary);
  line-height: 1.45;
}
.am-split-reset-link {
  border: 0;
  padding: 0;
  background: transparent;
  color: var(--am-accent, #0a84ff);
  font-size: 10.5px;
  cursor: pointer;
}
.am-split-reset-link:hover {
  text-decoration: underline;
}
.am-boundary-summary {
  margin-top: 10px;
  padding: 9px 11px;
  border-radius: 8px;
  background: var(--am-bg-fill);
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.am-boundary-stats {
  display: flex;
  flex-wrap: wrap;
  gap: 8px 16px;
  font-size: 12px;
  color: var(--am-text-primary);
}
.am-boundary-warn-line {
  font-size: 11px;
  color: var(--am-orange);
  line-height: 1.45;
}
.am-title-with-tip {
  display: inline-flex;
  align-items: center;
}
.am-boundary-conflict {
  margin-top: 10px;
  padding: 9px 11px;
  border-radius: 8px;
  background: rgba(255, 159, 10, 0.13);
  border: 1px solid rgba(255, 159, 10, 0.28);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
}
.am-boundary-conflict-text {
  font-size: 11.5px;
  color: var(--am-orange);
  line-height: 1.5;
}
</style>
