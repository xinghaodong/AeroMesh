<script setup>
import { ref } from 'vue'
import { useAppStore } from '../stores/appStore'

const store = useAppStore()
const taskName = ref('')
const photoDir = ref('')
const preset = ref('standard')

async function pickPhotoDir() {
  const picked = await store.pickDirectory(photoDir.value)
  if (picked) photoDir.value = picked
}

async function submit(keepOpen) {
  const ok = await store.enqueueTask(taskName.value, photoDir.value, preset.value)
  if (!ok) return
  taskName.value = ''
  photoDir.value = ''
  if (!keepOpen) {
    store.showNewTask = false
  }
}
</script>

<template>
  <n-drawer v-model:show="store.showNewTask" :width="470" placement="right">
    <n-drawer-content title="新建三维重建任务">
      <n-alert v-if="store.newTaskError" type="error" :bordered="false" style="margin-bottom: 12px">
        {{ store.newTaskError }}
      </n-alert>

      <div class="am-group-card">
        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">任务名称</div>
            <div class="am-row-desc">留空默认使用文件夹名</div>
          </div>
          <div class="am-row-control">
            <n-input v-model:value="taskName" size="small" placeholder="例如：测区 A-01" />
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">建模方案</div>
            <div class="am-row-desc">
              {{ preset === 'fast' ? '快速预览网格 + 3D Tiles' : 'KTX2 3D Tiles + DSM/DTM + 正射' }}
            </div>
          </div>
          <div class="am-row-control am-row-end">
            <div class="am-segmented">
              <button type="button" class="am-seg-item" :class="{ active: preset === 'fast' }" @click="preset = 'fast'">
                极速预览
              </button>
              <button type="button" class="am-seg-item" :class="{ active: preset === 'standard' }" @click="preset = 'standard'">
                标准三维
              </button>
            </div>
          </div>
        </div>

        <div class="am-divider"></div>

        <div class="am-form-row">
          <div class="am-row-label">
            <div class="am-row-title">航拍照片目录</div>
            <div class="am-row-desc">支持 JPG / PNG / TIF</div>
          </div>
          <div class="am-row-control am-path-control">
            <n-input v-model:value="photoDir" size="small" placeholder="选择照片文件夹..." />
            <button type="button" class="am-pill-btn" @click="pickPhotoDir">选择</button>
          </div>
        </div>
      </div>

      <div class="am-drawer-actions">
        <button
          type="button"
          class="am-pill-btn solid-accent"
          style="flex: 1; justify-content: center"
          :disabled="!photoDir || !store.isEngineRunning || store.taskSubmitting"
          @click="submit(false)"
        >
          加入队列
        </button>
        <button
          type="button"
          class="am-pill-btn"
          :disabled="!photoDir || !store.isEngineRunning || store.taskSubmitting"
          @click="submit(true)"
        >
          入队并继续添加
        </button>
      </div>
    </n-drawer-content>
  </n-drawer>
</template>
