<script setup>
import { computed } from 'vue'
import {
  AddOutline,
  CloudDownloadOutline,
  CubeOutline,
  MoonOutline,
  PlayOutline,
  SettingsOutline,
  StopOutline,
  SunnyOutline
} from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()

const statusDotColor = computed(() => {
  if (store.engineState === 'running') return 'var(--am-green)'
  if (store.engineState === 'starting') return 'var(--am-orange)'
  if (store.engineState === 'error') return 'var(--am-red)'
  return 'var(--am-text-tertiary)'
})

const statusLabel = computed(() => {
  const st = store.overview?.engineStatus
  const plan = store.overview?.plan
  if (!st || st.state === 'stopped') return '引擎未启动'
  if (st.state === 'starting') return '引擎启动中'
  if (st.state === 'running') {
    const q = plan?.effectiveParallelQueue || 1
    const th = plan?.effectiveMaxConcurrency || 8
    const mode = st.port > 0 ? `:${st.port}` : '直连 ODX'
    return `就绪 · ${mode} · ${q === 1 ? '串行' : `并发 ${q}`} · ${th} 线程`
  }
  return '引擎异常'
})

function openNewTask() {
  store.newTaskError = ''
  store.showNewTask = true
}

function openSettings() {
  store.settingsError = ''
  store.showSettings = true
}
</script>

<template>
  <header class="am-topbar">
    <div class="am-topbar-left">
      <div class="am-brand">
        <div class="am-logo-badge">
          <n-icon size="14" color="#ffffff"><CubeOutline /></n-icon>
        </div>
        <span class="am-title">AeroMesh</span>
      </div>

      <n-tooltip trigger="hover">
        <template #trigger>
          <div class="am-status-pill">
            <span class="am-dot" :style="{ backgroundColor: statusDotColor }"></span>
            <span>{{ statusLabel }}</span>
          </div>
        </template>
        <div v-if="store.overview?.discoveredRoot">引擎：{{ store.overview.discoveredRoot }}</div>
        <div v-if="store.overview?.plan?.summary">{{ store.overview.plan.summary }}</div>
        <div v-else>尚未检测到便携引擎目录，请在右上角「设置」指定</div>
      </n-tooltip>
    </div>

    <div class="am-topbar-right">
      <button type="button" class="am-pill-btn soft-accent" :disabled="!store.isEngineRunning" @click="openNewTask">
        <n-icon size="13"><AddOutline /></n-icon>
        <span>新建任务</span>
      </button>

      <button
        type="button"
        class="am-pill-btn"
        :class="store.isEngineRunning ? 'danger' : 'soft-accent'"
        :disabled="store.engineBusy"
        @click="store.toggleEngine"
      >
        <n-icon size="13">
          <StopOutline v-if="store.isEngineRunning" />
          <PlayOutline v-else />
        </n-icon>
        <span>{{ store.engineBusy ? '处理中...' : store.isEngineRunning ? '停止引擎' : '启动引擎' }}</span>
      </button>

      <button type="button" class="am-pill-btn" @click="store.showEngineManager = true">
        <n-icon size="13"><CloudDownloadOutline /></n-icon>
        <span>引擎管理</span>
      </button>

      <button type="button" class="am-pill-btn" @click="openSettings">
        <n-icon size="13"><SettingsOutline /></n-icon>
        <span>设置</span>
      </button>

      <button
        type="button"
        class="am-icon-btn"
        :title="store.isDark ? '切换到浅色外观' : '切换到深色外观'"
        @click="store.toggleTheme($event)"
      >
        <n-icon size="14">
          <SunnyOutline v-if="store.isDark" />
          <MoonOutline v-else />
        </n-icon>
      </button>
    </div>
  </header>
</template>
