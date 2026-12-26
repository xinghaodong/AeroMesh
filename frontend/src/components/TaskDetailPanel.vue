<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  AddOutline,
  CheckmarkOutline,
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
const canPreviewLastCropExport = computed(() => {
  const items = selectedCropExportResult.value?.items || []
  return items.some((it) => it.status === 'done' && ['mesh', 'splat', 'pointcloud'].includes(it.key))
})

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
  () => {
    removeError.value = ''
    deleteFilesChecked.value = Boolean(store.overview?.config?.deleteOutputOnRemove)
  },
  { immediate: true }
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

const customOptionChips = computed(() => {
  const opts = store.selectedTask?.customOptions
  if (!opts || typeof opts !== 'object') return []
  return Object.entries(opts).map(([k, v]) =>
    k === 'boundary' ? 'boundary=<已设置>' : `${k}=${String(v)}`
  )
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
const splatFastMode = ref(!store.splatToolchain?.hasGpu)
const splatTightCrop = ref(false)
const splatKeepSourcePly = ref(false)

function handleSplatPopconfirmShow(show) {
  if (show) {
    splatFastMode.value = !store.splatToolchain?.hasGpu
    splatTightCrop.value = false
    splatKeepSourcePly.value = false
  }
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
  return ''
})
const splatNoGpuWarning = computed(() => !store.splatToolchain?.hasGpu)

async function handleGenerateSplat() {
  const t = store.selectedTask
  if (!t) return
  const opts = splatFastMode.value
    ? { totalSteps: 5000, maxResolution: 1280, shDegree: 0, filterPreset: splatTightCrop.value ? 'tight' : 'standard', keepSourcePly: splatKeepSourcePly.value, force: !!t.hasSplat }
    : { totalSteps: 10000, maxResolution: 1600, shDegree: 3, filterPreset: splatTightCrop.value ? 'tight' : 'standard', keepSourcePly: splatKeepSourcePly.value, force: !!t.hasSplat }
  await store.generateSplat(t.id, opts)
}

function formatBytesMB(bytes) {
  const n = Number(bytes) || 0
  if (n <= 0) return '0 MB'
  return `${(n / (1024 * 1024)).toFixed(1)} MB`
}

function cropItemStatusLabel(status) {
  switch (status) {
    case 'exact': return '精确裁剪'
    case 'done': return '已完成'
    case 'skipped': return '已跳过'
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
  cropExportProbeLoading.value || cropExportProbeLines.value.length > 0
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
  return ''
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
      </div>

      <div class="am-action-bar">
        <button
          type="button"
          class="am-pill-btn"
          :class="{ 'solid-accent': canPreviewTask }"
          :disabled="!canPreviewTask"
          @click="store.openPreview(store.selectedTask.id)"
        >
          <n-icon size="13"><CubeOutline /></n-icon>
          <span>浏览器三维预览</span>
        </button>

        <button
          type="button"
          class="am-pill-btn"
          :class="{ 'solid-accent': !canPreviewTask && !!store.selectedTask.outputDir }"
          :disabled="!store.selectedTask.outputDir"
          @click="store.openFolder(store.selectedTask.outputDir)"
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
              <n-popconfirm
                placement="top"
                positive-text="开始生成"
                negative-text="取消"
                :disabled="splatBtnDisabled"
                @update:show="handleSplatPopconfirmShow"
                @positive-click="handleGenerateSplat"
              >
                <template #trigger>
                  <button
                    type="button"
                    class="am-pill-btn"
                    :disabled="splatBtnDisabled"
                  >
                    <span>{{ store.selectedTask.hasSplat ? '重做高斯泼溅' : '生成高斯泼溅' }}</span>
                  </button>
                </template>
                <div style="min-width: 360px; max-width: 440px; font-size: 12px; line-height: 1.55">
                  <div style="font-weight: 600; margin-bottom: 4px">生成 3DGS 高斯泼溅（可视化层）</div>
                  <div style="color: var(--am-orange); margin-bottom: 6px">
                    定位声明：高斯泼溅仅供可视化展示，不可量测、非测绘成果。
                  </div>
                  <div v-if="splatNoGpuWarning" style="color: var(--am-orange); margin-bottom: 6px">
                    未检测到 NVIDIA 独显，将通过 Vulkan/核显慢速运行，建议小场景勾选快速模式。
                  </div>
                  <n-checkbox v-model:checked="splatFastMode" size="small">
                    快速模式（5,000 步 / 1280px / SH=0）
                  </n-checkbox>
                  <div style="color: var(--am-text-tertiary); margin-top: 2px; padding-left: 22px; margin-bottom: 6px">
                    不勾选为 10,000 步 / 1600px / SH=3（独显默认）
                  </div>
                  <n-checkbox v-model:checked="splatTightCrop" size="small">
                    单体建筑紧裁剪去雾（alpha≥0.20 / 自适应去大雾块）
                  </n-checkbox>
                  <div style="color: var(--am-text-tertiary); margin-top: 2px; padding-left: 22px; margin-bottom: 6px">
                    适合低空环绕单栋楼（去除天空与外圈杂雾）；大测区航测保持关闭
                  </div>
                  <n-checkbox v-model:checked="splatKeepSourcePly" size="small">
                    保留高斯源 PLY（便于后续按画框真裁剪重切）
                  </n-checkbox>
                  <div style="color: var(--am-text-tertiary); margin-top: 2px; padding-left: 22px">
                    约多占 300~500 MB/任务；不勾选仍可在预览页用 clip.json 视觉裁剪
                  </div>
                </div>
              </n-popconfirm>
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
            <span class="am-mono am-path-text" :title="store.selectedTask.outputDir || ''">
              {{ store.selectedTask.outputDir || '待上传后分配' }}
            </span>
            <button
              v-if="store.selectedTask.outputDir"
              type="button"
              class="am-inline-copy"
              :class="{ copied: copiedKey === 'outputDir' }"
              :title="copiedKey === 'outputDir' ? '已复制路径' : '复制成果目录路径'"
              @click="copyText('outputDir', store.selectedTask.outputDir)"
            >
              <n-icon size="13">
                <CheckmarkOutline v-if="copiedKey === 'outputDir'" />
                <CopyOutline v-else />
              </n-icon>
            </button>
          </div>
        </div>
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
      title="导出真裁剪副本（-cropped）"
      style="width: 640px; max-width: 92vw"
      :bordered="false"
    >
      <div style="font-size: 12px; line-height: 1.55">
        <div class="am-secondary" style="margin-bottom: 10px">
          原任务成果目录只读不改；在同级新建独立目录并原子写入，失败或取消自动清理临时文件。
        </div>
        <div v-if="cropExportLoading" class="am-secondary" style="padding: 12px 0">正在读取 clip.json 与评估成果...</div>
        <n-alert v-if="cropExportError || selectedCropExportError" type="error" :bordered="false" style="margin-bottom: 10px">
          {{ cropExportError || selectedCropExportError }}
        </n-alert>

        <n-alert v-if="selectedCropExportResult" type="success" :bordered="false" style="margin-bottom: 10px">
          <div class="am-row-compact" style="justify-content: space-between; flex-wrap: wrap; gap: 8px">
            <span>
              上次导出完成：{{ selectedCropExportResult.fileCount }} 个文件，{{ formatBytesMB(selectedCropExportResult.exportedBytes) }}（{{ Number(selectedCropExportResult.elapsedSec || 0).toFixed(1) }}s）
            </span>
            <div class="am-row-compact" style="gap: 6px">
              <button
                v-if="canPreviewLastCropExport"
                type="button"
                class="am-pill-btn"
                title="以纯原始模式（不叠加 clip.json、无橙线）预览导出的真裁剪三维模型"
                @click="store.openRawDirPreview(selectedCropExportResult.outputDir)"
              >
                预览导出副本
              </button>
              <button type="button" class="am-pill-btn solid-accent" @click="store.openFolder(selectedCropExportResult.outputDir)">
                打开上次导出目录
              </button>
            </div>
          </div>
          <div class="am-mono am-small" style="margin-top: 4px; word-break: break-all">{{ selectedCropExportResult.outputDir }}</div>
        </n-alert>

        <template v-if="cropExportPlan">
          <div class="am-crop-export-meta">
            <span>保留框：<strong>{{ cropExportPlan.keepCount }}</strong></span>
            <span>挖洞框：<strong>{{ cropExportPlan.cutCount }}</strong></span>
            <span v-if="cropExportPlan.keepAreaSqM > 0">
              保留面积：<strong>{{ formatBoundaryAreaSqM(cropExportPlan.keepAreaSqM) }} m²</strong>（{{ Number(cropExportPlan.keepAreaMu || 0).toFixed(2) }} 亩）
            </span>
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
                  {{ cropItemStatusLabel(item.status) }}
                  <template v-if="item.originalBytes > 0"> · 原 {{ formatBytesMB(item.originalBytes) }}</template>
                </span>
              </div>
              <div class="am-small am-secondary" style="margin-top: 2px">{{ item.reason }}</div>
            </div>
          </div>
          <div class="am-row-compact" style="justify-content: space-between; margin-top: 14px; gap: 8px">
            <span class="am-small am-secondary">点击「开始导出」后弹窗会自动关闭，可在主界面按钮与控制台查看进度。</span>
            <div class="am-row-compact" style="gap: 8px">
              <button type="button" class="am-pill-btn" @click="showCropExportModal = false">取消</button>
              <button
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
}
.am-crop-export-item {
  padding: 8px 10px;
  border-radius: 8px;
  background: var(--am-bg-card);
  border: 1px solid var(--am-border);
}
</style>
