<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useMessage } from 'naive-ui'
import { Browser } from '@wailsio/runtime'
import { useAppStore } from '../stores/appStore'

const IS_OFFLINE_BUILD = import.meta.env.VITE_OFFLINE_BUILD === 'true'
const DEFAULT_ENGINE_MANIFEST_URL = IS_OFFLINE_BUILD
  ? ''
  : 'https://github.com/xinghaodong/AeroMesh/releases/latest/download/engine-manifest.json'
const DEFAULT_APP_MANIFEST_URL = IS_OFFLINE_BUILD
  ? ''
  : DEFAULT_ENGINE_MANIFEST_URL.replace('/engine-manifest.json', '/app-manifest.json')
const DEFAULT_APP_RELEASES_URL = IS_OFFLINE_BUILD
  ? ''
  : DEFAULT_ENGINE_MANIFEST_URL.replace('/latest/download/engine-manifest.json', '')
const DEFAULT_SPLAT_MANIFEST_URL = IS_OFFLINE_BUILD
  ? ''
  : DEFAULT_ENGINE_MANIFEST_URL.replace('/engine-manifest.json', '/splat-manifest.json')

const store = useAppStore()
const message = useMessage()
const manifestUrl = ref(DEFAULT_ENGINE_MANIFEST_URL)
const fetchedManifest = ref(null)
const splatManifestUrl = ref(DEFAULT_SPLAT_MANIFEST_URL)
const fetchedSplatManifest = ref(null)
const splatOfflineZipPath = ref('')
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
const splatOnlineInProgress = computed(() => store.splatUpdaterBusy && store.splatUpdaterMode === 'online')
const splatOfflineInProgress = computed(() => store.splatUpdaterBusy && store.splatUpdaterMode === 'offline')

const isSameSplatBuildInstalled = computed(() => {
  const st = store.splatToolchain
  const remote = fetchedSplatManifest.value
  if (!st || st.source !== 'managed' || !remote) return false
  const localVer = (st.installedVersion || '').trim()
  const remoteVer = (remote.version || '').trim()
  if (!localVer || !remoteVer || localVer !== remoteVer) return false
  const localSha = (st.installedSha256 || '').trim().toLowerCase()
  const remoteSha = (remote.sha256 || '').trim().toLowerCase()
  return !localSha || !remoteSha || localSha === remoteSha
})

watch(
  () => store.showEngineManager,
  async (open) => {
    if (open) {
      store.updaterError = ''
      store.splatUpdaterError = ''
      await Promise.all([store.refreshEngineVersions(), store.refreshSplatToolchain()])
    }
  }
)

function formatMB(bytes) {
  if (!bytes) return '0 MB'
  return `${(bytes / (1024 * 1024)).toFixed(1)} MB`
}

function confirmInsecureManifestUrl(url, actionLabel) {
  try {
    const parsed = new URL(url)
    if (parsed.protocol === 'http:') {
      return window.confirm(
        `安全提示：${actionLabel}使用明文 HTTP 地址（${parsed.host}）。\n传输内容可能被中间人篡改，进而下载并执行恶意程序；仅建议在可信内网使用。\n确定继续吗？`
      )
    }
  } catch {
    // 非法地址交给后端统一报错
  }
  return true
}

async function handleCheckRemoteManifest() {
  const url = manifestUrl.value.trim()
  if (!url) {
    store.updaterError = '请输入 engine-manifest.json 地址'
    return
  }
  if (!confirmInsecureManifestUrl(url, '引擎清单')) return
  try {
    fetchedManifest.value = await store.fetchManifest(url)
  } catch (err) {
    store.updaterError = err?.message || String(err)
  }
}

function handleStartEngineInstall() {
  const url = manifestUrl.value.trim()
  if (!confirmInsecureManifestUrl(url, '引擎下载安装')) return
  store.startOnlineEngineInstall(url)
}

async function handlePickZip() {
  const picked = await store.pickArchiveFile()
  if (picked) offlineZipPath.value = picked
}

