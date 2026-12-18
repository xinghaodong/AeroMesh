<script setup>
import { AddOutline, CubeOutline, FolderOpenOutline } from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()

function stateMeta(task) {
  switch (task.status) {
    case 'waiting':
      return { label: '排队等上传', dot: 'var(--am-text-tertiary)' }
    case 'uploading':
      return { label: `上传 ${task.uploadDone}/${task.uploadTotal}`, dot: 'var(--am-accent)' }
    case 'queued':
      return { label: '队列等待中', dot: 'var(--am-orange)' }
    case 'running':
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
  if (!t?.createdAt) return '-'
  const end = t.finishedAt || Date.now()
  const sec = Math.max(0, Math.round((end - t.createdAt) / 1000))
  if (sec < 60) return `${sec} 秒`
  const min = Math.floor(sec / 60)
  const rem = sec % 60
  if (min < 60) return `${min} 分 ${rem} 秒`
  return `${Math.floor(min / 60)} 小时 ${min % 60} 分`
}

function openNewTask() {
  store.newTaskError = ''
  store.showNewTask = true
}
</script>

<template>
  <div class="am-canvas">
    <div v-if="store.selectedTask" class="am-canvas-inner">
      <div class="am-detail-header">
        <div class="am-detail-title-wrap">
          <h2 class="am-detail-title">{{ store.selectedTask.name }}</h2>
          <div class="am-detail-meta am-mono">
            <span>{{ store.selectedTask.nodeUuid || store.selectedTask.id }}</span>
            <span>·</span>
            <span>{{ store.selectedTask.preset === 'fast' ? '极速预览' : store.selectedTask.preset === 'standard' ? '标准三维' : '历史导入' }}</span>
            <span v-if="store.selectedTask.imagesCount > 0">· {{ store.selectedTask.imagesCount }} 张</span>
            <span>· 用时 {{ formatDuration(store.selectedTask) }}</span>
          </div>
        </div>
        <div class="am-status-pill">
          <span class="am-dot" :style="{ backgroundColor: stateMeta(store.selectedTask).dot }"></span>
          <span>{{ stateMeta(store.selectedTask).label }}</span>
        </div>
      </div>

      <div class="am-group-card am-card-pad" style="margin-top: 12px">
        <div class="am-between">
          <span class="am-row-title">执行进度</span>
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
            <template v-else>
              {{ (store.selectedTask.progress || 0).toFixed(1) }}%
            </template>
          </span>
        </div>
        <n-progress
          type="line"
          :show-indicator="false"
          :height="6"
          :percentage="Math.round(store.selectedTask.progress || 0)"
          :status="store.selectedTask.status === 'failed' ? 'error' : store.selectedTask.status === 'completed' ? 'success' : 'info'"
          style="margin-top: 8px"
        />
        <div v-if="store.selectedTask.error" class="am-err-text">{{ store.selectedTask.error }}</div>
      </div>

      <div class="am-action-bar">
        <button
          type="button"
          class="am-pill-btn solid-accent"
          :disabled="!store.selectedTask.outputDir"
          @click="store.openFolder(store.selectedTask.outputDir)"
        >
          <n-icon size="13"><FolderOpenOutline /></n-icon>
          <span>打开产物目录</span>
        </button>

        <button
          type="button"
          class="am-pill-btn"
          :disabled="!store.selectedTask.has3DTiles"
          @click="store.openPreview(store.selectedTask.id)"
        >
          浏览器三维预览
        </button>

        <button
          v-if="['waiting', 'uploading', 'queued', 'running'].includes(store.selectedTask.status)"
          type="button"
          class="am-pill-btn danger"
          @click="store.cancelTask(store.selectedTask.id)"
        >
          取消任务
        </button>

        <button
          v-else
          type="button"
          class="am-pill-btn"
          @click="store.removeTask(store.selectedTask.id)"
        >
          移出列表
        </button>
      </div>

      <div class="am-section-title" style="margin-top: 18px">任务路径与产出清单</div>
      <div class="am-group-card">
        <div class="am-form-row compact">
          <span class="am-row-title">成果目录</span>
          <span class="am-mono am-path-text">{{ store.selectedTask.outputDir || '待上传后分配' }}</span>
        </div>
        <div class="am-divider"></div>
        <div v-if="store.selectedTask.photoDir" class="am-form-row compact">
          <span class="am-row-title">原始照片</span>
          <span class="am-mono am-path-text">{{ store.selectedTask.photoDir }}</span>
        </div>
        <div v-if="store.selectedTask.photoDir" class="am-divider"></div>
        <div class="am-form-row compact">
          <span class="am-row-title">已产出成果</span>
          <div class="am-artifact-row">
            <span class="am-chip" :class="{ ok: store.selectedTask.has3DTiles }">3D Tiles (KTX2)</span>
            <span class="am-chip" :class="{ ok: store.selectedTask.hasDsm }">DSM</span>
            <span class="am-chip" :class="{ ok: store.selectedTask.hasDtm }">DTM</span>
            <span class="am-chip" :class="{ ok: store.selectedTask.hasOrthophoto }">正射 DOM</span>
          </div>
        </div>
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
