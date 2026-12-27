<script setup>
import { RefreshOutline } from '@vicons/ionicons5'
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
      if (task.progressIndeterminate) {
        return { label: `分块 · ${task.stage || '处理中'}`, dot: 'var(--am-accent)' }
      }
      if (task.isSplit && task.submodelTotal > 0 && task.submodelIndex > 0) {
        return { label: `分块 ${task.submodelIndex}/${task.submodelTotal} · ${Math.round(task.progress || 0)}%`, dot: 'var(--am-accent)' }
      }
      return { label: `重建 ${Math.round(task.progress || 0)}%${task.stage ? ' · ' + task.stage : ''}`, dot: 'var(--am-accent)' }
    case 'completed':
      return { label: '已完成', dot: 'var(--am-green)' }
    case 'canceled':
      return { label: '已取消', dot: 'var(--am-text-tertiary)' }
    default:
      return { label: '失败', dot: 'var(--am-red)' }
  }
}
function artifactSummary(task) {
  return [
    task.has3DTiles && '3D',
    task.hasDsm && 'DSM',
    task.hasDtm && 'DTM',
    task.hasOrthophoto && 'DOM'
  ].filter(Boolean).join('/')
}

function cropShortLabel(task) {
  const dir = task?.activeCropDir
  if (!dir) return ''
  const uuid = task?.nodeUuid || ''
  if (uuid && dir.startsWith(`${uuid}-`)) {
    return dir.slice(uuid.length + 1)
  }
  return dir
}

function metaSummary(task) {
  const parts = [stateMeta(task).label]
  if (task.imagesCount > 0) parts.push(`${task.imagesCount} 张`)
  const artifacts = artifactSummary(task)
  if (artifacts) parts.push(artifacts)
  return parts.join(' · ')
}
</script>

<template>
  <aside class="am-sidebar">
    <div class="am-sidebar-header">
      <span>任务队列 ({{ store.tasks.length }})</span>
      <div class="am-row-compact">
        <span v-if="store.activeQueueCount > 0" class="am-active-pill">{{ store.activeQueueCount }} 进行中</span>
        <button type="button" class="am-icon-btn small" title="刷新列表" @click="store.refreshAll">
          <n-icon size="13"><RefreshOutline /></n-icon>
        </button>
      </div>
    </div>

    <div class="am-task-list">
      <div
        v-for="item in store.tasks"
        :key="item.id"
        class="am-sidebar-item"
        :class="{ active: store.selectedTaskId === item.id }"
        @click="store.selectTask(item.id)"
      >
        <div class="am-sidebar-item-top">
          <span class="am-item-name" :title="item.name">{{ item.name }}</span>
          <div class="am-sidebar-item-right">
            <span
              v-if="cropShortLabel(item)"
              class="am-sidebar-crop-badge"
              :title="`已应用裁剪副本：${cropShortLabel(item)}`"
            >
              已切
            </span>
            <span class="am-dot" :style="{ backgroundColor: stateMeta(item).dot }"></span>
          </div>
        </div>
        <div class="am-sidebar-item-sub" :title="metaSummary(item)">
          {{ metaSummary(item) }}
        </div>
      </div>

      <div v-if="store.tasks.length === 0" class="am-sidebar-empty">
        队列暂无任务
      </div>
    </div>
  </aside>
</template>

<style scoped>
.am-sidebar-item-right {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}
.am-sidebar-crop-badge {
  font-size: 10px;
  line-height: 1.3;
  padding: 1px 6px;
  border-radius: 999px;
  background: rgba(48, 209, 88, 0.14);
  color: var(--am-green);
  white-space: nowrap;
  flex-shrink: 0;
}
</style>