async function handleImportZip() {
  if (!offlineZipPath.value) return
  await store.importLocalEngine(offlineZipPath.value)
}

async function handleCheckSplatManifest() {
  const url = splatManifestUrl.value.trim()
  if (!url) {
    store.splatUpdaterError = '请输入 splat-manifest.json 地址'
    return
  }
  if (!confirmInsecureManifestUrl(url, '高斯扩展包清单')) return
  try {
    fetchedSplatManifest.value = await store.fetchSplatManifest(url)
  } catch (err) {
    store.splatUpdaterError = err?.message || String(err)
  }
}

function handleStartSplatInstall() {
  const url = splatManifestUrl.value.trim()
  if (!confirmInsecureManifestUrl(url, '高斯扩展包下载安装')) return
  store.startOnlineSplatInstall(url)
}

async function handlePickSplatZip() {
  const picked = await store.pickArchiveFile()
  if (picked) splatOfflineZipPath.value = picked
}

async function handleImportSplatZip() {
  if (!splatOfflineZipPath.value) return
  await store.importLocalSplatPack(splatOfflineZipPath.value)
}

function resetSplatManifestUrl() {
  splatManifestUrl.value = DEFAULT_SPLAT_MANIFEST_URL
}

async function handleOpenFolder(dir) {
  store.updaterError = ''
  const errMsg = await store.openFolder(dir)
  if (errMsg) store.updaterError = `打开目录失败：${errMsg}`
}

async function handleOpenSplatFolder() {
  store.splatUpdaterError = ''
  const st = store.splatToolchain
  let target = ''
  if (st?.source === 'managed' && st?.installDir) {
    target = `${st.installDir}\\current`
  } else if (st?.brushPath) {
    const idx = Math.max(st.brushPath.lastIndexOf('\\'), st.brushPath.lastIndexOf('/'))
    target = idx > 0 ? st.brushPath.slice(0, idx) : st.brushPath
  } else {
    target = st?.installDir || ''
  }
  if (!target) return
  const errMsg = await store.openFolder(target)
  if (errMsg) store.splatUpdaterError = `打开目录失败：${errMsg}`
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
  const url = appManifestUrl.value.trim()
  if (!confirmInsecureManifestUrl(url, '客户端更新清单')) return
  checkingAppUpdate.value = true
  try {
    await store.checkAppUpdate(url)
  } finally {
    checkingAppUpdate.value = false
  }
}

