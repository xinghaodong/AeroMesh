<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AddOutline,
  CheckmarkOutline,
  ChevronDownOutline,
  CopyOutline,
  CubeOutline,
  FolderOpenOutline
} from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()
const copiedKey = ref('')
const nowMs = ref(Date.now())
const deleteFilesChecked = ref(false)
const removeError = ref('')
const taskBoundary = ref(null)
const taskBoundarySource = ref('')
const taskBoundaryError = ref('')
const showBoundaryModal = ref(false)
const showCropExportModal = ref(false)
const showSplatModal = ref(false)
const cropModalPos = ref({ x: 0, y: 0 })
const splatModalPos = ref({ x: 0, y: 0 })
let modalDragCleanup = null

function stopModalDrag() {
  if (modalDragCleanup) {
    modalDragCleanup()
    modalDragCleanup = null
  }
}

function startModalDrag(e, which) {
  if (e.button !== 0) return
  if (e.target?.closest?.('button, .n-base-close')) return
  const posRef = which === 'splat' ? splatModalPos : cropModalPos
  const cardEl = e.currentTarget?.closest?.('.n-card')
  const rect = cardEl?.getBoundingClientRect()
  const startX = e.clientX
  const startY = e.clientY
  const originX = posRef.value.x
  const originY = posRef.value.y
  const baseLeft = rect ? rect.left - originX : 0
  const baseTop = rect ? rect.top - originY : 0
  const cardW = rect ? rect.width : 0
  const cardH = rect ? rect.height : 0
  const minVisible = 64

  e.preventDefault()
  stopModalDrag()
  const prevCursor = document.body.style.cursor
  const prevUserSelect = document.body.style.userSelect
  document.body.style.cursor = 'grabbing'
  document.body.style.userSelect = 'none'

  const onMove = (ev) => {
    let nextX = originX + (ev.clientX - startX)
    let nextY = originY + (ev.clientY - startY)
    if (cardW > 0 && cardH > 0) {
      const minX = -baseLeft - cardW + minVisible
      const maxX = window.innerWidth - baseLeft - minVisible
      const minY = -baseTop
      const maxY = window.innerHeight - baseTop - 44
      nextX = Math.max(minX, Math.min(maxX, nextX))
      nextY = Math.max(minY, Math.min(maxY, nextY))
    }
    posRef.value = { x: Math.round(nextX), y: Math.round(nextY) }
  }
  const onUp = () => stopModalDrag()
  window.addEventListener('pointermove', onMove)
  window.addEventListener('pointerup', onUp)
  modalDragCleanup = () => {
    window.removeEventListener('pointermove', onMove)
    window.removeEventListener('pointerup', onUp)
    document.body.style.cursor = prevCursor
    document.body.style.userSelect = prevUserSelect
  }
}

watch(showCropExportModal, (open) => {
  if (open) cropModalPos.value = { x: 0, y: 0 }
  else stopModalDrag()
})
watch(showSplatModal, (open) => {
  if (open) splatModalPos.value = { x: 0, y: 0 }
  else stopModalDrag()
})
const cropHistory = ref([])
const cropHistoryLoading = ref(false)
const cropHistoryError = ref('')
const cropHistorySelectedDir = ref('')
const cropHistorySwitching = ref(false)
const cropExportOutName = ref('')
const cropExportPlan = ref(null)
const cropExportLoading = ref(false)
const cropExportError = ref('')
const cropExportProbePlan = ref(null)
const cropExportProbeLines = ref([])
const cropExportProbeLoading = ref(false)
let copyTimer = null
let clockTimer = null
let boundaryLoadSeq = 0
let cropProbeSeq = 0
let cropHistorySeq = 0

const isSelectedCropExporting = computed(() =>
  Boolean(store.selectedTask?.id && store.cropExportRunningMap?.[store.selectedTask.id])
)
const selectedCropExportResult = computed(() =>
  store.selectedTask?.id ? store.cropExportResultMap?.[store.selectedTask.id] || null : null
)
const selectedCropExportError = computed(() =>
  store.selectedTask?.id ? store.cropExportErrorMap?.[store.selectedTask.id] || '' : ''
)
const cropExportSelectedKeys = ref([])
const exactCropKeys = computed(() =>
  (cropExportPlan.value?.items || []).filter((it) => it.status === 'exact').map((it) => it.key)
)

