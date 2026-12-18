<script setup>
import { ref, watch } from 'vue'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()
const manifestUrl = ref('')
const fetchedManifest = ref(null)
const appManifestUrl = ref('')
const offlineZipPath = ref('')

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

async function handleCheckApp() {
  await store.checkAppUpdate(appManifestUrl.value.trim())
}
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

      <div class="am-section-title">一、在线断点下载引擎</div>
      <div class="am-group-card am-card-pad" style="margin-bottom: 14px">
        <div class="am-row-desc" style="margin-bottom: 8px">
          填写 GitHub Release 或内网镜像的 engine-manifest.json 地址（支持 HTTP Range 断点续传与 SHA-256 校验）
        </div>
        <div class="am-path-control">
          <n-input v-model:value="manifestUrl" size="small" placeholder="https://.../engine-manifest.json" />
          <button type="button" class="am-pill-btn" :disabled="store.updaterBusy" @click="handleCheckRemoteManifest">
            拉取清单
          </button>
        </div>

        <div v-if="fetchedManifest" style="margin-top: 10px">
          <div class="am-between">
            <span class="am-row-title">版本 {{ fetchedManifest.version }} ({{ fetchedManifest.engineType }})</span>
            <span class="am-small am-secondary">{{ formatMB(fetchedManifest.size) }}</span>
          </div>
          <div v-if="fetchedManifest.notes" class="am-row-desc">{{ fetchedManifest.notes }}</div>
          <div class="am-action-bar" style="margin-top: 10px">
            <button
              type="button"
              class="am-pill-btn solid-accent"
              :disabled="store.updaterBusy"
              @click="store.startOnlineEngineInstall(manifestUrl)"
            >
              {{ store.updaterBusy && store.updaterMode === 'online' ? '安装中...' : '下载并安装此版本' }}
            </button>
            <button v-if="store.updaterBusy && store.updaterMode === 'online'" type="button" class="am-pill-btn danger" @click="store.cancelOnlineEngineInstall">
              暂停下载 (保留断点)
            </button>
          </div>
        </div>

        <div v-if="store.updaterBusy && store.updaterProgress" style="margin-top: 10px">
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
          适用于纯内网无网络机器：自动识别同目录 manifest 核验 SHA-256、重定位路径并探活激活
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
            {{ store.updaterBusy && store.updaterMode === 'offline' ? '导入中...' : '离线导入' }}
          </button>
        </div>
      </div>

      <div class="am-section-title">三、已安装版本与回滚管理 ({{ store.engineVersions.length }})</div>
      <div class="am-group-card" style="margin-bottom: 14px">
        <div v-if="store.engineVersions.length === 0" class="am-card-pad am-row-desc">
          当前 EnginesDir 下暂无版本化目录（若使用阶段 0.5 裸目录，可点此导包或继续使用）
        </div>
        <template v-for="(v, i) in store.engineVersions" :key="v.version">
          <div v-if="i > 0" class="am-divider"></div>
          <div class="am-form-row compact">
            <div style="min-width: 0">
              <div class="am-row-compact">
                <span class="am-row-title">{{ v.version }}</span>
                <span v-if="v.isActive" class="am-chip ok">当前使用</span>
                <span v-else-if="v.isPrevious" class="am-chip">回滚备份</span>
              </div>
              <div class="am-row-desc">{{ formatMB(v.sizeBytes) }} · {{ v.engineType }}</div>
            </div>
            <div class="am-row-compact">
              <button
                v-if="!v.isActive"
                type="button"
                class="am-pill-btn"
                :disabled="store.isEngineRunning"
                @click="store.switchEngineVersion(v.version)"
              >
                切换
              </button>
              <button
                v-if="!v.isActive"
                type="button"
                class="am-pill-btn danger"
                @click="store.deleteEngineVersion(v.version)"
              >
                清理
              </button>
            </div>
          </div>
        </template>
      </div>

      <div class="am-section-title">四、AeroMesh 客户端版本自检</div>
      <div class="am-group-card am-card-pad">
        <div class="am-between" style="margin-bottom: 8px">
          <span class="am-row-title">当前客户端版本：{{ store.overview?.version || '0.1.0-dev' }}</span>
          <span class="am-row-desc">离线时自动静默跳过，绝不阻塞使用</span>
        </div>
        <div class="am-path-control">
          <n-input v-model:value="appManifestUrl" size="small" placeholder="可选：app-manifest.json 地址" />
          <button type="button" class="am-pill-btn" @click="handleCheckApp">检查更新</button>
        </div>
        <div v-if="store.appUpdateResult" class="am-row-desc" style="margin-top: 8px">
          <template v-if="store.appUpdateResult.hasUpdate">
            发现新版本：{{ store.appUpdateResult.manifest?.version }}（{{ store.appUpdateResult.manifest?.notes }}）
          </template>
          <template v-else-if="store.appUpdateResult.offlineOrError">
            检查跳过（离线或未配置）：{{ store.appUpdateResult.offlineOrError }}
          </template>
          <template v-else>
            当前已是最新版本
          </template>
        </div>
      </div>
    </n-drawer-content>
  </n-drawer>
</template>
