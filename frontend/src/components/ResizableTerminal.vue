<script setup>
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import {
  ArrowDownOutline,
  ChevronDownOutline,
  ChevronUpOutline,
  TerminalOutline,
  TrashOutline
} from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()
const emit = defineEmits(['resizing'])

const savedTermH = Number(localStorage.getItem('aeromesh-term-height') || '210')
const terminalHeight = ref(Number.isFinite(savedTermH) ? Math.min(480, Math.max(120, savedTermH)) : 210)
const logsExpanded = ref(true)
const autoScroll = ref(true)
const logBodyRef = ref(null)

const currentLogs = computed(() =>
  store.logTab === 'engine' ? store.engineLogs : store.selectedTaskLogs
)
const latestLogLine = computed(() => {
  const list = currentLogs.value
  return list.length > 0 ? list[list.length - 1] : '等待输出日志...'
})

function lineClass(line) {
  if (/\[ERROR\]|Traceback|FATAL/i.test(line)) return 'err'
  if (/\[WARN\]|WARNING/i.test(line)) return 'warn'
  if (/\[AeroMesh\]|Finished |100 - done/i.test(line)) return 'ok'
  return ''
}

function scrollToBottom() {
  if (!autoScroll.value || !logsExpanded.value) return
  nextTick(() => {
    const el = logBodyRef.value
    if (el) el.scrollTop = el.scrollHeight
  })
}

watch([currentLogs, logsExpanded, () => store.logTab], () => scrollToBottom(), { deep: true })

let dragStartY = 0
let dragStartH = 210

function startResize(e) {
  emit('resizing', true)
  dragStartY = e.clientY
  dragStartH = logsExpanded.value ? terminalHeight.value : 32
  window.addEventListener('mousemove', onResize)
  window.addEventListener('mouseup', stopResize)
}

function onResize(e) {
  const next = dragStartH + (dragStartY - e.clientY)
  if (next < 72) {
    logsExpanded.value = false
    return
  }
  logsExpanded.value = true
  const maxH = Math.max(240, window.innerHeight - 240)
  terminalHeight.value = Math.min(maxH, Math.max(110, next))
}

function stopResize() {
  emit('resizing', false)
  localStorage.setItem('aeromesh-term-height', String(Math.round(terminalHeight.value)))
  window.removeEventListener('mousemove', onResize)
  window.removeEventListener('mouseup', stopResize)
}

onBeforeUnmount(() => {
  window.removeEventListener('mousemove', onResize)
  window.removeEventListener('mouseup', stopResize)
})
</script>

<template>
  <footer class="am-log-dock">
    <div class="am-resize-handle" title="按住上下拖动调整控制台高度" @mousedown.prevent="startResize"></div>

    <div class="am-log-bar" @click="logsExpanded = !logsExpanded">
      <div class="am-log-bar-left">
        <n-icon size="13"><TerminalOutline /></n-icon>
        <span class="am-log-bar-title">控制台</span>
        <span class="am-mono am-log-preview">{{ latestLogLine }}</span>
      </div>

      <div class="am-log-bar-right" @click.stop>
        <div class="am-segmented mini">
          <button
            type="button"
            class="am-seg-item"
            :class="{ active: store.logTab === 'task' }"
            @click="store.logTab = 'task'; logsExpanded = true"
          >
            任务 ({{ store.selectedTaskLogs.length }})
          </button>
          <button
            type="button"
            class="am-seg-item"
            :class="{ active: store.logTab === 'engine' }"
            @click="store.logTab = 'engine'; logsExpanded = true"
          >
            引擎 ({{ store.engineLogs.length }})
          </button>
        </div>

        <button
          type="button"
          class="am-icon-btn small"
          :class="{ active: autoScroll }"
          title="自动滚到底部"
          @click="autoScroll = !autoScroll; scrollToBottom()"
        >
          <n-icon size="13"><ArrowDownOutline /></n-icon>
        </button>

        <button type="button" class="am-icon-btn small" title="清空当前日志" @click="store.clearCurrentLogs">
          <n-icon size="13"><TrashOutline /></n-icon>
        </button>

        <button type="button" class="am-icon-btn small" title="展开/收起控制台" @click="logsExpanded = !logsExpanded">
          <n-icon size="14">
            <ChevronDownOutline v-if="logsExpanded" />
            <ChevronUpOutline v-else />
          </n-icon>
        </button>
      </div>
    </div>

    <div v-show="logsExpanded" ref="logBodyRef" class="am-terminal-body am-mono" :style="{ height: terminalHeight + 'px' }">
      <div v-if="currentLogs.length === 0" class="am-term-empty">暂无日志输出</div>
      <div v-for="(ln, idx) in currentLogs" :key="idx" class="am-term-line" :class="lineClass(ln)">
        {{ ln }}
      </div>
    </div>
  </footer>
</template>