const exportDuplicateState = computed(() => {
  const p = cropExportPlan.value
  if (!p?.clipMatchesLatest || cropExportSelectedKeys.value.length === 0) return 'fresh'
  if (p.sourceSplatNewer && cropExportSelectedKeys.value.includes('splat')) return 'splat_newer'
  const doneSet = new Set(p.latestDoneKeys || [])
  const hasNewKey = cropExportSelectedKeys.value.some((k) => !doneSet.has(k))
  return hasNewKey ? 'partial' : 'same'
})
function cropShortLabel(dirName, nodeUuid) {
  if (!dirName) return ''
  if (nodeUuid && dirName.startsWith(`${nodeUuid}-`)) {
    return dirName.slice(nodeUuid.length + 1)
  }
  return dirName
}
const activeCropLabel = computed(() =>
  cropShortLabel(store.selectedTask?.activeCropDir, store.selectedTask?.nodeUuid)
)
const activeCropEntry = computed(() => {
  const dir = store.selectedTask?.activeCropDir
  if (!dir) return null
  return cropHistory.value.find((it) => it.dirName === dir) || null
})
const activeCropPath = computed(() => activeCropEntry.value?.fullPath || '')
const selectedCropHistoryEntry = computed(
  () => cropHistory.value.find((it) => it.dirName === cropHistorySelectedDir.value) || null
)
function canPreviewCropHistoryEntry(entry) {
  if (!entry) return false
  return Boolean(
    entry.has3DTiles ||
    entry.hasSplat ||
    entry.hasPointCloud ||
    entry.hasOrthoTiles ||
    entry.hasDsmTiles ||
    entry.hasDtmTiles
  )
}
function formatShortTime(ts) {
  if (!ts) return ''
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  const pad = (n) => String(n).padStart(2, '0')
  return `${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}
const cropHistoryOptions = computed(() =>
  cropHistory.value.map((it) => {
    const label = it.shortLabel || cropShortLabel(it.dirName, store.selectedTask?.nodeUuid)
    const time = formatShortTime(it.modTimeMs)
    const size = formatBytesMB(it.exportedBytes)
    const count = `${Number(it.doneCount || 0)}项`
    const suffix = it.isActive ? '（默认）' : ''
    return {
      value: it.dirName,
      label: `${label} · ${time} · ${size} · ${count}${suffix}`
    }
  })
)
async function loadCropHistory(taskId = store.selectedTask?.id, preserveSelection = false) {
  const seq = ++cropHistorySeq
  if (!taskId) {
    cropHistory.value = []
    cropHistorySelectedDir.value = ''
    cropHistoryError.value = ''
    cropHistoryLoading.value = false
    return
  }
  cropHistoryLoading.value = true
  cropHistoryError.value = ''
  try {
    const list = await store.listCropExports(taskId)
    if (seq !== cropHistorySeq) return
    cropHistory.value = Array.isArray(list) ? list : []
    if (preserveSelection && cropHistory.value.some((it) => it.dirName === cropHistorySelectedDir.value)) {
      return
    }
    const active = cropHistory.value.find((it) => it.isActive)
    cropHistorySelectedDir.value = active?.dirName || cropHistory.value[0]?.dirName || ''
  } catch (err) {
    if (seq !== cropHistorySeq) return
    cropHistoryError.value = err?.message || String(err)
  } finally {
    if (seq === cropHistorySeq) {
      cropHistoryLoading.value = false
    }
  }
}
async function handleSetActiveCrop(dirName) {
  const t = store.selectedTask
  if (!t || cropHistorySwitching.value) return
  cropHistorySwitching.value = true
  cropHistoryError.value = ''
  try {
    await store.setActiveCropExport(t.id, dirName || '')
    await loadCropHistory(t.id, true)
  } catch (err) {
    cropHistoryError.value = err?.message || String(err)
  } finally {
    cropHistorySwitching.value = false
  }
}
function handlePrimaryPreview() {
  const t = store.selectedTask
  if (!t) return
  if (t.activeCropDir && activeCropPath.value) {
    store.openRawDirPreview(activeCropPath.value)
    return
  }
  store.openPreview(t.id)
}
function handlePrimaryOpenFolder() {
  const t = store.selectedTask
  if (!t) return
  if (t.activeCropDir && activeCropPath.value) {
    store.openFolder(activeCropPath.value)
    return
  }
  store.openFolder(t.outputDir)
}

function syncSelectedKeysFromPlan(plan, preserveExisting = false) {
  const exact = (plan?.items || []).filter((it) => it.status === 'exact').map((it) => it.key)
  if (!preserveExisting) {
    cropExportSelectedKeys.value = exact
    return
  }
  const kept = cropExportSelectedKeys.value.filter((k) => exact.includes(k))
  cropExportSelectedKeys.value = kept.length > 0 ? kept : exact
}

function toggleCropExportKey(key, checked) {
  const set = new Set(cropExportSelectedKeys.value)
  if (checked) set.add(key)
  else set.delete(key)
  cropExportSelectedKeys.value = Array.from(set)
}

function toggleAllCropExportKeys() {
  if (cropExportSelectedKeys.value.length === exactCropKeys.value.length) {
    cropExportSelectedKeys.value = []
  } else {
    cropExportSelectedKeys.value = [...exactCropKeys.value]
  }
}

const isRemovingSelected = computed(
  () => !!store.selectedTask && store.removingTaskId === store.selectedTask.id
)

watch(
  () => store.selectedTask?.id,
  (taskId) => {
    removeError.value = ''
    showSplatModal.value = false
    cropHistory.value = []
    cropHistorySelectedDir.value = ''
    cropHistoryError.value = ''
    deleteFilesChecked.value = Boolean(store.overview?.config?.deleteOutputOnRemove)
    if (taskId && (store.selectedTask?.activeCropDir || showCropExportModal.value)) {
      loadCropHistory(taskId, false)
    }
  },
  { immediate: true }
)

watch(
  () => store.selectedTask?.activeCropDir,
  (dir) => {
    const taskId = store.selectedTask?.id
    if (taskId && dir) {
      loadCropHistory(taskId, true)
    }
  }
)

watch(
  selectedCropExportResult,
  (res) => {
    const taskId = store.selectedTask?.id
    if (taskId && res?.outputDir) {
      loadCropHistory(taskId, false)
    }
  }
)

function handleRemovePopconfirmShow(show) {
  if (show) {
    removeError.value = ''
    deleteFilesChecked.value = Boolean(store.overview?.config?.deleteOutputOnRemove)
  }
}

async function handleRemoveTask(taskId) {
  removeError.value = ''
  const errMsg = await store.removeTask(taskId, Boolean(store.selectedTask?.outputDir && deleteFilesChecked.value))
  if (errMsg) removeError.value = errMsg
}

const isSelectedRunning = computed(() => store.selectedTask?.status === 'running')

watch(
  isSelectedRunning,
  (active) => {
    if (clockTimer) {
      clearInterval(clockTimer)
      clockTimer = null
    }
    if (active) {
      nowMs.value = Date.now()
      clockTimer = setInterval(() => {
        nowMs.value = Date.now()
      }, 1000)
    }
  },
  { immediate: true }
)

const presetLabel = computed(() => {
  const p = store.selectedTask?.preset
  if (p === 'fast') return '极速预览'
  if (p === 'fine') return '精细三维'
  if (p === 'split') return '大场景分块'
  if (p === 'standard') return '标准三维'
  return '历史导入'
})

watch(
  () => [
    store.selectedTask?.id,
    store.selectedTask?.outputDir,
    store.selectedTask?.customOptions?.boundary
  ],
  async () => {
    const t = store.selectedTask
    const reqId = ++boundaryLoadSeq
    taskBoundary.value = null
    taskBoundarySource.value = ''
    taskBoundaryError.value = ''
    showBoundaryModal.value = false
    if (!t) return

    try {
      if (t.outputDir) {
        const fileRes = await store.readTaskBoundary(t.outputDir)
        if (reqId !== boundaryLoadSeq) return
        if (fileRes?.normalizedGeoJson) {
          taskBoundary.value = fileRes
          taskBoundarySource.value = 'boundary.geojson 文件'
          return
        }
      }
      const rawOpt = t.customOptions?.boundary
      if (rawOpt && String(rawOpt).trim()) {
        const optRes = await store.parseBoundaryText(String(rawOpt))
        if (reqId !== boundaryLoadSeq) return
        if (optRes?.normalizedGeoJson) {
          taskBoundary.value = optRes
          taskBoundarySource.value = '任务参数'
        }
      }
    } catch (err) {
      if (reqId !== boundaryLoadSeq) return
      taskBoundaryError.value = err?.message || String(err)
    }
  },
  { immediate: true }
)

const formattedTaskBoundary = computed(() => {
  const raw = taskBoundary.value?.normalizedGeoJson
  if (!raw) return ''
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
})

function formatBoundaryAreaSqM(val) {
  const n = Number(val)
  if (!Number.isFinite(n) || n <= 0) return '0'
  return n >= 10000 ? Math.round(n).toLocaleString('zh-CN') : n.toFixed(1)
}

function formatBoundaryBBox(bbox) {
  if (!Array.isArray(bbox) || bbox.length !== 4) return '-'
  return bbox.map((n) => Number(n).toFixed(6)).join(', ')
}

function exportTaskBoundary() {
  const text = taskBoundary.value?.normalizedGeoJson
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

const CUSTOM_OPTION_LABELS = {
  'aeromesh-keep-source-mesh': '保留源网格'
}

const customOptionChips = computed(() => {
  const opts = store.selectedTask?.customOptions
  if (!opts || typeof opts !== 'object') return []
  return Object.entries(opts).map(([k, v]) => {
    const label = CUSTOM_OPTION_LABELS[k] || k
    if (k === 'aeromesh-keep-source-mesh' && (v === true || v === 'true')) {
      return label
    }
    return k === 'boundary' ? `${label}=<已设置>` : `${label}=${String(v)}`
  })
})

const artifactItems = computed(() => {
  const t = store.selectedTask
  if (!t) return []
  return [
    { key: '3dtiles', label: '3D Tiles (KTX2)', ok: !!t.has3DTiles, action: () => store.openPreview(t.id), tip: '点击打开浏览器三维预览' },
    { key: 'splat', label: '高斯泼溅 (SPZ)', ok: !!t.hasSplat, action: () => store.openPreview(t.id), tip: '仅可视化展示 · 不可量测，点击打开预览' },
    { key: 'dsm', label: 'DSM', ok: !!t.hasDsm, action: () => store.openFolder(t.outputDir), tip: '点击打开成果目录' },
    { key: 'dtm', label: 'DTM', ok: !!t.hasDtm, action: () => store.openFolder(t.outputDir), tip: '点击打开成果目录' },
    { key: 'dom', label: '正射 DOM', ok: !!t.hasOrthophoto, action: () => store.openFolder(t.outputDir), tip: '点击打开成果目录' },
    { key: 'terrain-dtm', label: '地形 DTM', ok: !!t.hasTerrainDtm, action: () => store.openPreview(t.id), tip: '已切片，点击预览' },
    { key: 'terrain-dsm', label: '地形 DSM', ok: !!t.hasTerrainDsm, action: () => store.openPreview(t.id), tip: '已切片，点击预览' }
  ]
})

const canPreviewTask = computed(() => !!(store.selectedTask?.has3DTiles || store.selectedTask?.hasSplat))

const SPLAT_PRESETS = [
  {
    key: 'fast',
    label: '快速预览',
    desc: '低开销快速验证，适合无独显或小场景试跑',
    totalSteps: 5000,
    maxResolution: 1280,
    shDegree: 0,
    maxSplats: 800000
  },
  {
    key: 'balanced',
    label: '均衡默认',
    desc: '独显推荐，兼顾细节质量、显存与重切耗时',
    totalSteps: 10000,
    maxResolution: 1600,
    shDegree: 3,
    maxSplats: 2000000
  },
  {
    key: 'high',
    label: '高质量展示',
    desc: '更高步数与分辨率，耗时与体积显著增加',
    totalSteps: 20000,
    maxResolution: 1920,
    shDegree: 3,
    maxSplats: 3000000
  }
]

const splatAdvancedOpen = ref(false)
const splatTotalSteps = ref(10000)
const splatMaxResolution = ref(1600)
const splatSHDegree = ref(3)
const splatMaxSplats = ref(2000000)
const splatTightCrop = ref(false)
const splatKeepSourcePly = ref(false)

const splatActivePreset = computed(() => {
  const matched = SPLAT_PRESETS.find(
    (p) =>
      p.totalSteps === Number(splatTotalSteps.value) &&
      p.maxResolution === Number(splatMaxResolution.value) &&
      p.shDegree === Number(splatSHDegree.value) &&
      p.maxSplats === Number(splatMaxSplats.value)
  )
  return matched ? matched.key : 'custom'
})

const splatPresetBadge = computed(() => {
  const found = SPLAT_PRESETS.find((p) => p.key === splatActivePreset.value)
  return found ? found.label : '自定义'
})

const splatParamsSummary = computed(() => {
  const steps = Number(splatTotalSteps.value) || 0
  const res = Number(splatMaxResolution.value) || 0
  const sh = Number.isFinite(Number(splatSHDegree.value)) ? Number(splatSHDegree.value) : 3
  const splats = Number(splatMaxSplats.value) || 0
  return `${steps.toLocaleString('zh-CN')} 步 · ${res}px · SH=${sh} · ${formatSplatsCount(splats)}`
})

function formatSplatsCount(n) {
  const num = Number(n) || 0
  return `${Math.round(num / 1000)}k`
}

function applySplatPreset(presetKey) {
  const p = SPLAT_PRESETS.find((item) => item.key === presetKey)
  if (!p) return
  splatTotalSteps.value = p.totalSteps
  splatMaxResolution.value = p.maxResolution
  splatSHDegree.value = p.shDegree
  splatMaxSplats.value = p.maxSplats
}

function clampInt(val, min, max, fallback) {
  const n = Math.round(Number(val))
  if (!Number.isFinite(n)) return fallback
  return Math.min(max, Math.max(min, n))
}

function openSplatModal() {
  if (splatBtnDisabled.value) return
  applySplatPreset(store.splatToolchain?.hasGpu ? 'balanced' : 'fast')
  splatTightCrop.value = false
  splatKeepSourcePly.value = false
  splatAdvancedOpen.value = false
  showSplatModal.value = true
}

const splatBtnVisible = computed(() => {
  const t = store.selectedTask
  return !!t && (t.status === 'completed' || t.hasOpenSfM || t.hasSplat || t.splatRunning)
})
const splatBtnDisabled = computed(() => {
  const t = store.selectedTask
  if (!t) return true
  if (t.splatRunning) return false
  if (t.isSplit) return true
  if (!t.hasOpenSfM) return true
  if (hasRunningModelingTask.value) return true
  if (!store.splatToolchain?.ready) return true
  return false
})
const splatBtnTooltip = computed(() => {
  const t = store.selectedTask
  if (!t || t.splatRunning) return ''
  if (t.isSplit) return '当前一期仅支持未分块任务生成高斯泼溅'
  if (!t.hasOpenSfM) return '缺少 opensfm/reconstruction.json 或 reference_lla.json'
  if (hasRunningModelingTask.value) return '当前有建模任务正在运行，请等待完成后再生成高斯泼溅'
  if (!store.splatToolchain?.ready) return store.splatToolchain?.message || '未检测到 brush.exe 或 gotiler.exe'
  if (activeCropPath.value) return `从原版重新生成，不影响 ${activeCropLabel.value}`
  return ''
})
const splatNoGpuWarning = computed(() => !store.splatToolchain?.hasGpu)

async function handleGenerateSplat() {
  const t = store.selectedTask
  if (!t) return
  const def = store.splatToolchain?.hasGpu ? SPLAT_PRESETS[1] : SPLAT_PRESETS[0]
  const opts = {
    totalSteps: clampInt(splatTotalSteps.value, 1000, 50000, def.totalSteps),
    maxResolution: clampInt(splatMaxResolution.value, 640, 2560, def.maxResolution),
    shDegree: clampInt(splatSHDegree.value, 0, 3, def.shDegree),
    maxSplats: clampInt(splatMaxSplats.value, 200000, 5000000, def.maxSplats),
    filterPreset: splatTightCrop.value ? 'tight' : 'standard',
    keepSourcePly: splatKeepSourcePly.value,
    force: !!t.hasSplat
  }
  showSplatModal.value = false
  await store.generateSplat(t.id, opts)
}

function formatBytesMB(bytes) {
  const n = Number(bytes) || 0
  if (n <= 0) return '0 MB'
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

function cropItemStatusLabel(item) {
  const status = typeof item === 'string' ? item : item?.status
  switch (status) {
    case 'exact': return '精确裁剪'
    case 'done': return '已完成'
    case 'skipped':
      // 仅含立体盒时 2.5D 栅格不适用，用明确措辞替代含糊的「已跳过」
      if (typeof item === 'object' && String(item?.reason || '').includes('空间立体盒')) return '不参与裁剪'
      return '已跳过'
    case 'failed': return '失败'
    case 'unavailable': return '不可裁剪'
    case 'unsupported': return '暂不支持'
    default: return '无成果'
  }
}

async function openCropExportModal() {
  const t = store.selectedTask
  if (!t || isSelectedCropExporting.value) return
  showCropExportModal.value = true
  cropExportPlan.value = null
  cropExportError.value = ''
  cropExportLoading.value = true
  loadCropHistory(t.id, false)
  try {
    const plan = await store.previewTaskCropExport(t.id, '')
    cropExportPlan.value = plan
    cropExportOutName.value = plan?.suggestedOutName || ''
    syncSelectedKeysFromPlan(plan, false)
  } catch (err) {
    cropExportError.value = err?.message || String(err)
  } finally {
    cropExportLoading.value = false
  }
}

async function refreshCropExportPlan() {
  const t = store.selectedTask
  if (!t) return
  cropExportError.value = ''
  cropExportLoading.value = true
  try {
    const plan = await store.previewTaskCropExport(t.id, cropExportOutName.value)
    cropExportPlan.value = plan
    syncSelectedKeysFromPlan(plan, true)
  } catch (err) {
    cropExportError.value = err?.message || String(err)
  } finally {
    cropExportLoading.value = false
  }
}

async function handleRunCropExport() {
  const t = store.selectedTask
  if (!t || isSelectedCropExporting.value) return
  cropExportError.value = ''
  if (cropExportSelectedKeys.value.length === 0) {
    cropExportError.value = '请至少勾选 1 项要导出的产物'
    return
  }
  try {
    // 关弹窗前先校验目标目录是否已存在，避免弹窗关掉却未真正启动
    const latestPlan = await store.previewTaskCropExport(t.id, cropExportOutName.value)
    cropExportPlan.value = latestPlan
    if (!latestPlan?.hasClip) {
      cropExportError.value = latestPlan?.disabledReason || '未找到 clip.json'
      return
    }
    if (!latestPlan?.canExportAny) {
      cropExportError.value = '当前没有可执行真裁剪的成果'
      return
    }
    if (latestPlan?.outDirExists) {
      cropExportError.value = `导出目录已存在：${latestPlan.outDir}（请更换名称，避免覆盖）`
      return
    }
  } catch (err) {
    cropExportError.value = err?.message || String(err)
    return
  }
  const outName = cropExportOutName.value
  const selectedKeys = [...cropExportSelectedKeys.value]
  showCropExportModal.value = false
  store.startCropExportBackground(t.id, outName, selectedKeys)
}

async function probeCropExportAvailability() {
  const t = store.selectedTask
  const seq = ++cropProbeSeq
  cropExportProbePlan.value = null
  cropExportProbeLines.value = []
  if (!t || !t.outputDir) {
    cropExportProbeLoading.value = false
    cropExportProbeLines.value = ['尚无任务成果目录']
    return
  }
  cropExportProbeLoading.value = true
  try {
    const plan = await store.previewTaskCropExport(t.id, '')
    if (seq !== cropProbeSeq) return
    cropExportProbePlan.value = plan
    if (!plan?.hasClip) {
      cropExportProbeLines.value = [plan?.disabledReason || '未找到 clip.json，请先在三维预览页绘制线框并点击「保存裁剪」']
    } else if (!plan?.canExportAny) {
      const lines = (plan?.items || [])
        .filter((it) => it.status === 'unavailable' || it.status === 'unsupported')
        .map((it) => `• ${it.label}：${it.reason}`)
      cropExportProbeLines.value = lines.length > 0
        ? lines
        : ['当前没有可执行真裁剪的成果（需保留源网格、splat_source.ply 或存在 DOM/DEM）']
    }
  } catch (err) {
    if (seq !== cropProbeSeq) return
    cropExportProbeLines.value = [err?.message || String(err)]
  } finally {
    if (seq === cropProbeSeq) {
      cropExportProbeLoading.value = false
    }
  }
}

const cropExportBtnDisabled = computed(() =>
  cropExportProbeLoading.value || !cropExportProbePlan.value?.hasClip || !cropExportProbePlan.value?.canExportAny
)
const cropExportHasTooltip = computed(() =>
  cropExportProbeLoading.value || cropExportProbeLines.value.length > 0 || Boolean(activeCropPath.value)
)

watch(
  () => [
    store.selectedTask?.id,
    store.selectedTask?.outputDir,
    store.selectedTask?.status,
    store.selectedTask?.hasSplat,
    store.selectedTask?.hasSplatSourcePly,
    store.selectedTask?.hasSourceMesh,
    store.selectedTask?.hasClip
  ],
  () => {
    probeCropExportAvailability()
  },
  { immediate: true }
)

onMounted(() => {
  store.refreshSplatToolchain()
  window.addEventListener('focus', probeCropExportAvailability)
})

const hasDem = computed(() => !!(store.selectedTask?.hasDtm || store.selectedTask?.hasDsm))
const hasAllTerrain = computed(() => {
  const t = store.selectedTask
  if (!t) return false
  if (t.hasDtm && !t.hasTerrainDtm) return false
  if (t.hasDsm && !t.hasTerrainDsm) return false
  return hasDem.value
})
const hasRunningModelingTask = computed(() =>
  store.tasks.some((t) => t.status === 'running' || t.status === 'uploading')
)
const terrainBtnDisabled = computed(
  () => !!store.selectedTask?.terrainSlicing || hasRunningModelingTask.value
)
const terrainBtnTooltip = computed(() => {
  if (store.selectedTask?.terrainSlicing) return '正在生成离线地形切片，请稍候'
  if (hasRunningModelingTask.value) return '当前有建模任务正在运行，请等待完成后再生成地形切片，避免争抢 CPU/内存'
  if (activeCropPath.value) return `更新 ${activeCropLabel.value} 的地形切片`
  return '更新原版的地形切片'
})

const artifactCount = computed(() => artifactItems.value.filter(i => i.ok).length)

function runningStageSummary(task) {
  if (!task) return ''
  if (task.isSplit && task.submodelIndex > 0) {
    const prefix = task.submodelTotal > 0
      ? `分块 ${task.submodelIndex}/${task.submodelTotal}`
      : `分块子模型 #${task.submodelIndex}`
    return task.stage ? `${prefix} · ${task.stage}` : prefix
  }
  return task.stage || '三维重建中'
}

