<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { CloseCircleOutline, RefreshOutline, SearchOutline } from '@vicons/ionicons5'
import { useAppStore } from '../stores/appStore'

const props = defineProps({
  show: { type: Boolean, default: false },
  preset: { type: String, default: 'standard' },
  focusOption: { type: String, default: '' },
  overrides: { type: Object, default: () => ({}) }
})

const emit = defineEmits(['update:show', 'update:overrides'])

const store = useAppStore()
const searchQuery = ref('')
const modifiedOnly = ref(false)
const expandedGroups = ref(['perf_misc', 'mesh_texture'])

const boundaryDraft = ref('')
const boundaryError = ref('')
const boundaryInfo = ref(null)
const boundaryValidating = ref(false)
let boundaryValidateTimer = null
let boundaryValidateSeq = 0

const catalog = computed(() => store.optionsCatalog)
const optionsList = computed(() => catalog.value?.options || [])
const groups = computed(() => catalog.value?.groups || [])
const presetDefaults = computed(() => catalog.value?.presetDefaults?.[props.preset] || {})

const overrideCount = computed(() => Object.keys(props.overrides || {}).length)

const visibleGroups = computed(() => {
  const q = searchQuery.value.trim().toLowerCase()
  return groups.value
    .map((g) => {
      const items = optionsList.value.filter((item) => {
        if (item.group !== g.key) return false
        if (modifiedOnly.value && !isModified(item.name)) return false
        if (!q) return true
        return (
          item.name.toLowerCase().includes(q) ||
          (item.label || '').toLowerCase().includes(q) ||
          (item.description || '').toLowerCase().includes(q)
        )
      })
      return { ...g, items }
    })
    .filter((g) => g.items.length > 0)
})

function applyFocusOption() {
  if (props.focusOption) {
    searchQuery.value = props.focusOption
    modifiedOnly.value = false
    expandedGroups.value = visibleGroups.value.map((g) => g.key)
  } else {
    searchQuery.value = ''
  }
}

watch(
  () => props.show,
  async (open) => {
    if (open) {
      applyFocusOption()
      await store.loadOptionsCatalog()
      if (props.show && props.focusOption) {
        expandedGroups.value = visibleGroups.value.map((g) => g.key)
      }
    }
  }
)

watch(
  () => props.focusOption,
  () => {
    if (props.show) {
      applyFocusOption()
    }
  }
)

watch(searchQuery, (q) => {
  if (q.trim() !== '') {
    expandedGroups.value = visibleGroups.value.map((g) => g.key)
  }
})

watch(
  () => props.overrides?.boundary,
  (val) => {
    const incoming = val === null || val === undefined ? '' : String(val)
    if (incoming === boundaryDraft.value) return
    boundaryDraft.value = incoming
    boundaryError.value = ''
    if (!incoming.trim()) {
      boundaryInfo.value = null
      return
    }
    if (boundaryInfo.value?.normalizedGeoJson !== incoming) {
      validateBoundaryDraft(incoming, false)
    }
  },
  { immediate: true }
)

function onBoundaryDraftInput(val) {
  const next = val === null || val === undefined ? '' : String(val)
  boundaryDraft.value = next
  clearTimeout(boundaryValidateTimer)
  if (!next.trim()) {
    boundaryValidateSeq++
    boundaryError.value = ''
    boundaryInfo.value = null
    setOptionValue('boundary', '')
    return
  }
  boundaryValidateTimer = setTimeout(() => {
    validateBoundaryDraft(next, true)
  }, 350)
}

async function validateBoundaryDraft(raw, commitOnValid) {
  const text = (raw ?? boundaryDraft.value).trim()
  if (!text) {
    boundaryValidateSeq++
    boundaryError.value = ''
    boundaryInfo.value = null
    if (commitOnValid) setOptionValue('boundary', '')
    return
  }
  const reqId = ++boundaryValidateSeq
  boundaryValidating.value = true
  try {
    const res = await store.parseBoundaryText(text)
    if (reqId !== boundaryValidateSeq) return
    boundaryError.value = ''
    boundaryInfo.value = res
    if (commitOnValid) {
      boundaryDraft.value = res.normalizedGeoJson
      setOptionValue('boundary', res.normalizedGeoJson)
    }
  } catch (err) {
    if (reqId !== boundaryValidateSeq) return
    boundaryInfo.value = null
    boundaryError.value = err?.message || String(err)
  } finally {
    if (reqId === boundaryValidateSeq) boundaryValidating.value = false
  }
}

