<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useMessage } from 'naive-ui'
import { Browser } from '@wailsio/runtime'
import { useAppStore } from '../stores/appStore'

const DEFAULT_ENGINE_MANIFEST_URL =
  'https://github.com/xinghaodong/AeroMesh/releases/latest/download/engine-manifest.json'
const DEFAULT_APP_MANIFEST_URL = DEFAULT_ENGINE_MANIFEST_URL.replace(
  '/engine-manifest.json',
  '/app-manifest.json'
)
const DEFAULT_APP_RELEASES_URL = DEFAULT_ENGINE_MANIFEST_URL.replace(
  '/latest/download/engine-manifest.json',
  ''
)

const store = useAppStore()
const message = useMessage()
const manifestUrl = ref(DEFAULT_ENGINE_MANIFEST_URL)
const fetchedManifest = ref(null)
const appManifestUrl = ref(DEFAULT_APP_MANIFEST_URL)
const checkingAppUpdate = ref(false)
const offlineZipPath = ref('')
const justSwitchedVersion = ref('')
let switchFlashTimer = null

const appUpdatePhaseLabel = computed(() => {
  switch (store.appUpdatePhase) {
    case 'checking':
      return '正在检查更新清单...'
    case 'downloading': {
      const p = store.appUpdateProgress
      const pct = p?.percent ? p.percent.toFixed(1) : '0.0'
      const speed = p?.rate > 0 ? ` · ${(p.rate / 1024 / 1024).toFixed(1)} MB/s` : ''
      return `正在下载新版 ${pct}%${speed}`
    }
    case 'verifying':
      return '正在校验 SHA-256...'
    case 'installing':
      return '正在准备替换程序...'
    case 'ready':
      return '校验通过，即将自动重启完成更新...'
    default:
      return ''
  }
})

const canCancelAppUpdate = computed(
  () => store.appUpdateBusy && ['checking', 'downloading'].includes(store.appUpdatePhase)
)

const enginesDir = computed(() => store.overview?.config?.enginesDir || '')

const matchedInstalledVersion = computed(() => {
  const ver = fetchedManifest.value?.version?.trim()
  if (!ver) return null
  return store.engineVersions.find((v) => v.version === ver) || null
})

// 若远程与本地都记录了 SHA-256 且一致（或任一方未记录），视为同构建已安装，避免重复下载。
const isSameBuildInstalled = computed(() => {
  const installed = matchedInstalledVersion.value
  const remote = fetchedManifest.value
  if (!installed || !remote) return false
  const localSha = (installed.sha256 || '').trim().toLowerCase()
  const remoteSha = (remote.sha256 || '').trim().toLowerCase()
  return !localSha || !remoteSha || localSha === remoteSha
})

const onlineDownloadInProgress = computed(() => store.updaterBusy && store.updaterMode === 'online')
const offlineImportInProgress = computed(() => store.updaterBusy && store.updaterMode === 'offline')

watch(
  () => store.showEngineManager,
  async (open) => {
    if (open) {
      store.updaterError = ''
      await store.refreshEngineVersions()
    }
  }
)

