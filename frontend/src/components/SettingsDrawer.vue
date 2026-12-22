<script setup>
import { computed, ref, watch } from 'vue'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()

const editEnginesDir = ref('')
const editWorkDir = ref('')
const editAutoQueue = ref(true)
const editParallelQueue = ref(1)
const editAutoThreads = ref(true)
const editMaxConcurrency = ref(8)
const editPreventSleep = ref(true)
const editDeleteOutputOnRemove = ref(false)

const maxAllowedQueue = computed(() => store.overview?.plan?.maxAllowedQueue || 2)
const maxAllowedThreads = computed(() => store.overview?.plan?.maxAllowedThreads || 16)

function syncFromOverview() {
  const ov = store.overview
  if (!ov) return
  editEnginesDir.value = ov.config.enginesDir
  editWorkDir.value = ov.config.workDir
  editAutoQueue.value = (ov.config.parallelQueue || 0) === 0
  editParallelQueue.value = ov.config.parallelQueue > 0 ? ov.config.parallelQueue : (ov.plan?.effectiveParallelQueue || 1)
  editAutoThreads.value = (ov.config.maxConcurrency || 0) === 0
  editMaxConcurrency.value = ov.config.maxConcurrency > 0 ? ov.config.maxConcurrency : (ov.plan?.effectiveMaxConcurrency || 8)
  editPreventSleep.value = ov.config.preventSleep ?? true
  editDeleteOutputOnRemove.value = ov.config.deleteOutputOnRemove ?? false
}

watch(() => store.showSettings, (open) => {
  if (open) syncFromOverview()
})

async function pickDir(which) {
  const cur = which === 'engines' ? editEnginesDir.value : editWorkDir.value
  const picked = await store.pickDirectory(cur)
  if (!picked) return
  if (which === 'engines') editEnginesDir.value = picked
  else editWorkDir.value = picked
}

async function handleSave() {
  const rawQ = Number(editParallelQueue.value)
  const rawT = Number(editMaxConcurrency.value)
  const pq = editAutoQueue.value ? 0 : Math.min(maxAllowedQueue.value, Math.max(1, Math.round(Number.isFinite(rawQ) ? rawQ : 1)))
  const mc = editAutoThreads.value ? 0 : Math.min(maxAllowedThreads.value, Math.max(1, Math.round(Number.isFinite(rawT) ? rawT : 2)))
  await store.saveSettings(editEnginesDir.value, editWorkDir.value, pq, mc, Boolean(editPreventSleep.value), Boolean(editDeleteOutputOnRemove.value))
}
</script>

<template>
  <n-drawer v-model:show="store.showSettings" :width="480" placement="right">
    <n-drawer-content title="引擎与算力设置">
      <div v-if="store.overview?.plan" class="am-group-card am-card-pad" style="margin-bottom: 12px">
        <div class="am-row-title">本机硬件自动调度摘要</div>
        <div class="am-row-desc" style="margin-top: 4px">{{ store.overview.plan.summary }}</div>
      </div>

      <n-alert v-if="store.overview?.plan?.warning" type="warning" :bordered="false" style="margin-bottom: 12px">
        {{ store.overview.plan.warning }}
      </n-alert>

      <n-alert v-if="store.settingsError" type="error" :bordered="false" style="margin-bottom: 12px">
        {{ store.settingsError }}
      </n-alert>

      <div class="am-group-card">
        <div class="am-form-row vertical">
          <div class="am-row-title">引擎包目录 (EnginesDir)</div>
          <div class="am-row-desc" style="margin-bottom: 6px">存放解耦的 ODX + NodeODX 便携运行时</div>
          <div class="am-path-control" style="width: 100%">
            <n-input v-model:value="editEnginesDir" size="small" />
            <button type="button" class="am-pill-btn" @click="pickDir('engines')">选择</button>
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row vertical">
          <div class="am-row-title">工作区目录 (WorkDir)</div>
          <div class="am-row-desc" style="margin-bottom: 6px">自动管理 tasks.json、data 与 tmp（修改目录需先停止引擎）</div>
          <div class="am-path-control" style="width: 100%">
            <n-input v-model:value="editWorkDir" size="small" />
            <button type="button" class="am-pill-btn" @click="pickDir('work')">选择</button>
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">同时运行任务数 (-q)</div>
            <div class="am-row-desc">自动按内存分配（本机手动上限 {{ maxAllowedQueue }}）</div>
          </div>
          <div class="am-row-control am-row-end" style="gap: 8px; align-items: center">
            <span class="am-small am-secondary">自动</span>
            <n-switch v-model:value="editAutoQueue" size="small" />
            <n-input-number v-if="!editAutoQueue" v-model:value="editParallelQueue" :min="1" :max="maxAllowedQueue" size="small" style="width: 78px" />
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">单任务计算线程数</div>
            <div class="am-row-desc">自动按核数÷并发数计算（本机上限 {{ maxAllowedThreads }}）</div>
          </div>
          <div class="am-row-control am-row-end" style="gap: 8px; align-items: center">
            <span class="am-small am-secondary">自动</span>
            <n-switch v-model:value="editAutoThreads" size="small" />
            <n-input-number v-if="!editAutoThreads" v-model:value="editMaxConcurrency" :min="1" :max="maxAllowedThreads" size="small" style="width: 78px" />
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">运行中阻止系统休眠</div>
            <div class="am-row-desc">长任务通宵/跑两天时防止电脑自动睡眠中断</div>
          </div>
          <div class="am-row-control am-row-end">
            <n-switch v-model:value="editPreventSleep" size="small" />
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">移除任务时默认删除磁盘成果</div>
            <div class="am-row-desc">开启后移除弹窗默认勾选删除成果目录（仅删输出目录，不删原始照片）</div>
          </div>
          <div class="am-row-control am-row-end">
            <n-switch v-model:value="editDeleteOutputOnRemove" size="small" />
          </div>
        </div>
      </div>

      <button
        type="button"
        class="am-pill-btn solid-accent"
        style="width: 100%; justify-content: center; margin-top: 14px; height: 32px"
        @click="handleSave"
      >
        保存并应用设置
      </button>
    </n-drawer-content>
  </n-drawer>
</template>