async function importBoundaryInAdvanced() {
  boundaryError.value = ''
  boundaryValidating.value = true
  try {
    const res = await store.selectAndParseBoundaryFile()
    if (!res?.normalizedGeoJson) return
    boundaryInfo.value = res
    boundaryDraft.value = res.normalizedGeoJson
    setOptionValue('boundary', res.normalizedGeoJson)
  } catch (err) {
    boundaryError.value = err?.message || String(err)
  } finally {
    boundaryValidating.value = false
  }
}

function clearBoundaryDraft() {
  clearTimeout(boundaryValidateTimer)
  boundaryValidateSeq++
  boundaryDraft.value = ''
  boundaryError.value = ''
  boundaryInfo.value = null
  setOptionValue('boundary', '')
}

function formatBoundaryArea(info) {
  if (!info) return ''
  const sqm = Number(info.areaSqM) || 0
  const mu = Number(info.areaMu) || 0
  const sqmText = sqm >= 10000 ? Math.round(sqm).toLocaleString('zh-CN') : sqm.toFixed(1)
  return `${info.vertexCount} 顶点 · ${sqmText} m²（${mu.toFixed(2)} 亩）`
}

onBeforeUnmount(() => {
  clearTimeout(boundaryValidateTimer)
})

function groupRenderKey(g) {
  return `${g.key}:${g.items.map((i) => i.name).join(',')}`
}

function findSpec(name) {
  return optionsList.value.find((o) => o.name === name) || null
}

function getBaseValue(item) {
  if (!item) return undefined
  if (Object.prototype.hasOwnProperty.call(presetDefaults.value, item.name)) {
    return presetDefaults.value[item.name]
  }
  return item.defaultValue
}

function effectiveValueByName(name) {
  if (Object.prototype.hasOwnProperty.call(props.overrides || {}, name)) {
    return props.overrides[name]
  }
  return getBaseValue(findSpec(name))
}

function isModified(name) {
  return Object.prototype.hasOwnProperty.call(props.overrides || {}, name)
}

function valuesEqual(a, b) {
  if (a === b) return true
  if (typeof a === 'number' || typeof b === 'number') {
    return Number(a) === Number(b)
  }
  return String(a ?? '') === String(b ?? '')
}

function setOptionValue(name, nextVal) {
  const spec = findSpec(name)
  if (spec && (spec.type === 'int' || spec.type === 'float') && nextVal !== null && nextVal !== undefined && nextVal !== '') {
    let num = Number(nextVal)
    if (Number.isFinite(num)) {
      if (spec.min !== undefined && num < spec.min) num = spec.min
      if (spec.max !== undefined && num > spec.max) num = spec.max
      nextVal = spec.type === 'int' ? Math.round(num) : num
    }
  }
  const baseVal = getBaseValue(spec)
  const next = { ...(props.overrides || {}) }
  if (nextVal === null || nextVal === undefined || nextVal === '' || valuesEqual(nextVal, baseVal)) {
    delete next[name]
  } else {
    next[name] = nextVal
  }
  emit('update:overrides', next)
}

function rangeHint(item) {
  if (item.type !== 'int' && item.type !== 'float') return ''
  if (item.min !== undefined && item.max !== undefined) {
    if (item.name === 'split') return '10 ~ 999999（999999=关闭）'
    return `${item.min} ~ ${item.max}`
  }
  if (item.min !== undefined) return `≥ ${item.min}`
  if (item.max !== undefined) return `≤ ${item.max}`
  return ''
}

function dynamicWarning(item) {
  if (item.dangerWarning) return item.dangerWarning
  if (item.name === 'mesh-size' && Number(effectiveValueByName('mesh-size')) > 1000000) {
    return '超过 100 万顶点时，内存占用与 3D Tiles 切片耗时显著增加'
  }
  return ''
}