function stateMeta(task) {
  switch (task.status) {
    case 'waiting':
      return { label: '排队等上传', dot: 'var(--am-text-tertiary)' }
    case 'uploading':
      return { label: `上传 ${task.uploadDone}/${task.uploadTotal}`, dot: 'var(--am-accent)' }
    case 'queued':
      return { label: '队列等待中', dot: 'var(--am-orange)' }
    case 'running':
      if (task.progressIndeterminate) {
        return { label: runningStageSummary(task), dot: 'var(--am-accent)' }
      }
      if (task.isSplit && task.submodelTotal > 0 && task.submodelIndex > 0) {
        return { label: `分块 ${task.submodelIndex}/${task.submodelTotal} · ${Math.round(task.progress || 0)}%`, dot: 'var(--am-accent)' }
      }
      return { label: `重建 ${Math.round(task.progress || 0)}%`, dot: 'var(--am-accent)' }
    case 'completed':
      return { label: '已完成', dot: 'var(--am-green)' }
    case 'canceled':
      return { label: '已取消', dot: 'var(--am-text-tertiary)' }
    default:
      return { label: '失败', dot: 'var(--am-red)' }
  }
}

function formatDuration(t) {
  if (!t) return '-'
  // 排队/等待/上传阶段尚未开始建模，不计入执行耗时
  if (['waiting', 'uploading', 'queued'].includes(t.status) && !t.startedAt) {
    return '-'
  }
  // 优先使用实际开始运行的 startedAt；仅对旧版本历史已完成任务回退 createdAt
  const start = t.startedAt || (t.finishedAt && t.status === 'completed' ? t.createdAt : 0)
  if (!start) return '-'
  const end = t.finishedAt || nowMs.value
  const sec = Math.max(0, Math.round((end - start) / 1000))
  if (sec < 60) return `${sec} 秒`
  const min = Math.floor(sec / 60)
  const rem = sec % 60
  if (min < 60) return `${min} 分 ${rem} 秒`
  return `${Math.floor(min / 60)} 小时 ${min % 60} 分`
}

