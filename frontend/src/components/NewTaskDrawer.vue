<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { OptionsOutline } from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'
import AdvancedOptionsDrawer from './AdvancedOptionsDrawer.vue'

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

const overrideCount = computed(() => Object.keys(customOptions.value || {}).length)
const suggestSplit = computed(() => photoCount.value >= 400 && !splitEnabled.value)

function selectPreset(next) {
  if (preset.value === next) return
  // Switching quality tier resets quality overrides while keeping an explicit split toggle.
  const keepSplit = {}
  if (splitEnabled.value) {
    for (const k of ['split', 'split-overlap', 'merge']) {
      if (Object.prototype.hasOwnProperty.call(customOptions.value, k)) {
        keepSplit[k] = customOptions.value[k]
      }
    }
  }
  preset.value = next
  customOptions.value = keepSplit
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

function toggleSplit(enabled) {
  const next = { ...(customOptions.value || {}) }
  if (enabled) {
    const curSplit = Number(effectiveVal('split'))
    if (!Number.isFinite(curSplit) || curSplit <= 0 || curSplit >= 999999) {
      next.split = 250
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
    await scanPhotoCount(picked)
  }
}

watch(
  () => store.showNewTask,
  (open) => {
    if (open) {
      store.loadOptionsCatalog()
    }
  }
)

async function submit(keepOpen) {
  const ok = await store.enqueueTask(taskName.value, photoDir.value, preset.value, customOptions.value)
  if (!ok) return
  taskName.value = ''
  photoDir.value = ''
  photoCount.value = 0
  customOptions.value = {}
  if (!keepOpen) {
    store.showNewTask = false
  }
}

onBeforeUnmount(() => {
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

      <n-alert v-if="suggestSplit" type="warning" :bordered="false" style="margin-bottom: 12px">
        <div class="am-between">
          <span>检测到 {{ photoCount }} 张照片，建议开启分块防爆内存。</span>
          <button type="button" class="am-pill-btn solid-accent" @click="toggleSplit(true)">
            开启分块
          </button>
        </div>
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
              {{ photoCount > 0 ? `已识别 ${photoCount} 张照片` : '支持 JPG / PNG / TIF' }}
            </div>
          </div>
          <div class="am-row-control am-path-control">
            <n-input
              v-model:value="photoDir"
              size="small"
              placeholder="选择照片文件夹..."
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
          <div>
            <div class="am-row-title">大场景分块（Split / Merge）</div>
            <div class="am-row-desc">
              {{ splitEnabled ? '已开启：可自由搭配任意质量档位，防大图 OOM' : '400+ 张大图或低内存机器推荐开启（18 张小图可设 10 / 20m 测试）' }}
            </div>
          </div>
          <n-switch :value="splitEnabled" @update:value="toggleSplit" />
        </div>

        <div v-if="splitEnabled" class="am-split-quick-grid">
          <div class="am-split-field">
            <span class="am-small am-secondary">分片阈值 (张)</span>
            <n-input-number
              size="small"
              :value="Number(effectiveVal('split')) || 250"
              :min="10"
              :max="5000"
              :step="10"
              @update:value="(v) => setCustomOption('split', v)"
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
      </div>

      <div class="am-group-card" style="margin-top: 12px">
        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">高级 ODX 参数</div>
            <div class="am-row-desc">
              {{ overrideCount > 0 ? `已自定义覆盖 ${overrideCount} 项参数` : '滤波、相机模型、裁剪边界、导出格式等全部参数' }}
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