function resetOption(name) {
  if (name === 'boundary') {
    clearBoundaryDraft()
    return
  }
  if (!isModified(name)) return
  const next = { ...(props.overrides || {}) }
  delete next[name]
  emit('update:overrides', next)
}

function resetAll() {
  clearTimeout(boundaryValidateTimer)
  boundaryValidateSeq++
  boundaryDraft.value = ''
  boundaryError.value = ''
  boundaryInfo.value = null
  emit('update:overrides', {})
}

function selectChoices(item) {
  return (item.choices || []).map((c) => ({ label: c, value: c }))
}

function numberValue(item) {
  const v = effectiveValueByName(item.name)
  const n = Number(v)
  return Number.isFinite(n) ? n : null
}

function stringValue(item) {
  const v = effectiveValueByName(item.name)
  return v === null || v === undefined ? '' : String(v)
}

function boolValue(item) {
  const v = effectiveValueByName(item.name)
  return v === true || v === 'true'
}
</script>

<template>
  <n-drawer :show="show" :width="720" placement="right" @update:show="emit('update:show', $event)">
    <n-drawer-content title="高级 ODX 参数" closable>
      <template #header>
        <div class="am-between" style="width: 100%; padding-right: 12px">
          <div class="am-row-compact">
            <span>高级 ODX 参数</span>
            <span class="am-chip" :class="{ ok: catalog?.source === 'live' }">
              {{ catalog?.source === 'live' ? '实时 /options' : '内置清单' }}
            </span>
            <span v-if="overrideCount > 0" class="am-chip ok">已覆盖 {{ overrideCount }} 项</span>
          </div>
          <button
            type="button"
            class="am-pill-btn"
            :disabled="overrideCount === 0"
            @click="resetAll"
          >
            <n-icon size="12"><RefreshOutline /></n-icon>
            <span>恢复预设默认</span>
          </button>
        </div>
      </template>

      <div class="am-opt-toolbar">
        <div class="am-opt-search">
          <n-icon size="13"><SearchOutline /></n-icon>
          <input v-model="searchQuery" type="text" placeholder="搜索参数名或中文说明（如 split、octree、crop）..." />
          <button v-if="searchQuery" type="button" class="am-inline-copy" title="清空搜索" @click="searchQuery = ''">
            <n-icon size="13"><CloseCircleOutline /></n-icon>
          </button>
        </div>
        <button
          type="button"
          class="am-log-toggle am-opt-filter-btn"
          :class="{ active: modifiedOnly }"
          @click="modifiedOnly = !modifiedOnly"
        >
          仅看已修改 ({{ overrideCount }})
        </button>
      </div>

      <div v-if="visibleGroups.length === 0" class="am-group-card am-card-pad am-row-desc" style="text-align: center">
        {{ modifiedOnly ? '当前尚未覆盖任何预设参数' : '没有匹配的参数项' }}
      </div>

      <n-collapse v-else v-model:expanded-names="expandedGroups" class="am-opt-collapse">
        <n-collapse-item v-for="g in visibleGroups" :key="groupRenderKey(g)" :name="g.key" :title="`${g.label} (${g.items.length})`">
          <div class="am-group-card">
            <div v-for="item in g.items" :key="item.name" class="am-opt-row">
              <div class="am-opt-info">
                  <div class="am-row-compact">
                    <span v-if="isModified(item.name)" class="am-opt-mod-dot" title="已覆盖预设默认值"></span>
                    <span class="am-row-title">{{ item.label }}</span>
                    <span class="am-mono am-opt-name">{{ item.name }}</span>
                  </div>
                  <div class="am-row-desc">
                    {{ item.description }}
                    <span v-if="rangeHint(item)" class="am-mono am-opt-range"> · 范围 {{ rangeHint(item) }}</span>
                  </div>
                  <div v-if="dynamicWarning(item)" class="am-opt-warn">{{ dynamicWarning(item) }}</div>
                  <div v-if="item.name === 'boundary'" class="am-opt-boundary-meta">
                    <div class="am-row-compact" style="flex-wrap: wrap; gap: 6px; margin-top: 6px">
                      <button type="button" class="am-pill-btn" :disabled="boundaryValidating" @click="importBoundaryInAdvanced">
                        导入边界文件
                      </button>
                      <button
                        type="button"
                        class="am-pill-btn"
                        :disabled="!boundaryDraft.trim() || boundaryValidating"
                        @click="validateBoundaryDraft(boundaryDraft, true)"
                      >
                        {{ boundaryValidating ? '校验中...' : '校验并规范化' }}
                      </button>
                      <button
                        v-if="boundaryDraft.trim()"
                        type="button"
                        class="am-pill-btn danger"
                        @click="clearBoundaryDraft"
                      >
                        清除
                      </button>
                    </div>
                    <div v-if="boundaryError" class="am-opt-boundary-err">{{ boundaryError }}</div>
                    <div v-else-if="boundaryInfo?.info" class="am-opt-boundary-ok">
                      校验通过：{{ formatBoundaryArea(boundaryInfo.info) }}
                      <span v-if="boundaryInfo.info.hasInnerRings"> · 含内洞（引擎仅取外环）</span>
                    </div>
                  </div>
                </div>

                <div class="am-opt-control">
                  <button
                    type="button"
                    class="am-inline-copy am-opt-reset"
                    :class="{ hidden: !isModified(item.name) }"
                    :tabindex="isModified(item.name) ? 0 : -1"
                    title="重置为预设默认"
                    @click="resetOption(item.name)"
                  >
                    <n-icon size="12"><RefreshOutline /></n-icon>
                  </button>

                  <div v-if="item.type === 'bool'" class="am-opt-switch-slot">
                    <n-switch
                      size="small"
                      :value="boolValue(item)"
                      @update:value="(v) => setOptionValue(item.name, v)"
                    />
                  </div>
                  <n-select
                    v-else-if="item.type === 'enum'"
                    size="small"
                    class="am-opt-widget"
                    :value="stringValue(item)"
                    :options="selectChoices(item)"
                    @update:value="(v) => setOptionValue(item.name, v)"
                  />
                  <n-input-number
                    v-else-if="item.type === 'int' || item.type === 'float'"
                    size="small"
                    class="am-opt-widget"
                    :value="numberValue(item)"
                    :min="item.min"
                    :max="item.max"
                    :step="item.step || (item.type === 'int' ? 1 : 0.1)"
                    @update:value="(v) => setOptionValue(item.name, v)"
                  />
                  <n-input
                    v-else-if="item.name === 'boundary'"
                    size="small"
                    type="textarea"
                    :autosize="{ minRows: 3, maxRows: 6 }"
                    class="am-opt-widget wide"
                    :status="boundaryError ? 'error' : undefined"
                    placeholder='粘贴 GeoJSON (Polygon/Feature/FeatureCollection) 或 KML 文本...'
                    :value="boundaryDraft"
                    @update:value="onBoundaryDraftInput"
                    @blur="() => boundaryDraft.trim() && validateBoundaryDraft(boundaryDraft, true)"
                  />
                  <n-input
                    v-else
                    size="small"
                    class="am-opt-widget"
                    :value="stringValue(item)"
                    @update:value="(v) => setOptionValue(item.name, v)"
                  />
                </div>
            </div>
          </div>
        </n-collapse-item>
      </n-collapse>

      <div class="am-drawer-actions">
        <div class="am-small am-secondary" style="flex: 1">
          并发线程（<code>max-concurrency</code>）由本机硬件自动调度托管
        </div>
        <button type="button" class="am-pill-btn solid-accent" @click="emit('update:show', false)">
          完成配置
        </button>
      </div>
    </n-drawer-content>
  </n-drawer>
</template>

<style scoped>
.am-opt-boundary-err {
  margin-top: 6px;
  font-size: 11px;
  color: var(--am-red);
  line-height: 1.45;
}
.am-opt-boundary-ok {
  margin-top: 6px;
  font-size: 11px;
  color: var(--am-green);
  line-height: 1.45;
}
</style>