function formatMB(bytes) {
  if (!bytes) return '0 MB'
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

async function handleCheckRemoteManifest() {
  if (!manifestUrl.value.trim()) {
    store.updaterError = '请输入 engine-manifest.json 地址'
    return
  }
  try {
    fetchedManifest.value = await store.fetchManifest(manifestUrl.value.trim())
  } catch (err) {
    store.updaterError = err?.message || String(err)
  }
}

async function handlePickZip() {
  const picked = await store.pickArchiveFile()
  if (picked) offlineZipPath.value = picked
}

async function handleImportZip() {
  if (!offlineZipPath.value) return
  await store.importLocalEngine(offlineZipPath.value)
}

async function handleOpenFolder(dir) {
  store.updaterError = ''
  const errMsg = await store.openFolder(dir)
  if (errMsg) store.updaterError = `打开目录失败：${errMsg}`
}

function resetManifestUrl() {
  manifestUrl.value = DEFAULT_ENGINE_MANIFEST_URL
}

async function handleSwitchVersion(version) {
  const ok = await store.switchEngineVersion(version)
  if (!ok) return
  justSwitchedVersion.value = version
  clearTimeout(switchFlashTimer)
  switchFlashTimer = setTimeout(() => {
    if (justSwitchedVersion.value === version) justSwitchedVersion.value = ''
  }, 1500)
  message.success(`已切换当前引擎为 ${version}`)
}

function resetAppManifestUrl() {
  appManifestUrl.value = DEFAULT_APP_MANIFEST_URL
}

async function handleCheckApp() {
  checkingAppUpdate.value = true
  try {
    await store.checkAppUpdate(appManifestUrl.value.trim())
  } finally {
    checkingAppUpdate.value = false
  }
}

async function handleStartAppUpdate() {
  const ok = await store.startAppSelfUpdate(appManifestUrl.value.trim())
  if (!ok && store.appUpdateError) {
    message.warning(store.appUpdateError)
  }
}

async function openExternalUrl(url) {
  const target = (url || '').trim() || DEFAULT_APP_RELEASES_URL
  try {
    await Browser.OpenURL(target)
  } catch {
    window.open(target, '_blank', 'noopener')
  }
}

onBeforeUnmount(() => {
  clearTimeout(switchFlashTimer)
})
</script>

<template>
  <n-drawer v-model:show="store.showEngineManager" :width="520" placement="right">
    <n-drawer-content title="引擎中心与版本治理">
      <n-alert v-if="store.updaterError" type="error" :bordered="false" style="margin-bottom: 12px">
        {{ store.updaterError }}
      </n-alert>
      <n-alert v-if="store.updaterNotice" type="success" :bordered="false" style="margin-bottom: 12px">
        {{ store.updaterNotice }}
      </n-alert>
      <n-alert v-if="store.vcRedistPending" type="warning" :bordered="false" style="margin-bottom: 12px">
        <div>当前系统缺少 OpenMP / VC++ 运行库，已自带安装包。</div>
        <button type="button" class="am-pill-btn solid-accent" style="margin-top: 8px" @click="store.runVCRedistInstall">
          一键静默补装 vc_redist.x64.exe
        </button>
      </n-alert>

      <div class="am-section-title">一、在线下载引擎</div>
      <div class="am-group-card am-card-pad" style="margin-bottom: 14px">
        <div class="am-row-desc" style="margin-bottom: 8px">
          填写清单地址（默认官方 GitHub，可改内网镜像）
        </div>
        <div class="am-path-control">
          <n-input v-model:value="manifestUrl" size="small" :placeholder="DEFAULT_ENGINE_MANIFEST_URL" />
          <button
            v-if="manifestUrl.trim() !== DEFAULT_ENGINE_MANIFEST_URL"
            type="button"
            class="am-pill-btn"
            :disabled="store.updaterBusy"
            @click="resetManifestUrl"
          >
            默认地址
          </button>
          <button type="button" class="am-pill-btn" :disabled="store.updaterBusy" @click="handleCheckRemoteManifest">
            拉取清单
          </button>
        </div>

        <div v-if="fetchedManifest" style="margin-top: 10px">
          <div class="am-between">
            <div class="am-row-compact">
              <span class="am-row-title">版本 {{ fetchedManifest.version }} ({{ fetchedManifest.engineType }})</span>
              <span v-if="isSameBuildInstalled && matchedInstalledVersion?.isActive" class="am-chip ok">当前已安装</span>
              <span v-else-if="isSameBuildInstalled" class="am-chip">本地已下载</span>
              <span v-else-if="matchedInstalledVersion" class="am-chip">远程校验有更新</span>
            </div>
            <span class="am-small am-secondary">{{ formatMB(fetchedManifest.size) }}</span>
          </div>
          <div v-if="onlineDownloadInProgress || !isSameBuildInstalled || !matchedInstalledVersion?.isActive" class="am-action-bar" style="margin-top: 10px">
            <template v-if="onlineDownloadInProgress">
              <button type="button" class="am-pill-btn solid-accent" disabled>安装中...</button>
              <button type="button" class="am-pill-btn danger" @click="store.cancelOnlineEngineInstall">
                暂停下载 (保留断点)
              </button>
            </template>
            <n-tooltip v-else-if="isSameBuildInstalled" :disabled="!store.isEngineRunning" placement="top">
              <template #trigger>
                <span style="display: inline-flex">
                  <button
                    type="button"
                    class="am-pill-btn solid-accent"
                    :disabled="store.isEngineRunning || store.updaterBusy || !!store.switchingEngineVersion"
                    @click="handleSwitchVersion(matchedInstalledVersion.version)"
                  >
                    <span v-if="store.switchingEngineVersion === matchedInstalledVersion.version" class="am-spin"></span>
                    <span>{{ store.switchingEngineVersion === matchedInstalledVersion.version ? '切换中...' : '切换到此版本' }}</span>
                  </button>
                </span>
              </template>
              请先停止运行中的引擎再切换版本
            </n-tooltip>
            <button
              v-else
              type="button"
              class="am-pill-btn solid-accent"
              :disabled="store.updaterBusy"
              @click="store.startOnlineEngineInstall(manifestUrl.trim())"
            >
              {{ matchedInstalledVersion ? '更新并覆盖安装' : '下载并安装此版本' }}
            </button>
          </div>
        </div>

        <div v-if="onlineDownloadInProgress && store.updaterProgress" style="margin-top: 10px">
          <div class="am-between am-small am-secondary">
            <span>{{ store.updaterProgress.message || store.updaterProgress.phase }}</span>
            <span v-if="store.updaterProgress.total > 0">
              {{ formatMB(store.updaterProgress.downloaded) }} / {{ formatMB(store.updaterProgress.total) }}
              ({{ store.updaterProgress.speedMBps.toFixed(1) }} MB/s)
            </span>
          </div>
          <n-progress
            type="line"
            :show-indicator="false"
            :height="6"
            :percentage="Math.round(store.updaterProgress.percent || 0)"
            style="margin-top: 6px"
          />
        </div>
      </div>

      <div class="am-section-title">二、内网离线导入 (.zip)</div>
      <div class="am-group-card am-card-pad" style="margin-bottom: 14px">
        <div class="am-row-desc" style="margin-bottom: 8px">
          适用于无外网环境：选择本地引擎 .zip 压缩包导入
        </div>
        <div class="am-path-control">
          <n-input v-model:value="offlineZipPath" size="small" placeholder="选择本地引擎压缩包 (.zip)..." />
          <button type="button" class="am-pill-btn" :disabled="store.updaterBusy" @click="handlePickZip">浏览</button>
          <button
            type="button"
            class="am-pill-btn solid-accent"
            :disabled="!offlineZipPath || store.updaterBusy"
            @click="handleImportZip"
          >
            {{ offlineImportInProgress ? '导入中...' : '离线导入' }}
          </button>
        </div>
        <div v-if="offlineImportInProgress && store.updaterProgress" style="margin-top: 10px">
          <div class="am-between am-small am-secondary">
            <span>{{ store.updaterProgress.message || store.updaterProgress.phase }}</span>
            <span v-if="store.updaterProgress.total > 0">
              {{ formatMB(store.updaterProgress.downloaded) }} / {{ formatMB(store.updaterProgress.total) }}
              <template v-if="store.updaterProgress.speedMBps > 0">
                ({{ store.updaterProgress.speedMBps.toFixed(1) }} MB/s)
              </template>
            </span>
          </div>
          <n-progress
            type="line"
            :show-indicator="false"
            :height="6"
            :percentage="Math.round(store.updaterProgress.percent || 0)"
            style="margin-top: 6px"
          />
        </div>
      </div>

      <div class="am-section-header">
        <div class="am-section-title">三、已安装版本与回滚管理 ({{ store.engineVersions.length }})</div>
        <span v-if="store.isEngineRunning" class="am-inline-hint">引擎运行中，切换需先停止引擎</span>
      </div>
      <div class="am-group-card" style="margin-bottom: 14px">
        <div class="am-form-row compact">
          <div style="min-width: 0; flex: 1">
            <div class="am-row-title">引擎安装目录 (EnginesDir)</div>
            <div class="am-row-desc am-mono" style="word-break: break-all">{{ enginesDir || '未配置目录' }}</div>
          </div>
          <button type="button" class="am-pill-btn" :disabled="!enginesDir" @click="handleOpenFolder(enginesDir)">
            打开目录
          </button>
        </div>
        <div class="am-divider"></div>
        <div v-if="store.engineVersions.length === 0" class="am-card-pad am-row-desc">
          暂未发现已安装引擎，可通过上方在线下载或离线导入
        </div>
        <TransitionGroup v-else name="am-ver-list" tag="div">
          <div
            v-for="v in store.engineVersions"
            :key="v.version"
            class="am-form-row compact am-ver-item"
            :class="{ 'just-switched': v.version === justSwitchedVersion }"
          >
            <div style="min-width: 0; flex: 1">
              <div class="am-row-compact">
                <span class="am-row-title">{{ v.version }}</span>
                <span v-if="v.isActive" class="am-chip ok" :class="{ pop: v.version === justSwitchedVersion }">当前使用</span>
                <span v-else-if="v.isPrevious" class="am-chip">回滚备份</span>
              </div>
              <div class="am-row-desc">{{ formatMB(v.sizeBytes) }} · {{ v.engineType }}</div>
              <div v-if="v.path" class="am-row-desc am-mono" style="word-break: break-all">{{ v.path }}</div>
            </div>
            <div class="am-row-compact">
              <button v-if="v.path" type="button" class="am-pill-btn" @click="handleOpenFolder(v.path)">打开</button>
              <n-tooltip v-if="!v.isActive" :disabled="!store.isEngineRunning" placement="top">
                <template #trigger>
                  <span style="display: inline-flex">
                    <button
                      type="button"
                      class="am-pill-btn"
                      :disabled="store.isEngineRunning || store.updaterBusy || !!store.switchingEngineVersion || store.deletingEngineVersion === v.version"
                      @click="handleSwitchVersion(v.version)"
                    >
                      <span v-if="store.switchingEngineVersion === v.version" class="am-spin"></span>
                      <span>{{ store.switchingEngineVersion === v.version ? '切换中...' : '切换' }}</span>
                    </button>
                  </span>
                </template>
                请先停止运行中的引擎再切换版本
              </n-tooltip>
              <n-popconfirm
                v-if="!v.isActive"
                placement="top-end"
                positive-text="确认清理"
                negative-text="取消"
                :positive-button-props="{ type: 'error', size: 'tiny' }"
                :negative-button-props="{ size: 'tiny' }"
                @positive-click="store.deleteEngineVersion(v.version)"
              >
                <template #trigger>
                  <button
                    type="button"
                    class="am-pill-btn danger"
                    :disabled="store.updaterBusy || !!store.switchingEngineVersion || store.deletingEngineVersion === v.version"
                  >
                    <span v-if="store.deletingEngineVersion === v.version" class="am-spin"></span>
                    <span>{{ store.deletingEngineVersion === v.version ? '清理中...' : '清理' }}</span>
                  </button>
                </template>
                确认删除引擎 {{ v.version }}（{{ formatMB(v.sizeBytes) }}）？该版本目录将从磁盘永久移除。
              </n-popconfirm>
            </div>
          </div>
        </TransitionGroup>
      </div>

      <div class="am-section-title">四、AeroMesh 客户端版本自检</div>
      <div class="am-group-card am-card-pad">
        <div class="am-between" style="margin-bottom: 8px">
          <span class="am-row-title">当前客户端版本：{{ store.overview?.version || '0.1.0-dev' }}</span>
          <span class="am-row-desc">离线时自动静默跳过，绝不阻塞使用</span>
        </div>
        <div class="am-path-control">
          <n-input
            v-model:value="appManifestUrl"
            size="small"
            :disabled="store.appUpdateBusy"
            :placeholder="DEFAULT_APP_MANIFEST_URL"
          />
          <button
            v-if="appManifestUrl.trim() !== DEFAULT_APP_MANIFEST_URL"
            type="button"
            class="am-pill-btn"
            :disabled="checkingAppUpdate || store.appUpdateBusy"
            @click="resetAppManifestUrl"
          >
            默认地址
          </button>
          <button
            type="button"
            class="am-pill-btn"
            :disabled="checkingAppUpdate || store.appUpdateBusy"
            @click="handleCheckApp"
          >
            <span v-if="checkingAppUpdate" class="am-spin"></span>
            <span>{{ checkingAppUpdate ? '检查中...' : '检查更新' }}</span>
          </button>
        </div>

        <div v-if="store.appUpdateBusy" style="margin-top: 10px">
          <div class="am-between am-row-desc" style="margin-bottom: 4px">
            <span>{{ appUpdatePhaseLabel }}</span>
            <button
              v-if="canCancelAppUpdate"
              type="button"
              class="am-pill-btn"
              @click="store.cancelAppSelfUpdate()"
            >
              取消
            </button>
          </div>
          <n-progress
            type="line"
            :percentage="Number((store.appUpdateProgress?.percent || 0).toFixed(1))"
            :show-indicator="false"
            :processing="store.appUpdatePhase !== 'ready'"
            :height="6"
          />
        </div>

        <div v-if="store.appUpdateNotice && !store.appUpdateBusy" class="am-row-desc" style="margin-top: 8px">
          {{ store.appUpdateNotice }}
        </div>
        <div v-if="store.appUpdateError && !store.appUpdateBusy" class="am-row-desc" style="margin-top: 8px">
          <div class="am-between">
            <span style="color: var(--n-error-color, #e05d5d)">更新未完成：{{ store.appUpdateError }}</span>
            <button
              type="button"
              class="am-pill-btn"
              @click="openExternalUrl(store.appUpdateResult?.manifest?.urls?.[0] || DEFAULT_APP_RELEASES_URL)"
            >
              手动下载
            </button>
          </div>
        </div>

        <div v-if="store.appUpdateResult && !store.appUpdateBusy" class="am-row-desc" style="margin-top: 8px">
          <template v-if="store.appUpdateResult.hasUpdate">
            <div class="am-between" style="gap: 8px">
              <span>
                发现新版本：<strong>{{ store.appUpdateResult.manifest?.version }}</strong>
                <template v-if="store.appUpdateResult.manifest?.size">（{{ formatMB(store.appUpdateResult.manifest.size) }}）</template>
              </span>
              <div style="display: flex; gap: 6px; flex-shrink: 0">
                <button
                  type="button"
                  class="am-pill-btn"
                  @click="openExternalUrl(store.appUpdateResult.manifest?.urls?.[0] || DEFAULT_APP_RELEASES_URL)"
                >
                  手动下载
                </button>
                <button
                  type="button"
                  class="am-pill-btn solid-accent"
                  @click="handleStartAppUpdate"
                >
                  立即更新并重启
                </button>
              </div>
            </div>
            <div v-if="store.appUpdateResult.manifest?.notes" style="margin-top: 4px">
              {{ store.appUpdateResult.manifest.notes }}
            </div>
          </template>
          <template v-else-if="store.appUpdateResult.offlineOrError">
            <div class="am-between">
              <span>检查未完成：{{ store.appUpdateResult.offlineOrError }}</span>
              <button type="button" class="am-pill-btn" @click="openExternalUrl(DEFAULT_APP_RELEASES_URL)">
                打开发布页
              </button>
            </div>
          </template>
          <template v-else>
            当前已是最新版本
          </template>
        </div>
      </div>
    </n-drawer-content>
  </n-drawer>
</template>
