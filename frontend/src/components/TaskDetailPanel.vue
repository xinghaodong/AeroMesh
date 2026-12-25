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
let copyTimer = null
let clockTimer = null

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

const customOptionChips = computed(() => {
  const opts = store.selectedTask?.customOptions
  if (!opts || typeof opts !== 'object') return []
  return Object.entries(opts).map(([k, v]) => `${k}=${String(v)}`)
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

function handleSplatPopconfirmShow(show) {
  if (show) {
    splatFastMode.value = !store.splatToolchain?.hasGpu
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
    ? { totalSteps: 5000, maxResolution: 1280, shDegree: 0, force: !!t.hasSplat }
    : { totalSteps: 10000, maxResolution: 1600, shDegree: 3, force: !!t.hasSplat }
  await store.generateSplat(t.id, opts)
}

onMounted(() => {
  store.refreshSplatToolchain()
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
                  <div style="color: var(--am-text-tertiary); margin-top: 2px; padding-left: 22px">
                    不勾选为 10,000 步 / 1600px / SH=3（独显默认）
                  </div>
                </div>
              </n-popconfirm>
            </span>
          </template>
          {{ splatBtnTooltip }}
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
            <span>{{ store.isEngineRunning ? '新建重建任务' : '请先启动引擎' }}</span>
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
  </div>
</template>