async function handleStartAppUpdate() {
  const url = appManifestUrl.value.trim()
  if (!confirmInsecureManifestUrl(url, '客户端自更新')) return
  const ok = await store.startAppSelfUpdate(url)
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

      <template v-if="!IS_OFFLINE_BUILD">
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
            <n-tooltip v-else-if="isSameBuildInstalled" :disabled="store.activeQueueCount === 0" placement="top">
              <template #trigger>
                <span style="display: inline-flex">
                  <button
                    type="button"
                    class="am-pill-btn solid-accent"
                    :disabled="store.activeQueueCount > 0 || store.updaterBusy || !!store.switchingEngineVersion"
                    @click="handleSwitchVersion(matchedInstalledVersion.version)"
                  >
                    <span v-if="store.switchingEngineVersion === matchedInstalledVersion.version" class="am-spin"></span>
                    <span>{{ store.switchingEngineVersion === matchedInstalledVersion.version ? '切换中...' : '切换到此版本' }}</span>
                  </button>
                </span>
              </template>
              当前有建模任务正在运行，请等待完成后再切换版本
            </n-tooltip>
            <button
              v-else
              type="button"
              class="am-pill-btn solid-accent"
              :disabled="store.updaterBusy"
              @click="handleStartEngineInstall"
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
      </template>

      <div class="am-section-title">{{ IS_OFFLINE_BUILD ? '一、' : '二、' }}内网离线导入 (.zip)</div>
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
        <div class="am-section-title">{{ IS_OFFLINE_BUILD ? '二、' : '三、' }}已安装版本与回滚管理 ({{ store.engineVersions.length }})</div>
        <span v-if="store.activeQueueCount > 0" class="am-inline-hint">有建模任务运行中，暂不可切换版本</span>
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
          {{ IS_OFFLINE_BUILD ? '暂未发现已安装引擎，请通过上方离线导入' : '暂未发现已安装引擎，可通过上方在线下载或离线导入' }}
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
              <n-tooltip v-if="!v.isActive" :disabled="store.activeQueueCount === 0" placement="top">
                <template #trigger>
                  <span style="display: inline-flex">
                    <button
                      type="button"
                      class="am-pill-btn"
                      :disabled="store.activeQueueCount > 0 || store.updaterBusy || !!store.switchingEngineVersion || store.deletingEngineVersion === v.version"
                      @click="handleSwitchVersion(v.version)"
                    >
                      <span v-if="store.switchingEngineVersion === v.version" class="am-spin"></span>
                      <span>{{ store.switchingEngineVersion === v.version ? '切换中...' : '切换' }}</span>
                    </button>
                  </span>
                </template>
                当前有建模任务正在运行，请等待完成后再切换版本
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

      <template v-if="!IS_OFFLINE_BUILD">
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
      </template>

      <div class="am-section-title" style="margin-top: 14px">{{ IS_OFFLINE_BUILD ? '三、' : '五、' }}高斯泼溅扩展包（Brush + gotiler）</div>
      <div class="am-group-card am-card-pad">
        <n-alert v-if="store.splatUpdaterError" type="error" :bordered="false" style="margin-bottom: 10px">
          {{ store.splatUpdaterError }}
        </n-alert>
        <n-alert v-if="store.splatUpdaterNotice" type="success" :bordered="false" style="margin-bottom: 10px">
          {{ store.splatUpdaterNotice }}
        </n-alert>

        <div class="am-between" style="margin-bottom: 8px; gap: 8px">
          <div style="min-width: 0; flex: 1">
            <div class="am-row-compact">
              <span class="am-row-title">
                {{
                  store.splatToolchain?.source === 'managed'
                    ? `已安装：${store.splatToolchain.installedVersion}`
                    : store.splatToolchain?.ready
                      ? '已检测到本机工具目录'
                      : '尚未安装'
                }}
              </span>
              <span v-if="store.splatToolchain?.ready" class="am-chip ok">可用</span>
              <span v-else class="am-chip">未就绪</span>
            </div>
            <div v-if="store.splatToolchain?.source === 'managed'" class="am-row-desc am-mono" style="word-break: break-all">
              {{ formatMB(store.splatToolchain.installedSizeBytes) }} · {{ store.splatToolchain.installDir }}\current
            </div>
            <div v-else-if="store.splatToolchain?.brushPath" class="am-row-desc am-mono" style="word-break: break-all">
              {{ store.splatToolchain.brushPath }}
            </div>
            <div v-else class="am-row-desc">
              单版本独立安装（不改动 ODX 引擎包），供 3DGS 可视化层使用
            </div>
          </div>
          <div class="am-row-compact" style="flex-shrink: 0">
            <button
              v-if="store.splatToolchain?.ready"
              type="button"
              class="am-pill-btn"
              @click="handleOpenSplatFolder"
            >
              打开目录
            </button>
            <n-popconfirm
              v-if="store.splatToolchain?.source === 'managed'"
              placement="top-end"
              positive-text="确认清理"
              negative-text="取消"
              :positive-button-props="{ type: 'error', size: 'tiny' }"
              :negative-button-props="{ size: 'tiny' }"
              @positive-click="store.deleteSplatPack()"
            >
              <template #trigger>
                <button type="button" class="am-pill-btn danger" :disabled="store.splatUpdaterBusy">清理</button>
              </template>
              确认删除已安装的高斯泼溅扩展包（{{ formatMB(store.splatToolchain.installedSizeBytes) }}）？
            </n-popconfirm>
          </div>
        </div>

        <template v-if="!IS_OFFLINE_BUILD">
          <div class="am-divider" style="margin: 10px 0"></div>

          <div class="am-row-desc" style="margin-bottom: 6px">在线拉取清单安装（支持断点续传）</div>
          <div class="am-path-control">
            <n-input v-model:value="splatManifestUrl" size="small" :placeholder="DEFAULT_SPLAT_MANIFEST_URL" />
            <button
              v-if="splatManifestUrl.trim() !== DEFAULT_SPLAT_MANIFEST_URL"
              type="button"
              class="am-pill-btn"
              :disabled="store.splatUpdaterBusy"
              @click="resetSplatManifestUrl"
            >
              默认地址
            </button>
            <button type="button" class="am-pill-btn" :disabled="store.splatUpdaterBusy" @click="handleCheckSplatManifest">
              拉取清单
            </button>
          </div>

          <div v-if="fetchedSplatManifest" style="margin-top: 8px">
            <div class="am-between">
              <div class="am-row-compact">
                <span class="am-row-title">版本 {{ fetchedSplatManifest.version }}</span>
                <span v-if="isSameSplatBuildInstalled" class="am-chip ok">当前已安装</span>
                <span v-else-if="store.splatToolchain?.source === 'managed'" class="am-chip">远程有更新</span>
              </div>
              <span class="am-small am-secondary">{{ formatMB(fetchedSplatManifest.size) }}</span>
            </div>
            <div v-if="store.splatToolchain?.source === 'local' && !splatOnlineInProgress" class="am-row-desc" style="margin-top: 4px">
              当前使用本机探测目录，如要统一托管可下载覆盖安装。
            </div>
            <div v-if="splatOnlineInProgress || !isSameSplatBuildInstalled" class="am-action-bar" style="margin-top: 8px">
              <template v-if="splatOnlineInProgress">
                <button type="button" class="am-pill-btn solid-accent" disabled>安装中...</button>
                <button type="button" class="am-pill-btn danger" @click="store.cancelOnlineSplatInstall">
                  暂停下载
                </button>
              </template>
              <button
                v-else
                type="button"
                class="am-pill-btn solid-accent"
                :disabled="store.splatUpdaterBusy"
                @click="handleStartSplatInstall"
              >
                {{ store.splatToolchain?.source === 'managed' ? '更新并覆盖安装' : '下载并安装' }}
              </button>
            </div>
          </div>
        </template>

        <div v-if="store.splatUpdaterBusy && store.splatUpdaterProgress" style="margin-top: 8px">
          <div class="am-between am-small am-secondary">
            <span>{{ store.splatUpdaterProgress.message || store.splatUpdaterProgress.phase }}</span>
            <span v-if="store.splatUpdaterProgress.total > 0">
              {{ formatMB(store.splatUpdaterProgress.downloaded) }} / {{ formatMB(store.splatUpdaterProgress.total) }}
              <template v-if="store.splatUpdaterProgress.speedMBps > 0">
                ({{ store.splatUpdaterProgress.speedMBps.toFixed(1) }} MB/s)
              </template>
            </span>
          </div>
          <n-progress
            type="line"
            :show-indicator="false"
            :height="6"
            :percentage="Math.round(store.splatUpdaterProgress.percent || 0)"
            style="margin-top: 6px"
          />
        </div>

        <div class="am-divider" style="margin: 10px 0"></div>

        <div class="am-row-desc" style="margin-bottom: 6px">内网 / 服务器离线导入 (.zip)</div>
        <div class="am-path-control">
          <n-input v-model:value="splatOfflineZipPath" size="small" placeholder="选择 aeromesh-splat-*.zip..." />
          <button type="button" class="am-pill-btn" :disabled="store.splatUpdaterBusy" @click="handlePickSplatZip">浏览</button>
          <button
            type="button"
            class="am-pill-btn solid-accent"
            :disabled="!splatOfflineZipPath || store.splatUpdaterBusy"
            @click="handleImportSplatZip"
          >
            {{ splatOfflineInProgress ? '导入中...' : '离线导入' }}
          </button>
        </div>
      </div>
    </n-drawer-content>
  </n-drawer>
</template>