function formatFinishedTime(ts) {
  if (!ts) return ''
  const d = new Date(ts)
  if (Number.isNaN(d.getTime())) return ''
  const pad = n => String(n).padStart(2, '0')
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`
}

async function copyText(key, value) {
  if (!value) return
  try {
    await navigator.clipboard.writeText(value)
    copiedKey.value = key
    clearTimeout(copyTimer)
    copyTimer = setTimeout(() => {
      if (copiedKey.value === key) copiedKey.value = ''
    }, 1500)
  } catch {
    copiedKey.value = ''
  }
}

function openNewTask() {
  store.newTaskError = ''
  store.showNewTask = true
}

onBeforeUnmount(() => {
  stopModalDrag()
  window.removeEventListener('focus', probeCropExportAvailability)
  clearTimeout(copyTimer)
  if (clockTimer) clearInterval(clockTimer)
})
</script>

<template>
  <div class="am-canvas">
    <div v-if="store.selectedTask" class="am-canvas-inner">
      <div class="am-detail-header">
        <div class="am-detail-title-wrap">
          <h2 class="am-detail-title">{{ store.selectedTask.name }}</h2>
          <div class="am-detail-meta">
            <span>{{ presetLabel }}</span>
            <span v-if="store.selectedTask.imagesCount > 0">· {{ store.selectedTask.imagesCount }} 张照片</span>
            <span>· 用时 {{ formatDuration(store.selectedTask) }}</span>
            <span v-if="store.selectedTask.finishedAt">· 完成于 {{ formatFinishedTime(store.selectedTask.finishedAt) }}</span>
            <span class="am-detail-uuid am-mono">
              · {{ store.selectedTask.nodeUuid || store.selectedTask.id }}
              <button
                type="button"
                class="am-inline-copy"
                :class="{ copied: copiedKey === 'id' }"
                :title="copiedKey === 'id' ? '已复制任务 ID' : '复制任务 ID'"
                @click="copyText('id', store.selectedTask.nodeUuid || store.selectedTask.id)"
              >
                <n-icon size="12">
                  <CheckmarkOutline v-if="copiedKey === 'id'" />
                  <CopyOutline v-else />
                </n-icon>
              </button>
            </span>
          </div>
        </div>
        <div class="am-status-pill">
          <span class="am-dot" :style="{ backgroundColor: stateMeta(store.selectedTask).dot }"></span>
          <span>{{ stateMeta(store.selectedTask).label }}</span>
        </div>
      </div>

      <div class="am-summary-grid">
        <div class="am-stat-card">
          <div class="am-stat-label">建模预设</div>
          <div class="am-stat-value">{{ presetLabel }}</div>
        </div>
        <div class="am-stat-card">
          <div class="am-stat-label">航拍照片</div>
          <div class="am-stat-value">{{ store.selectedTask.imagesCount > 0 ? `${store.selectedTask.imagesCount} 张` : '-' }}</div>
        </div>
        <div class="am-stat-card">
          <div class="am-stat-label">总耗时</div>
          <div class="am-stat-value">{{ formatDuration(store.selectedTask) }}</div>
        </div>
        <div class="am-stat-card">
          <div class="am-stat-label">已产出成果</div>
          <div class="am-stat-value">{{ artifactCount }} / {{ artifactItems.length }}</div>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between">
          <span class="am-row-title">
            执行进度
            <span v-if="store.selectedTask.status === 'running'" class="am-small am-secondary" style="margin-left: 8px; font-weight: 400">
              当前阶段：{{ runningStageSummary(store.selectedTask) }}
            </span>
          </span>
          <span class="am-small am-secondary">
            <template v-if="store.selectedTask.status === 'uploading'">
              正在流式上传 {{ store.selectedTask.uploadDone }} / {{ store.selectedTask.uploadTotal }}
            </template>
            <template v-else-if="store.selectedTask.status === 'waiting'">
              等待前序上传完成后入队
            </template>
            <template v-else-if="store.selectedTask.status === 'queued'">
              已入引擎队列，等待空闲槽位
            </template>
            <template v-else-if="store.selectedTask.status === 'running' && store.selectedTask.progressIndeterminate">
              块内约 {{ Math.round(store.selectedTask.submodelProgress || 0) }}%
            </template>
            <template v-else-if="store.selectedTask.status === 'running' && store.selectedTask.isSplit && store.selectedTask.submodelIndex > 0 && store.selectedTask.submodelProgress > 0">
              {{ (store.selectedTask.progress || 0).toFixed(1) }}%（块内 {{ Math.round(store.selectedTask.submodelProgress) }}%）
            </template>
            <template v-else>
              {{ (store.selectedTask.progress || 0).toFixed(1) }}%
            </template>
          </span>
        </div>
        <n-progress
          type="line"
          :show-indicator="false"
          :height="6"
          :processing="store.selectedTask.status === 'running'"
          :percentage="store.selectedTask.status === 'running' && store.selectedTask.progressIndeterminate ? Math.max(8, Math.round(store.selectedTask.submodelProgress || 0)) : Math.round(store.selectedTask.progress || 0)"
          :status="store.selectedTask.status === 'failed' ? 'error' : store.selectedTask.status === 'completed' ? 'success' : 'info'"
          style="margin-top: 8px"
        />
        <div v-if="store.selectedTask.status === 'running' && store.selectedTask.stageDetail" class="am-small am-secondary" style="margin-top: 6px">
          {{ store.selectedTask.stageDetail }}
        </div>
        <div v-if="store.selectedTask.error" class="am-err-text">{{ store.selectedTask.error }}</div>
        <div v-if="store.selectedTask.terrainError" class="am-err-text">地形切片失败：{{ store.selectedTask.terrainError }}</div>
        <div v-if="store.selectedTask.splatError" class="am-err-text">高斯泼溅：{{ store.selectedTask.splatError }}</div>
        <div v-if="removeError" class="am-err-text">{{ removeError }}</div>
        <div v-if="cropHistoryError && !showCropExportModal" class="am-err-text">裁剪版本：{{ cropHistoryError }}</div>
      </div>

      <div v-if="store.selectedTask.activeCropDir" class="am-active-crop-banner">
        <div class="am-row-compact" style="gap: 8px; min-width: 0; flex-wrap: wrap">
          <span class="am-chip ok">当前主版本</span>
          <span class="am-mono am-small">{{ activeCropLabel }}</span>
          <span v-if="!cropHistoryLoading && !activeCropPath" class="am-small" style="color: var(--am-orange)">
            （目录未找到，预览/打开暂回退原版）
          </span>
        </div>
        <div class="am-row-compact" style="gap: 6px; flex-shrink: 0">
          <button
            type="button"
            class="am-pill-btn"
            :disabled="!canPreviewTask"
            title="打开原版任务预览以重新绘制 clip.json 裁剪框"
            @click="store.openPreview(store.selectedTask.id)"
          >
            原版预览/画框
          </button>
          <n-popconfirm
            placement="top-end"
            positive-text="确认切换"
            negative-text="取消"
            :positive-button-props="{ size: 'tiny' }"
            :negative-button-props="{ size: 'tiny' }"
            @positive-click="handleSetActiveCrop('')"
          >
            <template #trigger>
              <button
                type="button"
                class="am-pill-btn"
                :disabled="cropHistorySwitching"
              >
                恢复原版
              </button>
            </template>
            <div style="max-width: 300px; font-size: 12px; line-height: 1.5">
              仅切换回原版预览与目录，不会删除裁剪副本 {{ activeCropLabel }}，随时可在「导出裁剪副本」中重新设为默认。
            </div>
          </n-popconfirm>
        </div>
      </div>

      <div class="am-action-bar">
        <button
          type="button"
          class="am-pill-btn"
          :class="{ 'solid-accent': canPreviewTask }"
          :disabled="!canPreviewTask && !activeCropPath"
          @click="handlePrimaryPreview"
        >
          <n-icon size="13"><CubeOutline /></n-icon>
          <span>浏览器三维预览</span>
        </button>

        <button
          type="button"
          class="am-pill-btn"
          :class="{ 'solid-accent': !canPreviewTask && !activeCropPath && !!store.selectedTask.outputDir }"
          :disabled="!store.selectedTask.outputDir && !activeCropPath"
          @click="handlePrimaryOpenFolder"
        >
          <n-icon size="13"><FolderOpenOutline /></n-icon>
          <span>打开产物目录</span>
        </button>

        <n-tooltip v-if="hasDem" :disabled="!terrainBtnTooltip" placement="top">
          <template #trigger>
            <span style="display: inline-flex">
              <button
                type="button"
                class="am-pill-btn"
                :disabled="terrainBtnDisabled"
                @click="store.generateTerrain(store.selectedTask.id, hasAllTerrain)"
              >
                <span>{{ store.selectedTask.terrainSlicing ? '地形切片中...' : hasAllTerrain ? '重切地形' : '生成地形切片' }}</span>
              </button>
            </span>
          </template>
          {{ terrainBtnTooltip }}
        </n-tooltip>

        <button
          v-if="store.selectedTask.splatRunning"
          type="button"
          class="am-pill-btn danger"
          @click="store.cancelSplat(store.selectedTask.id)"
        >
          <span class="am-spin"></span>
          <span>取消高斯</span>
        </button>
        <n-tooltip v-else-if="splatBtnVisible" :disabled="!splatBtnTooltip" placement="top">
          <template #trigger>
            <span style="display: inline-flex">
              <button
                type="button"
                class="am-pill-btn"
                :disabled="splatBtnDisabled"
                @click="openSplatModal"
              >
                <span>{{ store.selectedTask.hasSplat ? '重做高斯泼溅' : '生成高斯泼溅' }}</span>
              </button>
            </span>
          </template>
          {{ splatBtnTooltip }}
        </n-tooltip>

        <button
          v-if="isSelectedCropExporting"
          type="button"
          class="am-pill-btn danger"
          title="后台正在导出真裁剪副本，点击取消并清理临时目录"
          @click="store.cancelCropExport(store.selectedTask.id)"
        >
          <span class="am-spin"></span>
          <span>取消裁剪导出</span>
        </button>
        <n-tooltip
          v-else-if="store.selectedTask.outputDir && (store.selectedTask.hasClip || store.selectedTask.hasSplat || store.selectedTask.hasOrthophoto || store.selectedTask.hasDsm || store.selectedTask.hasDtm)"
          :disabled="!cropExportHasTooltip"
          placement="top"
          style="max-width: 340px"
        >
          <template #trigger>
            <span style="display: inline-flex">
              <button
                type="button"
                class="am-pill-btn"
                :disabled="cropExportBtnDisabled"
                @click="openCropExportModal"
              >
                导出裁剪副本
              </button>
            </span>
          </template>
          <div style="white-space: normal; word-break: break-word; line-height: 1.5; font-size: 12px">
            <template v-if="cropExportProbeLoading">正在检测裁剪配置与可导出成果...</template>
            <template v-else>
              <div v-if="activeCropPath" style="margin-bottom: 4px; color: var(--am-accent)">
                从原版导出新副本，不影响 {{ activeCropLabel }}
              </div>
              <div v-for="(line, idx) in cropExportProbeLines" :key="idx">{{ line }}</div>
            </template>
          </div>
        </n-tooltip>

        <span class="am-action-spacer"></span>

        <n-popconfirm
          v-if="['waiting', 'uploading', 'queued', 'running'].includes(store.selectedTask.status)"
          placement="top-end"
          positive-text="确认取消"
          negative-text="继续执行"
          :positive-button-props="{ type: 'error', size: 'tiny' }"
          :negative-button-props="{ size: 'tiny' }"
          @positive-click="store.cancelTask(store.selectedTask.id)"
        >
          <template #trigger>
            <button type="button" class="am-pill-btn danger">
              取消任务
            </button>
          </template>
          确认取消正在进行的任务「{{ store.selectedTask.name }}」？
        </n-popconfirm>

        <n-popconfirm
          v-else
          placement="top-end"
          :positive-text="store.selectedTask.outputDir && deleteFilesChecked ? '确认删除' : '确认移出'"
          negative-text="取消"
          :positive-button-props="{ type: 'error', size: 'tiny' }"
          :negative-button-props="{ size: 'tiny' }"
          @update:show="handleRemovePopconfirmShow"
          @positive-click="handleRemoveTask(store.selectedTask.id)"
        >
          <template #trigger>
            <button type="button" class="am-pill-btn danger" :disabled="isRemovingSelected">
              <span v-if="isRemovingSelected" class="am-spin"></span>
              <span>{{ isRemovingSelected ? '删除中...' : '移出列表' }}</span>
            </button>
          </template>
          <div>
            <div>确认将「{{ store.selectedTask.name }}」移出列表？</div>
            <div v-if="store.selectedTask.outputDir" class="am-popconfirm-delete-opt">
              <n-checkbox v-model:checked="deleteFilesChecked" size="small">
                同时删除磁盘成果目录（不可恢复）
              </n-checkbox>
              <div class="am-popconfirm-hint" :class="{ danger: deleteFilesChecked }">
                {{ deleteFilesChecked ? '将永久删除成果目录，但绝不会删除原始航拍照片。' : '仅移出任务列表，保留磁盘上的成果文件。' }}
              </div>
            </div>
          </div>
        </n-popconfirm>
      </div>

      <div class="am-section-title" style="margin-top: 18px">任务路径与产出清单</div>
      <div class="am-group-card">
        <div class="am-detail-kv-row">
          <span class="am-detail-kv-label">成果目录</span>
          <div class="am-detail-kv-value">
            <span class="am-mono am-path-text" :title="activeCropPath || store.selectedTask.outputDir || ''">
              {{ activeCropPath || store.selectedTask.outputDir || '待上传后分配' }}
            </span>
            <button
              v-if="activeCropPath || store.selectedTask.outputDir"
              type="button"
              class="am-inline-copy"
              :class="{ copied: copiedKey === 'outputDir' }"
              :title="copiedKey === 'outputDir' ? '已复制路径' : '复制成果目录路径'"
              @click="copyText('outputDir', activeCropPath || store.selectedTask.outputDir)"
            >
              <n-icon size="13">
                <CheckmarkOutline v-if="copiedKey === 'outputDir'" />
                <CopyOutline v-else />
              </n-icon>
            </button>
          </div>
        </div>
        <template v-if="activeCropPath && store.selectedTask.outputDir">
          <div class="am-divider"></div>
          <div class="am-detail-kv-row">
            <span class="am-detail-kv-label">原版源目录</span>
            <div class="am-detail-kv-value">
              <span class="am-mono am-path-text" :title="store.selectedTask.outputDir">
                {{ store.selectedTask.outputDir }}
              </span>
              <button
                type="button"
                class="am-inline-copy"
                :class="{ copied: copiedKey === 'sourceOutputDir' }"
                :title="copiedKey === 'sourceOutputDir' ? '已复制路径' : '复制原版源目录路径'"
                @click="copyText('sourceOutputDir', store.selectedTask.outputDir)"
              >
                <n-icon size="13">
                  <CheckmarkOutline v-if="copiedKey === 'sourceOutputDir'" />
                  <CopyOutline v-else />
                </n-icon>
              </button>
            </div>
          </div>
        </template>
        <div class="am-divider"></div>
        <template v-if="store.selectedTask.photoDir">
          <div class="am-detail-kv-row">
            <span class="am-detail-kv-label">原始照片</span>
            <div class="am-detail-kv-value">
              <span class="am-mono am-path-text" :title="store.selectedTask.photoDir">
                {{ store.selectedTask.photoDir }}
              </span>
              <button
                type="button"
                class="am-inline-copy"
                :class="{ copied: copiedKey === 'photoDir' }"
                :title="copiedKey === 'photoDir' ? '已复制路径' : '复制原始照片路径'"
                @click="copyText('photoDir', store.selectedTask.photoDir)"
              >
                <n-icon size="13">
                  <CheckmarkOutline v-if="copiedKey === 'photoDir'" />
                  <CopyOutline v-else />
                </n-icon>
              </button>
            </div>
          </div>
          <div class="am-divider"></div>
        </template>
        <div class="am-detail-kv-row">
          <span class="am-detail-kv-label">已产出成果</span>
          <div class="am-detail-kv-value">
            <div class="am-artifact-row">
              <button
                v-for="item in artifactItems"
                :key="item.key"
                type="button"
                class="am-chip"
                :class="{ ok: item.ok, clickable: item.ok }"
                :disabled="!item.ok"
                :title="item.ok ? item.tip : '未生成'"
                @click="item.ok && item.action()"
              >
                {{ item.label }}
              </button>
            </div>
          </div>
        </div>
        <template v-if="taskBoundary || taskBoundaryError">
          <div class="am-divider"></div>
          <div class="am-detail-kv-row">
            <span class="am-detail-kv-label">建模范围</span>
            <div class="am-detail-kv-value" style="justify-content: space-between; flex-wrap: wrap; gap: 8px">
              <template v-if="taskBoundary?.info">
                <div class="am-row-compact" style="flex-wrap: wrap; gap: 6px">
                  <span class="am-chip ok">{{ taskBoundarySource }}</span>
                  <span class="am-small">
                    {{ taskBoundary.info.vertexCount }} 顶点 · {{ formatBoundaryAreaSqM(taskBoundary.info.areaSqM) }} m²
                    （{{ Number(taskBoundary.info.areaMu || 0).toFixed(2) }} 亩）
                  </span>
                  <span v-if="taskBoundary.info.hasInnerRings" class="am-small" style="color: var(--am-orange)">
                    含内洞（引擎仅取外环）
                  </span>
                </div>
                <div class="am-row-compact" style="gap: 6px">
                  <button type="button" class="am-pill-btn" @click="showBoundaryModal = true">
                    查看摘要
                  </button>
                  <button type="button" class="am-pill-btn" @click="exportTaskBoundary">
                    导出复用
                  </button>
                </div>
              </template>
              <span v-else class="am-small" style="color: var(--am-red)">
                边界文件解析失败：{{ taskBoundaryError }}
              </span>
            </div>
          </div>
        </template>
        <template v-if="customOptionChips.length > 0">
          <div class="am-divider"></div>
          <div class="am-detail-kv-row">
            <span class="am-detail-kv-label">自定义参数</span>
            <div class="am-detail-kv-value">
              <div class="am-artifact-row">
                <span v-for="chip in customOptionChips" :key="chip" class="am-chip ok am-mono">{{ chip }}</span>
              </div>
            </div>
          </div>
        </template>
      </div>
    </div>

    <div v-else class="am-empty-canvas">
      <div class="am-group-card am-empty-card">
        <n-icon size="28" color="var(--am-accent)"><CubeOutline /></n-icon>
        <div class="am-empty-title">准备开始三维重建</div>
        <div class="am-row-desc">
          支持一次连续添加多个航拍目录到队列，按本机 CPU 与内存自动规划并发及线程
        </div>
        <div class="am-action-bar" style="justify-content: center; margin-top: 14px">
          <button
            type="button"
            class="am-pill-btn solid-accent"
            :disabled="!store.isEngineRunning"
            @click="openNewTask"
          >
            <n-icon size="13"><AddOutline /></n-icon>
            <span>{{ store.isEngineRunning ? '新建重建任务' : '请先安装引擎' }}</span>
          </button>
          <button
            v-if="!store.overview?.discoveredRoot"
            type="button"
            class="am-pill-btn"
            @click="store.showEngineManager = true"
          >
            获取 / 导入引擎
          </button>
        </div>
      </div>
    </div>
    <n-modal
      v-model:show="showBoundaryModal"
      preset="card"
      title="建模范围（WGS84 GeoJSON）"
      style="width: 620px; max-width: 92vw"
      :bordered="false"
    >
      <div v-if="taskBoundary?.info" class="am-boundary-modal-body">
        <div class="am-boundary-modal-grid">
          <div class="am-stat-card">
            <div class="am-stat-label">独立顶点数</div>
            <div class="am-stat-value">{{ taskBoundary.info.vertexCount }} 个</div>
          </div>
          <div class="am-stat-card">
            <div class="am-stat-label">面积</div>
            <div class="am-stat-value">
              {{ formatBoundaryAreaSqM(taskBoundary.info.areaSqM) }} m²
              <span class="am-small am-secondary" style="font-weight: 400">
                （{{ Number(taskBoundary.info.areaMu || 0).toFixed(2) }} 亩）
              </span>
            </div>
          </div>
        </div>
        <div class="am-small am-secondary" style="margin-top: 10px">
          <div>来源：{{ taskBoundarySource }}</div>
          <div class="am-mono">外包盒 [minLon, minLat, maxLon, maxLat]：{{ formatBoundaryBBox(taskBoundary.info.bbox) }}</div>
          <div v-if="taskBoundary.info.hasInnerRings" style="color: var(--am-orange); margin-top: 4px">
            提示：该边界含内洞，ODX 建模仅取外环。
          </div>
        </div>
        <pre class="am-boundary-json am-mono">{{ formattedTaskBoundary }}</pre>
        <div class="am-row-compact" style="justify-content: flex-end; margin-top: 12px; gap: 8px">
          <button type="button" class="am-pill-btn" @click="copyText('boundaryJson', taskBoundary.normalizedGeoJson)">
            {{ copiedKey === 'boundaryJson' ? '已复制' : '复制 GeoJSON' }}
          </button>
          <button type="button" class="am-pill-btn solid-accent" @click="exportTaskBoundary">
            导出 boundary.geojson
          </button>
        </div>
      </div>
    </n-modal>

    <n-modal
      v-model:show="showCropExportModal"
      preset="card"
      :style="{
        width: '640px',
        maxWidth: '92vw',
        maxHeight: '88vh',
        transform: `translate(${cropModalPos.x}px, ${cropModalPos.y}px)`
      }"
      :content-style="{
        display: 'flex',
        flexDirection: 'column',
        maxHeight: 'calc(88vh - 58px)',
        overflow: 'hidden'
      }"
      :bordered="false"
    >
      <template #header>
        <div
          class="am-modal-drag-header"
          title="按住拖动可移动弹窗位置"
          @pointerdown="startModalDrag($event, 'crop')"
        >
          导出真裁剪副本（-cropped）
        </div>
      </template>
      <div style="font-size: 12px; line-height: 1.55; display: flex; flex-direction: column; min-height: 0; overflow: hidden">
        <div class="am-secondary" style="margin-bottom: 10px">
          原任务成果目录只读不改；在同级新建独立目录并原子写入，失败或取消自动清理临时文件。
        </div>
        <div v-if="cropExportLoading" class="am-secondary" style="padding: 12px 0">正在读取 clip.json 与评估成果...</div>
        <n-alert v-if="cropExportError || selectedCropExportError" type="error" :bordered="false" style="margin-bottom: 10px">
          {{ cropExportError || selectedCropExportError }}
        </n-alert>

        <div class="am-crop-history-box">
          <div class="am-row-compact" style="justify-content: space-between; margin-bottom: 6px">
            <span class="am-small" style="font-weight: 600">
              历史裁剪副本
              <span v-if="cropHistory.length > 0" class="am-secondary" style="font-weight: 400">
                （{{ cropHistory.length }} 个）
              </span>
            </span>
            <button
              type="button"
              class="am-pill-btn"
              style="padding: 2px 8px; height: 22px; font-size: 11px"
              :disabled="cropHistoryLoading"
              @click="loadCropHistory(store.selectedTask?.id, true)"
            >
              {{ cropHistoryLoading ? '刷新中...' : '刷新' }}
            </button>
          </div>
          <div v-if="cropHistoryError" class="am-small" style="color: var(--am-red); margin-bottom: 6px">
            {{ cropHistoryError }}
          </div>
          <div v-if="cropHistoryLoading && cropHistory.length === 0" class="am-small am-secondary">
            正在扫描历史裁剪副本...
          </div>
          <div v-else-if="cropHistory.length === 0" class="am-small am-secondary">
            暂无历史裁剪副本
          </div>
          <template v-else>
            <n-select
              v-model:value="cropHistorySelectedDir"
              :options="cropHistoryOptions"
              size="small"
              placeholder="选择历史裁剪副本"
            />
            <div class="am-row-compact" style="justify-content: flex-end; margin-top: 8px; gap: 6px; flex-wrap: wrap">
              <button
                type="button"
                class="am-pill-btn"
                :disabled="!selectedCropHistoryEntry || !canPreviewCropHistoryEntry(selectedCropHistoryEntry)"
                title="以纯原始模式（不叠加 clip.json、无橙线）预览所选副本"
                @click="selectedCropHistoryEntry && store.openRawDirPreview(selectedCropHistoryEntry.fullPath)"
              >
                预览此副本
              </button>
              <button
                type="button"
                class="am-pill-btn"
                :disabled="!selectedCropHistoryEntry"
                @click="selectedCropHistoryEntry && store.openFolder(selectedCropHistoryEntry.fullPath)"
              >
                打开目录
              </button>
              <button
                v-if="selectedCropHistoryEntry?.isActive"
                type="button"
                class="am-pill-btn"
                :disabled="cropHistorySwitching"
                @click="handleSetActiveCrop('')"
              >
                恢复原版
              </button>
              <button
                v-else
                type="button"
                class="am-pill-btn solid-accent"
                :disabled="!selectedCropHistoryEntry || cropHistorySwitching"
                @click="selectedCropHistoryEntry && handleSetActiveCrop(selectedCropHistoryEntry.dirName)"
              >
                设为默认
              </button>
            </div>
          </template>
        </div>

        <template v-if="cropExportPlan">
          <div class="am-crop-export-meta">
            <span>保留框：<strong>{{ cropExportPlan.keepCount }}</strong></span>
            <span>挖洞框：<strong>{{ cropExportPlan.cutCount }}</strong></span>
            <span v-if="cropExportPlan.spatialBoxCount > 0">立体：<strong>{{ cropExportPlan.spatialBoxCount }}</strong></span>
            <span v-if="cropExportPlan.keepAreaSqM > 0">
              保留面积：<strong>{{ formatBoundaryAreaSqM(cropExportPlan.keepAreaSqM) }} m²</strong>（{{ Number(cropExportPlan.keepAreaMu || 0).toFixed(2) }} 亩）
            </span>
          </div>
          <div v-if="cropExportPlan.spatialBoxCount > 0" class="am-small am-secondary" style="margin-top: 6px">
            <template v-if="cropExportPlan.keepCount === 0 && cropExportPlan.cutCount === 0">
              立体盒 {{ cropExportPlan.spatialBoxCount }} 个：仅作用于三维成果（倾斜模型 / 点云 / 高斯），用于挖除空中的悬空杂物；DOM / DSM / DTM 为 2.5D 栅格，不参与本次裁剪（如需裁剪请回查看器另画平面框）。
            </template>
            <template v-else>
              平面框作用于全部成果；立体盒 {{ cropExportPlan.spatialBoxCount }} 个仅作用于三维成果（倾斜模型 / 点云 / 高斯），DOM / DSM / DTM 仅按平面框裁剪。
            </template>
          </div>
          <div class="am-row-compact" style="margin: 10px 0 4px; gap: 8px">
            <span class="am-small am-secondary" style="white-space: nowrap">导出目录名</span>
            <n-input
              v-model:value="cropExportOutName"
              size="small"
              :status="cropExportPlan.outDirExists ? 'error' : undefined"
              placeholder="默认为 自动生成不重名目录"
              @blur="refreshCropExportPlan"
            />
          </div>
          <div v-if="cropExportPlan.outDirExists" class="am-small" style="color: var(--am-red); margin-bottom: 8px">
            该目录已存在，请更换名称后再导出（避免覆盖原导出）。
          </div>
          <div class="am-row-compact" style="justify-content: space-between; margin: 8px 0 6px">
            <span class="am-small am-secondary">选择要导出的产物（已选 {{ cropExportSelectedKeys.length }} / {{ exactCropKeys.length }} 项）</span>
            <button
              v-if="exactCropKeys.length > 0"
              type="button"
              class="am-pill-btn"
              style="padding: 2px 8px; font-size: 11px"
              @click="toggleAllCropExportKeys"
            >
              {{ cropExportSelectedKeys.length === exactCropKeys.length ? '取消全选' : '全选可用' }}
            </button>
          </div>
          <div class="am-crop-export-list">
            <div v-for="item in cropExportPlan.items" :key="item.key" class="am-crop-export-item">
              <div class="am-row-compact" style="justify-content: space-between; gap: 8px">
                <div class="am-row-compact" style="gap: 8px; min-width: 0">
                  <n-checkbox
                    v-if="item.status === 'exact'"
                    :checked="cropExportSelectedKeys.includes(item.key)"
                    @update:checked="(v) => toggleCropExportKey(item.key, v)"
                  />
                  <strong>{{ item.label }}</strong>
                </div>
                <span class="am-chip" :class="{ ok: item.status === 'exact' }">
                  {{ cropItemStatusLabel(item) }}
                  <template v-if="item.originalBytes > 0"> · 原 {{ formatBytesMB(item.originalBytes) }}</template>
                </span>
              </div>
              <div class="am-small am-secondary" style="margin-top: 2px">{{ item.reason }}</div>
            </div>
          </div>
          <n-alert
            v-if="exportDuplicateState === 'same'"
            type="warning"
            :bordered="false"
            style="margin-top: 10px; flex-shrink: 0"
          >
            <div class="am-row-compact" style="justify-content: space-between; gap: 8px; flex-wrap: wrap">
              <span>当前裁剪配置与 <strong>{{ cropExportPlan.latestCropLabel }}</strong> 完全一致（所选 {{ cropExportSelectedKeys.length }} 项均已导出），无需重复导出。</span>
              <button
                type="button"
                class="am-pill-btn"
                style="padding: 1px 8px; height: 22px; font-size: 11px"
                @click="showCropExportModal = false; store.openPreview(store.selectedTask.id)"
              >
                去原版继续画框
              </button>
            </div>
          </n-alert>
          <n-alert
            v-else-if="exportDuplicateState === 'splat_newer'"
            type="info"
            :bordered="false"
            style="margin-top: 10px; flex-shrink: 0"
          >
            裁剪配置与 <strong>{{ cropExportPlan.latestCropLabel }}</strong> 一致，但原版高斯源（splat_source.ply）已更新，可重新导出覆盖新效果。
          </n-alert>
          <n-alert
            v-else-if="exportDuplicateState === 'partial'"
            type="info"
            :bordered="false"
            style="margin-top: 10px; flex-shrink: 0"
          >
            裁剪配置与 <strong>{{ cropExportPlan.latestCropLabel }}</strong> 一致；本次勾选包含上次未导出的产物，可直接补导。
          </n-alert>
          <div class="am-row-compact" style="justify-content: space-between; margin-top: 12px; gap: 8px; flex-shrink: 0">
            <span class="am-small am-secondary">点击后弹窗会自动关闭，可在主界面按钮与控制台查看进度。</span>
            <div class="am-row-compact" style="gap: 8px">
              <button type="button" class="am-pill-btn" @click="showCropExportModal = false">取消</button>
              <n-popconfirm
                v-if="exportDuplicateState === 'same'"
                positive-text="仍要导出"
                negative-text="取消"
                @positive-click="handleRunCropExport"
              >
                <template #trigger>
                  <button
                    type="button"
                    class="am-pill-btn"
                    :disabled="!cropExportPlan.canExportAny || cropExportPlan.outDirExists || cropExportSelectedKeys.length === 0"
                  >
                    仍要重新导出（{{ cropExportSelectedKeys.length }}）
                  </button>
                </template>
                当前裁剪配置与 {{ cropExportPlan.latestCropLabel }} 完全一致，确定再生成一份重复副本吗？
              </n-popconfirm>
              <button
                v-else
                type="button"
                class="am-pill-btn solid-accent"
                :disabled="!cropExportPlan.canExportAny || cropExportPlan.outDirExists || cropExportSelectedKeys.length === 0"
                @click="handleRunCropExport"
              >
                开始导出（{{ cropExportSelectedKeys.length }}）
              </button>
            </div>
          </div>
        </template>
      </div>
    </n-modal>

    <n-modal
      v-model:show="showSplatModal"
      preset="card"
      :style="{
        width: '600px',
        maxWidth: '92vw',
        transform: `translate(${splatModalPos.x}px, ${splatModalPos.y}px)`
      }"
      :bordered="false"
    >
      <template #header>
        <div
          class="am-modal-drag-header"
          title="按住拖动可移动弹窗位置"
          @pointerdown="startModalDrag($event, 'splat')"
        >
          {{ store.selectedTask?.hasSplat ? '重做 3DGS 高斯泼溅（可视化层）' : '生成 3DGS 高斯泼溅（可视化层）' }}
        </div>
      </template>
      <div class="am-splat-modal-body">
        <div class="am-splat-notice">
          定位声明：高斯泼溅仅供可视化展示，不可量测、非测绘成果。
        </div>
        <div v-if="splatNoGpuWarning" class="am-splat-notice warn">
          未检测到 NVIDIA 独显，将通过 Vulkan/核显慢速运行，已自动选择「快速预览」预设。
        </div>

        <div class="am-splat-section-head">
          <span class="am-small am-secondary">训练质量预设</span>
          <span class="am-chip" :class="{ ok: splatActivePreset !== 'custom' }">
            {{ splatPresetBadge }}
          </span>
        </div>

        <div class="am-splat-preset-grid">
          <button
            v-for="p in SPLAT_PRESETS"
            :key="p.key"
            type="button"
            class="am-splat-preset-card"
            :class="{ active: splatActivePreset === p.key }"
            @click="applySplatPreset(p.key)"
          >
            <div class="am-splat-preset-title">{{ p.label }}</div>
            <div class="am-splat-preset-spec am-mono">
              {{ p.totalSteps }} 步 · {{ p.maxResolution }}px · SH={{ p.shDegree }} · {{ formatSplatsCount(p.maxSplats) }}
            </div>
            <div class="am-splat-preset-desc">{{ p.desc }}</div>
          </button>
        </div>

        <div class="am-splat-adv-box">
          <button
            type="button"
            class="am-splat-adv-toggle"
            @click="splatAdvancedOpen = !splatAdvancedOpen"
          >
            <div class="am-row-compact" style="gap: 6px">
              <n-icon size="13" class="am-splat-chevron" :class="{ open: splatAdvancedOpen }">
                <ChevronDownOutline />
              </n-icon>
              <span>高级参数</span>
              <span v-if="splatActivePreset === 'custom'" class="am-chip am-splat-custom-chip">自定义</span>
            </div>
            <span class="am-small am-secondary am-mono">{{ splatParamsSummary }}</span>
          </button>

          <div v-show="splatAdvancedOpen" class="am-splat-adv-grid">
            <div class="am-splat-field">
              <label class="am-splat-field-label">训练步数 (totalSteps)</label>
              <n-input-number
                v-model:value="splatTotalSteps"
                size="small"
                :min="1000"
                :max="50000"
                :step="1000"
              />
              <span class="am-splat-field-hint">范围 1,000–50,000，步长 1,000</span>
            </div>

            <div class="am-splat-field">
              <label class="am-splat-field-label">训练最大边长 px (maxResolution)</label>
              <n-input-number
                v-model:value="splatMaxResolution"
                size="small"
                :min="640"
                :max="2560"
                :step="64"
              />
              <span class="am-splat-field-hint">范围 640–2,560，常用 1280 / 1600 / 1920</span>
            </div>

            <div class="am-splat-field">
              <label class="am-splat-field-label">最大高斯点数 (maxSplats)</label>
              <n-input-number
                v-model:value="splatMaxSplats"
                size="small"
                :min="200000"
                :max="5000000"
                :step="100000"
              />
              <span class="am-splat-field-hint">范围 200k–5,000k（当前 {{ (Number(splatMaxSplats || 0) / 10000).toFixed(0) }} 万点）</span>
            </div>

            <div class="am-splat-field">
              <label class="am-splat-field-label">球谐阶数 (shDegree)</label>
              <div class="am-segmented am-splat-sh-seg">
                <button
                  v-for="deg in [0, 1, 2, 3]"
                  :key="deg"
                  type="button"
                  class="am-seg-item"
                  :class="{ active: Number(splatSHDegree) === deg }"
                  @click="splatSHDegree = deg"
                >
                  SH={{ deg }}
                </button>
              </div>
              <span class="am-splat-field-hint">SH=3 视角高光更好，但体积与裁剪重切耗时显著增加</span>
            </div>
          </div>
        </div>

        <div class="am-splat-options">
          <div class="am-splat-option-item">
            <n-checkbox v-model:checked="splatTightCrop" size="small">
              单体建筑紧裁剪去雾（alpha≥0.20 / 自适应去大雾块）
            </n-checkbox>
            <div class="am-splat-option-desc">
              适合低空环绕单栋楼（去除天空与外圈杂雾）；大测区航测保持关闭
            </div>
          </div>
          <div class="am-splat-option-item">
            <n-checkbox v-model:checked="splatKeepSourcePly" size="small">
              保留高斯源 PLY（便于后续按画框真裁剪重切）
            </n-checkbox>
            <div class="am-splat-option-desc">
              约多占 300~500 MB/任务；不勾选仍可在预览页用 clip.json 视觉裁剪
            </div>
          </div>
        </div>

        <div class="am-row-compact am-splat-footer">
          <span class="am-small am-secondary">
            <template v-if="store.splatToolchain?.gpuName">
              {{ store.splatToolchain.gpuName }}
            </template>
            <template v-else-if="splatNoGpuWarning">
              当前无 NVIDIA 独显（Vulkan/核显模式）
            </template>
          </span>
          <div class="am-row-compact" style="gap: 8px">
            <button type="button" class="am-pill-btn" @click="showSplatModal = false">取消</button>
            <button type="button" class="am-pill-btn solid-accent" @click="handleGenerateSplat">
              {{ store.selectedTask?.hasSplat ? '开始重做' : '开始生成' }}
            </button>
          </div>
        </div>
      </div>
    </n-modal>
  </div>
</template>

<style scoped>
.am-boundary-modal-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px;
}
.am-boundary-json {
  margin: 10px 0 0;
  padding: 10px 12px;
  max-height: 280px;
  overflow: auto;
  border-radius: 8px;
  background: var(--am-bg-terminal);
  border: 1px solid var(--am-border);
  font-size: 11px;
  line-height: 1.5;
  color: var(--am-term-text);
  white-space: pre-wrap;
  word-break: break-all;
}
.am-crop-export-meta {
  display: flex;
  flex-wrap: wrap;
  gap: 14px;
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--am-bg-card);
  border: 1px solid var(--am-border);
}
.am-crop-export-list {
  display: flex;
  flex-direction: column;
  gap: 6px;
  max-height: clamp(190px, 34vh, 300px);
  overflow-y: auto;
  padding-right: 4px;
  flex: 1 1 auto;
  min-height: 80px;
}
.am-crop-export-list::-webkit-scrollbar {
  width: 6px;
}
.am-crop-export-list::-webkit-scrollbar-thumb {
  background: rgba(255, 255, 255, 0.16);
  border-radius: 3px;
}
.am-crop-export-list::-webkit-scrollbar-thumb:hover {
  background: rgba(255, 255, 255, 0.28);
}
.am-crop-export-item {
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--am-bg-card);
  border: 1px solid var(--am-border);
}
.am-active-crop-banner {
  margin-top: 10px;
  padding: 8px 12px;
  border-radius: 8px;
  background: var(--am-bg-card);
  border: 1px solid rgba(48, 209, 88, 0.28);
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  flex-wrap: wrap;
}
.am-crop-history-box {
  margin-bottom: 10px;
  padding: 9px 11px;
  border-radius: 8px;
  background: var(--am-bg-card);
  border: 1px solid var(--am-border);
}
.am-splat-modal-body {
  font-size: 12px;
  line-height: 1.5;
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.am-splat-notice {
  padding: 8px 10px;
  border-radius: 8px;
  background: rgba(255, 159, 10, 0.12);
  border: 1px solid rgba(255, 159, 10, 0.28);
  color: var(--am-orange);
  font-size: 12px;
}
.am-splat-notice.warn {
  margin-top: -2px;
}
.am-splat-section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
}
.am-splat-preset-grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: 8px;
}
@media (max-width: 560px) {
  .am-splat-preset-grid,
  .am-splat-adv-grid {
    grid-template-columns: 1fr;
  }
}
.am-splat-preset-card {
  text-align: left;
  padding: 10px 11px;
  border-radius: 8px;
  border: 1px solid var(--am-border);
  background: var(--am-bg-card);
  color: var(--am-text-primary);
  font-family: inherit;
  cursor: pointer;
  display: flex;
  flex-direction: column;
  gap: 4px;
  transition: border-color 0.15s ease, background-color 0.15s ease;
}
.am-splat-preset-card:hover {
  border-color: color-mix(in srgb, var(--am-accent) 55%, var(--am-border));
  background: var(--am-bg-card-hover);
}
.am-splat-preset-card.active {
  border-color: var(--am-accent);
  background: var(--am-accent-soft);
}
.am-splat-preset-title {
  font-size: 12.5px;
  font-weight: 600;
}
.am-splat-preset-spec {
  font-size: 10.5px;
  color: var(--am-text-secondary);
  line-height: 1.35;
}
.am-splat-preset-card.active .am-splat-preset-spec {
  color: var(--am-accent);
}
.am-splat-preset-desc {
  font-size: 11px;
  color: var(--am-text-tertiary);
  line-height: 1.4;
}
.am-splat-adv-box {
  border-radius: 8px;
  border: 1px solid var(--am-border);
  background: var(--am-bg-card);
  overflow: hidden;
}
.am-splat-adv-toggle {
  width: 100%;
  padding: 9px 12px;
  border: none;
  background: transparent;
  color: var(--am-text-primary);
  font-size: 12px;
  font-weight: 500;
  font-family: inherit;
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 10px;
  cursor: pointer;
  transition: background-color 0.14s ease;
}
.am-splat-adv-toggle:hover {
  background: var(--am-bg-card-hover);
}
.am-splat-chevron {
  transition: transform 0.18s ease;
  transform: rotate(-90deg);
  color: var(--am-text-secondary);
}
.am-splat-chevron.open {
  transform: rotate(0deg);
}
.am-splat-custom-chip {
  background: var(--am-accent-soft);
  color: var(--am-accent);
  font-size: 10.5px;
  padding: 1px 7px;
}
.am-splat-adv-grid {
  padding: 10px 12px 12px;
  border-top: 1px solid var(--am-divider);
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 10px 12px;
}
.am-splat-field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}
.am-splat-field-label {
  font-size: 11.5px;
  font-weight: 500;
  color: var(--am-text-secondary);
}
.am-splat-field-hint {
  font-size: 10.5px;
  color: var(--am-text-tertiary);
  line-height: 1.35;
}
.am-splat-sh-seg {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  width: 100%;
}
.am-splat-sh-seg .am-seg-item {
  padding: 4px 6px;
  text-align: center;
}
.am-splat-options {
  padding: 10px 12px;
  border-radius: 8px;
  border: 1px solid var(--am-border);
  background: var(--am-bg-card);
  display: flex;
  flex-direction: column;
  gap: 9px;
}
.am-splat-option-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
}
.am-splat-option-desc {
  padding-left: 22px;
  font-size: 11px;
  color: var(--am-text-tertiary);
}
.am-splat-footer {
  justify-content: space-between;
  margin-top: 4px;
  gap: 8px;
}
.am-modal-drag-header {
  cursor: grab;
  user-select: none;
  width: 100%;
  padding-right: 12px;
}
.am-modal-drag-header:active {
  cursor: grabbing;
}
</style>
