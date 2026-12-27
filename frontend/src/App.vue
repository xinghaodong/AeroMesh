<script setup>
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { darkTheme, dateZhCN, zhCN } from 'naive-ui'
import { useAppStore } from './stores/appStore'
import { APP_FONT_FAMILY } from './theme/fonts'
import TopBar from './components/TopBar.vue'
import TaskQueueSidebar from './components/TaskQueueSidebar.vue'
import TaskDetailPanel from './components/TaskDetailPanel.vue'
import ResizableTerminal from './components/ResizableTerminal.vue'
import NewTaskDrawer from './components/NewTaskDrawer.vue'
import SettingsDrawer from './components/SettingsDrawer.vue'
import EngineManagerDrawer from './components/EngineManagerDrawer.vue'

const store = useAppStore()
const isResizingTerm = ref(false)

const activeTheme = computed(() => (store.isDark ? darkTheme : null))

const themeOverrides = computed(() => {
  const dark = store.isDark
  const accent = dark ? '#0A84FF' : '#007AFF'
  const accentHover = dark ? '#409CFF' : '#0066D6'
  const accentPressed = dark ? '#0071E3' : '#0055B8'
  return {
    common: {
      fontFamily: APP_FONT_FAMILY,
      primaryColor: accent,
      primaryColorHover: accentHover,
      primaryColorPressed: accentPressed,
      primaryColorSuppl: accent,
      bodyColor: dark ? '#1C1C1E' : '#F2F2F7',
      cardColor: dark ? '#2C2C2E' : '#FFFFFF',
      modalColor: dark ? '#2C2C2E' : '#FFFFFF',
      popoverColor: dark ? '#2C2C2E' : '#FFFFFF',
      inputColor: dark ? 'rgba(118, 118, 128, 0.24)' : 'rgba(118, 118, 128, 0.10)',
      textColorBase: dark ? '#F5F5F7' : '#1D1D1F',
      textColor1: dark ? '#F5F5F7' : '#1D1D1F',
      textColor2: dark ? '#AEAEB2' : '#48484A',
      textColor3: dark ? '#8E8E93' : '#6E6E73',
      borderColor: dark ? 'rgba(255, 255, 255, 0.10)' : 'rgba(60, 60, 67, 0.12)',
      borderRadius: '8px',
      borderRadiusSmall: '6px'
    },
    Input: {
      border: '1px solid transparent',
      borderHover: `1px solid ${accent}`,
      borderFocus: `1px solid ${accent}`,
      boxShadowFocus: 'none'
    }
  }
})

// Wails v3 runtime 在 dragleave(relatedTarget===null) 时会忽略取消拖拽（见 WebView2 拖出窗口/Esc 场景），
// 导致 body.file-drop-target-active 常驻并持续模糊遮挡整窗。
// 这里监听 dragover 心跳与取消信号，确保离开/取消/操作界面时立刻清除残留状态。
let dropWatchTimer = null
function clearStuckDropOverlay() {
  if (dropWatchTimer) {
    clearTimeout(dropWatchTimer)
    dropWatchTimer = null
  }
  document.querySelectorAll('.file-drop-target-active').forEach((el) => {
    el.classList.remove('file-drop-target-active')
  })
}
function bumpDropWatchdog(event) {
  if (event?.dataTransfer && !event.dataTransfer.types?.includes?.('Files')) return
  if (dropWatchTimer) clearTimeout(dropWatchTimer)
  dropWatchTimer = setTimeout(clearStuckDropOverlay, 260)
}
function onDragLeaveCancel(event) {
  if (event.relatedTarget === null) {
    if (dropWatchTimer) clearTimeout(dropWatchTimer)
    dropWatchTimer = setTimeout(clearStuckDropOverlay, 120)
  }
}
function onKeyDownClearDrop(event) {
  if (event.key === 'Escape') clearStuckDropOverlay()
}

onMounted(() => {
  store.init()
  window.addEventListener('dragenter', bumpDropWatchdog, true)
  window.addEventListener('dragover', bumpDropWatchdog, true)
  window.addEventListener('dragleave', onDragLeaveCancel, true)
  window.addEventListener('dragend', clearStuckDropOverlay, true)
  window.addEventListener('drop', clearStuckDropOverlay, true)
  window.addEventListener('blur', clearStuckDropOverlay)
  window.addEventListener('pointerdown', clearStuckDropOverlay, true)
  window.addEventListener('pointermove', clearStuckDropOverlay, true)
  window.addEventListener('keydown', onKeyDownClearDrop, true)
})

onBeforeUnmount(() => {
  clearStuckDropOverlay()
  window.removeEventListener('dragenter', bumpDropWatchdog, true)
  window.removeEventListener('dragover', bumpDropWatchdog, true)
  window.removeEventListener('dragleave', onDragLeaveCancel, true)
  window.removeEventListener('dragend', clearStuckDropOverlay, true)
  window.removeEventListener('drop', clearStuckDropOverlay, true)
  window.removeEventListener('blur', clearStuckDropOverlay)
  window.removeEventListener('pointerdown', clearStuckDropOverlay, true)
  window.removeEventListener('pointermove', clearStuckDropOverlay, true)
  window.removeEventListener('keydown', onKeyDownClearDrop, true)
})
</script>

<template>
  <n-config-provider :theme="activeTheme" :theme-overrides="themeOverrides" :locale="zhCN" :date-locale="dateZhCN">
    <n-message-provider>
      <div class="am-shell" :class="{ resizing: isResizingTerm }">
        <TopBar />

        <div class="am-main">
          <TaskQueueSidebar />

          <section class="am-workspace-col">
            <TaskDetailPanel />
            <ResizableTerminal @resizing="isResizingTerm = $event" />
          </section>
        </div>

        <NewTaskDrawer />
        <SettingsDrawer />
        <EngineManagerDrawer />
      </div>
    </n-message-provider>
  </n-config-provider>
</template>
