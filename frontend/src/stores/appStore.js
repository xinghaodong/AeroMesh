import { computed, nextTick, ref } from 'vue'
import { defineStore } from 'pinia'
import {
  BrowseDirectory,
  CancelAppSelfUpdate,
  CancelEngineInstall,
  CancelSplatPackInstall,
  CancelTask,
  CancelTaskCropExport,
  CancelTaskSplat,
  CheckAppUpdate,
  ClearTaskLogs,
  CountPhotosInDir,
  DeleteEngineVersion,
  DeleteSplatPack,
  EnqueueTask,
  EnqueueTaskWithOptions,
  ExportTaskCropped,
  FetchEngineManifest,
  FetchSplatManifest,
  GenerateTaskSplat,
  GenerateTaskTerrain,
  GetEngineVersions,
  GetOptionsCatalog,
  GetOverview,
  GetSplatToolchainStatus,
  GetTaskLogs,
  ImportLocalEngineZip,
  ImportLocalSplatPack,
  InstallVCRedist,
  ListTaskCropExports,
  OpenFolder,
  OpenRawDirPreview,
  OpenTaskPreview,
  ParseBoundaryText,
  PreviewTaskCropExport,
  ReadTaskBoundary,
  RemoveTask,
  SaveSettings,
  SaveTaskBoundary,
  SelectAndParseBoundaryFile,
  SetTaskActiveCropExport,
  StartAppSelfUpdate,
  StartEngineOnlineInstall,
  StartSplatPackOnlineInstall,
  SwitchEngineVersion,
  ValidateBoundaryFilePath,
  BrowseArchiveFile
} from '../../bindings/aeromesh/app'
import { Call, Events, Window } from '@wailsio/runtime'

export const useAppStore = defineStore('aeromesh', () => {
  const savedTheme = localStorage.getItem('aeromesh-theme')
  const isDark = ref(savedTheme ? savedTheme === 'dark' : true)

  const overview = ref(null)
  const splatToolchain = ref(null)
  const splatUpdaterBusy = ref(false)
  const splatUpdaterMode = ref('')
  const splatUpdaterProgress = ref(null)
  const splatUpdaterError = ref('')
  const splatUpdaterNotice = ref('')
  const tasks = ref([])
  const selectedTaskId = ref('')
  const logTab = ref('task')
  const engineLogs = ref([])
  const taskLogsMap = ref({})

  const taskSubmitting = ref(false)
  const removingTaskId = ref('')
  const cropExportRunningMap = ref({})
  const cropExportResultMap = ref({})
  const cropExportErrorMap = ref({})
  const deletingEngineVersion = ref('')
  const switchingEngineVersion = ref('')
  const showNewTask = ref(false)
  const newTaskError = ref('')
  const droppedFolderEvent = ref(null)
  const optionsCatalog = ref(null)
  const showSettings = ref(false)
  const settingsError = ref('')
  const showEngineManager = ref(false)
  const engineVersions = ref([])
  const updaterBusy = ref(false)
  const updaterMode = ref('')
  const updaterProgress = ref(null)
  const updaterError = ref('')
  const updaterNotice = ref('')
  const vcRedistPending = ref('')
  const appUpdateResult = ref(null)
  const appUpdateBusy = ref(false)
  const appUpdatePhase = ref('')
  const appUpdateProgress = ref(null)
  const appUpdateError = ref('')
  const appUpdateNotice = ref('')

  let listenersBound = false

  const engineState = computed(() => overview.value?.engineStatus?.state || 'stopped')
  const isEngineRunning = computed(() => engineState.value === 'running')
  const selectedTask = computed(() => tasks.value.find((t) => t.id === selectedTaskId.value) || null)
  const activeQueueCount = computed(
    () => tasks.value.filter((t) => ['waiting', 'uploading', 'queued', 'running'].includes(t.status)).length
  )
  const selectedTaskLogs = computed(() => (selectedTaskId.value ? taskLogsMap.value[selectedTaskId.value] || [] : []))

  function applyThemeAttr() {
    document.documentElement.setAttribute('data-theme', isDark.value ? 'dark' : 'light')
  }

  function setTheme(dark) {
    isDark.value = dark
    localStorage.setItem('aeromesh-theme', dark ? 'dark' : 'light')
    applyThemeAttr()
  }

  function toggleTheme(event) {
    const nextDark = !isDark.value
    const reduceMotion = window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
    if (!document.startViewTransition || reduceMotion) {
      setTheme(nextDark)
      return
    }
    const root = document.documentElement
    const x = event && typeof event.clientX === 'number' ? event.clientX : window.innerWidth / 2
    const y = event && typeof event.clientY === 'number' ? event.clientY : window.innerHeight / 2
    const endRadius = Math.hypot(Math.max(x, window.innerWidth - x), Math.max(y, window.innerHeight - y))
    root.classList.add('theme-switching')
    const transition = document.startViewTransition(async () => {
      setTheme(nextDark)
      await nextTick()
    })
    transition.finished.finally(() => root.classList.remove('theme-switching'))
    transition.ready
      .then(() => {
        const clipPath = [`circle(0px at ${x}px ${y}px)`, `circle(${endRadius}px at ${x}px ${y}px)`]
        const anim = root.animate(
          { clipPath: nextDark ? [...clipPath].reverse() : clipPath },
          {
            duration: 400,
            easing: 'ease-in',
            fill: 'forwards',
            pseudoElement: nextDark ? '::view-transition-old(root)' : '::view-transition-new(root)'
          }
        )
        transition.finished.finally(() => anim.cancel())
      })
      .catch(() => {})
  }

  async function selectTask(id) {
    selectedTaskId.value = id
    if (!id || taskLogsMap.value[id]) return
    try {
      const lines = (await GetTaskLogs(id)) || []
      taskLogsMap.value = { ...taskLogsMap.value, [id]: lines }
    } catch {
      // ignore missing log file
    }
  }

  async function refreshAll() {
    try {
      overview.value = await GetOverview()
      engineLogs.value = overview.value.engineLogs || []
      tasks.value = overview.value.tasks || []

      if (!selectedTaskId.value && tasks.value.length > 0) {
        await selectTask(tasks.value[0].id)
      } else if (selectedTaskId.value && !tasks.value.some((t) => t.id === selectedTaskId.value)) {
        await selectTask(tasks.value[0]?.id || '')
      }
    } catch (err) {
      engineLogs.value.push(`[WARN] 连接后端失败: ${err?.message || err}`)
    }
  }

  async function pickDirectory(current) {
    return BrowseDirectory('选择目录', current || '')
  }

  async function saveSettings(enginesDir, workDir, parallelQueue, maxConcurrency, preventSleep, deleteOutputOnRemove = false) {
    settingsError.value = ''
    try {
      overview.value = await SaveSettings(enginesDir, workDir, parallelQueue, maxConcurrency, preventSleep, Boolean(deleteOutputOnRemove))
      tasks.value = overview.value.tasks || []
      showSettings.value = false
      return true
    } catch (err) {
      settingsError.value = err?.message || String(err)
      return false
    }
  }

  async function loadOptionsCatalog() {
    try {
      optionsCatalog.value = await GetOptionsCatalog()
    } catch (err) {
      engineLogs.value.push(`[WARN] 加载参数目录失败: ${err?.message || err}`)
    }
    return optionsCatalog.value
  }

  async function countPhotosInDir(dir) {
    if (!dir?.trim()) return 0
    try {
      return (await CountPhotosInDir(dir.trim())) || 0
    } catch {
      return 0
    }
  }

  async function estimateTask(photoCount, preset, customOptions = null) {
    if (!photoCount || photoCount <= 0) return null
    try {
      return (await Call.ByName('main.App.EstimateTask', photoCount, preset || 'standard', customOptions || {})) || null
    } catch {
      return null
    }
  }

  async function enqueueTask(name, photoDir, preset, customOptions = null) {
    newTaskError.value = ''
    if (!photoDir.trim()) {
      newTaskError.value = '请先选择航拍照片目录'
      return false
    }
    taskSubmitting.value = true
    try {
      const hasCustom = customOptions && Object.keys(customOptions).length > 0
      const rec = hasCustom
        ? await EnqueueTaskWithOptions(name, photoDir, preset, customOptions)
        : await EnqueueTask(name, photoDir, preset)
      if (rec?.outputDir && customOptions?.boundary) {
        try {
          await SaveTaskBoundary(rec.outputDir, String(customOptions.boundary))
        } catch (err) {
          engineLogs.value.push(`[WARN] 写入任务 boundary.geojson 失败: ${err?.message || err}`)
        }
      }
      await selectTask(rec.id)
      logTab.value = 'task'
      return true
    } catch (err) {
      newTaskError.value = err?.message || String(err)
      return false
    } finally {
      taskSubmitting.value = false
    }
  }

  async function parseBoundaryText(raw) {
    return ParseBoundaryText(raw)
  }

  async function selectAndParseBoundaryFile() {
    return SelectAndParseBoundaryFile()
  }

  async function validateBoundaryFilePath(path) {
    return ValidateBoundaryFilePath(path)
  }

  async function saveTaskBoundary(taskDir, geojson) {
    return SaveTaskBoundary(taskDir, geojson)
  }

  async function readTaskBoundary(taskDir) {
    if (!taskDir?.trim()) return null
    const res = await ReadTaskBoundary(taskDir.trim())
    return res?.normalizedGeoJson ? res : null
  }

  async function cancelTask(id) {
    try {
      await CancelTask(id)
    } catch (err) {
      engineLogs.value.push(`[ERROR] 取消任务失败: ${err?.message || err}`)
    }
  }

  async function removeTask(id, deleteFiles = false) {
    removingTaskId.value = id
    try {
      await RemoveTask(id, Boolean(deleteFiles))
      return ''
    } catch (err) {
      const msg = err?.message || String(err)
      engineLogs.value.push(`[ERROR] 移除任务失败: ${msg}`)
      return msg
    } finally {
      if (removingTaskId.value === id) removingTaskId.value = ''
    }
  }

  async function openFolder(dir) {
    if (!dir) return '目录路径为空'
    try {
      await OpenFolder(dir)
      return ''
    } catch (err) {
      const msg = err?.message || String(err)
      engineLogs.value.push(`[ERROR] 打开目录失败: ${msg}`)
      return msg
    }
  }

  async function openPreview(id) {
    if (!id) return
    try {
      await OpenTaskPreview(id)
    } catch (err) {
      engineLogs.value.push(`[ERROR] 打开预览失败: ${err?.message || err}`)
    }
  }

  async function generateTerrain(id, force = false) {
    if (!id) return ''
    logTab.value = 'task'
    try {
      await GenerateTaskTerrain(id, force)
      return ''
    } catch (err) {
      const msg = err?.message || String(err)
      engineLogs.value.push(`[ERROR] 地形切片失败: ${msg}`)
      return msg
    }
  }

  async function refreshSplatToolchain() {
    try {
      splatToolchain.value = await GetSplatToolchainStatus()
    } catch (err) {
      splatToolchain.value = { ready: false, message: err?.message || String(err) }
    }
  }

  async function generateSplat(id, opts = {}) {
    if (!id) return ''
    logTab.value = 'task'
    try {
      await GenerateTaskSplat(id, {
        totalSteps: Number(opts.totalSteps) || 10000,
        maxResolution: Number(opts.maxResolution) || 1600,
        shDegree: Number.isFinite(Number(opts.shDegree)) ? Number(opts.shDegree) : 3,
        maxSplats: Number(opts.maxSplats) || 0,
        filterPreset: opts.filterPreset === 'tight' ? 'tight' : 'standard',
        keepSourcePly: Boolean(opts.keepSourcePly),
        force: Boolean(opts.force)
      })
      return ''
    } catch (err) {
      const msg = err?.message || String(err)
      engineLogs.value.push(`[ERROR] 高斯泼溅生成失败: ${msg}`)
      return msg
    }
  }

  async function previewTaskCropExport(id, outName = '') {
    return await PreviewTaskCropExport(id, outName)
  }

  async function listCropExports(id) {
    if (!id) return []
    return (await ListTaskCropExports(id)) || []
  }

  async function setActiveCropExport(id, dirName = '') {
    if (!id) return null
    const updated = await SetTaskActiveCropExport(id, dirName || '')
    if (updated?.id) {
      const idx = tasks.value.findIndex((t) => t.id === updated.id)
      if (idx >= 0) {
        const next = tasks.value.slice()
        next[idx] = updated
        tasks.value = next
      }
    }
    return updated
  }

  async function openRawDirPreview(dirPath) {
    if (!dirPath) return
    try {
      await OpenRawDirPreview(dirPath)
    } catch (err) {
      engineLogs.value.push(`[ERROR] 打开导出副本预览失败: ${err?.message || err}`)
    }
  }

  function startCropExportBackground(id, outName = '', selectedKeys = []) {
    if (!id || cropExportRunningMap.value[id]) return
    cropExportRunningMap.value = { ...cropExportRunningMap.value, [id]: true }
    const nextErr = { ...cropExportErrorMap.value }
    delete nextErr[id]
    cropExportErrorMap.value = nextErr
    logTab.value = 'task'
    ExportTaskCropped(id, outName, selectedKeys)
      .then((res) => {
        cropExportResultMap.value = { ...cropExportResultMap.value, [id]: res }
      })
      .catch((err) => {
        const msg = err?.message || String(err)
        cropExportErrorMap.value = { ...cropExportErrorMap.value, [id]: msg }
        engineLogs.value.push(`[ERROR] 真裁剪导出失败: ${msg}`)
      })
      .finally(() => {
        const nextRun = { ...cropExportRunningMap.value }
        delete nextRun[id]
        cropExportRunningMap.value = nextRun
      })
  }

  async function exportTaskCropped(id, outName = '', selectedKeys = []) {
    if (!id) throw new Error('任务 ID 为空')
    logTab.value = 'task'
    return await ExportTaskCropped(id, outName, selectedKeys)
  }

  async function cancelCropExport(id) {
    if (!id) return
    try {
      await CancelTaskCropExport(id)
    } catch (err) {
      engineLogs.value.push(`[ERROR] 取消真裁剪导出失败: ${err?.message || err}`)
    }
  }

  async function cancelSplat(id) {
    if (!id) return
    try {
      await CancelTaskSplat(id)
    } catch (err) {
      engineLogs.value.push(`[ERROR] 取消高斯泼溅失败: ${err?.message || err}`)
    }
  }

  async function fetchSplatManifest(url) {
    splatUpdaterError.value = ''
    return FetchSplatManifest(url)
  }

  async function startOnlineSplatInstall(url) {
    splatUpdaterError.value = ''
    splatUpdaterNotice.value = ''
    splatUpdaterMode.value = 'online'
    splatUpdaterBusy.value = true
    splatUpdaterProgress.value = { phase: 'downloading', percent: 0, message: '准备下载高斯扩展包...' }
    try {
      await StartSplatPackOnlineInstall(url)
    } catch (err) {
      splatUpdaterBusy.value = false
      splatUpdaterMode.value = ''
      splatUpdaterError.value = err?.message || String(err)
    }
  }

  async function cancelOnlineSplatInstall() {
    try {
      await CancelSplatPackInstall()
    } catch (err) {
      splatUpdaterError.value = err?.message || String(err)
    }
  }

  async function importLocalSplatPack(zipPath) {
    splatUpdaterError.value = ''
    splatUpdaterNotice.value = ''
    splatUpdaterMode.value = 'offline'
    splatUpdaterBusy.value = true
    splatUpdaterProgress.value = { phase: 'verifying', percent: 0, message: '准备离线导入高斯扩展包...' }
    try {
      await ImportLocalSplatPack(zipPath)
    } catch (err) {
      splatUpdaterBusy.value = false
      splatUpdaterMode.value = ''
      splatUpdaterError.value = err?.message || String(err)
    }
  }

  async function deleteSplatPack() {
    splatUpdaterError.value = ''
    splatUpdaterNotice.value = ''
    try {
      await DeleteSplatPack()
      splatUpdaterNotice.value = '已清理高斯扩展包'
      await refreshSplatToolchain()
      return true
    } catch (err) {
      splatUpdaterError.value = err?.message || String(err)
      return false
    }
  }

  async function clearCurrentLogs() {
    if (logTab.value === 'engine') {
      engineLogs.value = []
      return
    }
    if (selectedTaskId.value) {
      delete pendingTaskLogs[selectedTaskId.value]
      await ClearTaskLogs(selectedTaskId.value)
      taskLogsMap.value = { ...taskLogsMap.value, [selectedTaskId.value]: [] }
    }
  }

  async function refreshEngineVersions() {
    try {
      engineVersions.value = (await GetEngineVersions()) || []
    } catch {
      engineVersions.value = []
    }
  }

  async function pickArchiveFile() {
    return BrowseArchiveFile('选择本地引擎压缩包 (.zip)', '')
  }

  async function fetchManifest(url) {
    updaterError.value = ''
    return FetchEngineManifest(url)
  }

  async function startOnlineEngineInstall(manifestURL) {
    updaterError.value = ''
    updaterNotice.value = ''
    vcRedistPending.value = ''
    updaterMode.value = 'online'
    updaterBusy.value = true
    try {
      await StartEngineOnlineInstall(manifestURL)
    } catch (err) {
      updaterBusy.value = false
      updaterMode.value = ''
      updaterError.value = err?.message || String(err)
    }
  }

  async function cancelOnlineEngineInstall() {
    await CancelEngineInstall()
  }

  async function importLocalEngine(zipPath) {
    updaterError.value = ''
    updaterNotice.value = ''
    vcRedistPending.value = ''
    updaterMode.value = 'offline'
    updaterBusy.value = true
    try {
      const res = await ImportLocalEngineZip(zipPath)
      updaterNotice.value = `已导入并激活引擎版本 ${res.version}`
      if (res.vcRedistNeeded && res.vcRedistPath) {
        vcRedistPending.value = res.vcRedistPath
      }
      await refreshAll()
      await refreshEngineVersions()
      return res
    } catch (err) {
      updaterError.value = err?.message || String(err)
      return null
    } finally {
      updaterBusy.value = false
      updaterMode.value = ''
    }
  }

  async function switchEngineVersion(version) {
    updaterError.value = ''
    switchingEngineVersion.value = version
    try {
      overview.value = await SwitchEngineVersion(version)
      await refreshEngineVersions()
      updaterNotice.value = `已切换当前引擎为 ${version}`
      return true
    } catch (err) {
      updaterError.value = err?.message || String(err)
      return false
    } finally {
      if (switchingEngineVersion.value === version) switchingEngineVersion.value = ''
    }
  }

  async function deleteEngineVersion(version) {
    updaterError.value = ''
    deletingEngineVersion.value = version
    try {
      engineVersions.value = (await DeleteEngineVersion(version)) || []
    } catch (err) {
      updaterError.value = err?.message || String(err)
    } finally {
      if (deletingEngineVersion.value === version) deletingEngineVersion.value = ''
    }
  }

  async function runVCRedistInstall() {
    if (!vcRedistPending.value) return
    try {
      await InstallVCRedist(vcRedistPending.value)
      vcRedistPending.value = ''
      updaterNotice.value = 'VC++ 运行库补装完成'
    } catch (err) {
      updaterError.value = err?.message || String(err)
    }
  }

  async function checkAppUpdate(manifestURL) {
    appUpdateError.value = ''
    appUpdateNotice.value = ''
    appUpdateResult.value = await CheckAppUpdate(manifestURL)
    return appUpdateResult.value
  }

  async function startAppSelfUpdate(manifestURL) {
    appUpdateError.value = ''
    appUpdateNotice.value = ''
    appUpdateProgress.value = { written: 0, total: 0, rate: 0, percent: 0 }
    appUpdatePhase.value = 'checking'
    appUpdateBusy.value = true
    try {
      await StartAppSelfUpdate(manifestURL)
      return true
    } catch (err) {
      appUpdateBusy.value = false
      appUpdatePhase.value = 'error'
      appUpdateError.value = err?.message || String(err)
      return false
    }
  }

  async function cancelAppSelfUpdate() {
    try {
      await CancelAppSelfUpdate()
    } catch {
      // ignore cancel errors
    }
  }

  const pendingTaskLogs = Object.create(null)
  let logFlushTimer = null

  function flushPendingTaskLogs() {
    logFlushTimer = null
    const ids = Object.keys(pendingTaskLogs)
    if (ids.length === 0) return
    const nextMap = { ...taskLogsMap.value }
    for (const id of ids) {
      const incoming = pendingTaskLogs[id]
      delete pendingTaskLogs[id]
      if (!incoming || incoming.length === 0) continue
      const existing = nextMap[id] || []
      const merged = existing.concat(incoming)
      nextMap[id] = merged.length > 1000 ? merged.slice(-1000) : merged
    }
    taskLogsMap.value = nextMap
  }

  async function init() {
    applyThemeAttr()
    await refreshAll()

    if (listenersBound) return
    listenersBound = true
    try {
      Events.On('engine:log', (ev) => {
        const line = ev?.data
        if (line === undefined) return
        engineLogs.value.push(line)
        if (engineLogs.value.length > 600) engineLogs.value.shift()
      })
      Events.On('engine:status', (ev) => {
        const st = ev?.data
        if (overview.value && st) overview.value.engineStatus = st
      })
      Events.On('tasks:updated', (ev) => {
        const list = ev?.data
        tasks.value = list || []
        if (!selectedTaskId.value && tasks.value.length > 0) {
          selectTask(tasks.value[0].id)
        } else if (selectedTaskId.value && !tasks.value.some((t) => t.id === selectedTaskId.value)) {
          selectTask(tasks.value[0]?.id || '')
        }
      })
      Events.On('task:logs', (ev) => {
        const payload = ev?.data
        if (!payload?.taskId || !Array.isArray(payload?.lines) || payload.lines.length === 0) return
        const id = payload.taskId
        if (!pendingTaskLogs[id]) {
          pendingTaskLogs[id] = payload.lines.slice()
        } else {
          pendingTaskLogs[id].push(...payload.lines)
          if (pendingTaskLogs[id].length > 1000) {
            pendingTaskLogs[id] = pendingTaskLogs[id].slice(-1000)
          }
        }
        if (!logFlushTimer) {
          logFlushTimer = setTimeout(flushPendingTaskLogs, 180)
        }
      })
      Events.On('task:focus', (ev) => {
        const taskId = ev?.data
        if (taskId) selectTask(taskId)
      })
      Events.On('updater:progress', (ev) => {
        const p = ev?.data
        updaterProgress.value = p
        if (p?.phase === 'canceled') {
          updaterBusy.value = false
          updaterMode.value = ''
          updaterNotice.value = p.message || '下载已暂停'
        }
      })
      Events.On('updater:done', async (ev) => {
        const res = ev?.data
        updaterBusy.value = false
        updaterMode.value = ''
        updaterProgress.value = { phase: 'done', version: res?.version, percent: 100, message: '引擎已就绪' }
        updaterNotice.value = `引擎 ${res?.version || ''} 安装并激活成功`
        if (res?.vcRedistNeeded && res?.vcRedistPath) {
          vcRedistPending.value = res.vcRedistPath
        }
        await refreshAll()
        await refreshEngineVersions()
      })
      Events.On('updater:error', (ev) => {
        const msg = ev?.data
        updaterBusy.value = false
        updaterMode.value = ''
        updaterError.value = String(msg || '引擎安装失败')
      })
      Events.On('splat-updater:progress', (ev) => {
        splatUpdaterProgress.value = ev?.data || null
      })
      Events.On('splat-updater:done', async (ev) => {
        const res = ev?.data
        splatUpdaterBusy.value = false
        splatUpdaterMode.value = ''
        splatUpdaterProgress.value = { phase: 'done', version: res?.version, percent: 100, message: '高斯扩展包已就绪' }
        splatUpdaterNotice.value = `高斯扩展包 ${res?.version || ''} 安装成功`
        await refreshSplatToolchain()
      })
      Events.On('splat-updater:error', (ev) => {
        splatUpdaterBusy.value = false
        splatUpdaterMode.value = ''
        splatUpdaterError.value = String(ev?.data || '高斯扩展包安装失败')
      })
      Events.On('wails:updater:check-started', () => {
        if (appUpdateBusy.value) appUpdatePhase.value = 'checking'
      })
      Events.On('wails:updater:download-started', () => {
        if (appUpdateBusy.value) appUpdatePhase.value = 'downloading'
      })
      Events.On('wails:updater:download-progress', (ev) => {
        const p = ev?.data || {}
        const written = Number(p.written || 0)
        const total = Number(p.total || 0)
        const rate = Number(p.rate || 0)
        const percent = total > 0 ? Math.min(100, (written / total) * 100) : 0
        appUpdatePhase.value = 'downloading'
        appUpdateProgress.value = { written, total, rate, percent }
      })
      Events.On('wails:updater:verifying', () => {
        appUpdatePhase.value = 'verifying'
      })
      Events.On('wails:updater:installing', () => {
        appUpdatePhase.value = 'installing'
      })
      Events.On('wails:updater:update-ready', () => {
        appUpdatePhase.value = 'ready'
        if (appUpdateProgress.value) {
          appUpdateProgress.value = { ...appUpdateProgress.value, percent: 100 }
        }
      })
      Events.On('app-update:canceled', (ev) => {
        appUpdateBusy.value = false
        appUpdatePhase.value = ''
        appUpdateNotice.value = String(ev?.data || '已取消更新')
      })
      Events.On('app-update:error', (ev) => {
        appUpdateBusy.value = false
        appUpdatePhase.value = 'error'
        appUpdateError.value = String(ev?.data || '客户端更新失败')
      })
      void Window
      Events.On('files:dropped', (ev) => {
        const data = ev?.data || {}
        if (data.dir) {
          droppedFolderEvent.value = { dir: String(data.dir), count: Number(data.count || 0), ts: Date.now() }
          newTaskError.value = ''
          showNewTask.value = true
        }
      })
    } catch {
      // Browser-only mode fallback
    }
  }

  return {
    isDark,
    overview,
    splatToolchain,
    splatUpdaterBusy,
    splatUpdaterMode,
    splatUpdaterProgress,
    splatUpdaterError,
    splatUpdaterNotice,
    tasks,
    selectedTaskId,
    selectedTask,
    activeQueueCount,
    logTab,
    engineLogs,
    selectedTaskLogs,
    engineState,
    isEngineRunning,
    taskSubmitting,
    removingTaskId,
    cropExportRunningMap,
    cropExportResultMap,
    cropExportErrorMap,
    deletingEngineVersion,
    switchingEngineVersion,
    showNewTask,
    newTaskError,
    droppedFolderEvent,
    optionsCatalog,
    showSettings,
    settingsError,
    showEngineManager,
    engineVersions,
    updaterBusy,
    updaterMode,
    updaterProgress,
    updaterError,
    updaterNotice,
    vcRedistPending,
    appUpdateResult,
    appUpdateBusy,
    appUpdatePhase,
    appUpdateProgress,
    appUpdateError,
    appUpdateNotice,
    toggleTheme,
    selectTask,
    refreshAll,
    pickDirectory,
    saveSettings,
    loadOptionsCatalog,
    countPhotosInDir,
    estimateTask,
    enqueueTask,
    parseBoundaryText,
    selectAndParseBoundaryFile,
    validateBoundaryFilePath,
    saveTaskBoundary,
    readTaskBoundary,
    cancelTask,
    removeTask,
    openFolder,
    openRawDirPreview,
    openPreview,
    generateTerrain,
    refreshSplatToolchain,
    generateSplat,
    cancelSplat,
    previewTaskCropExport,
    listCropExports,
    setActiveCropExport,
    startCropExportBackground,
    cancelCropExport,
    exportTaskCropped,
    fetchSplatManifest,
    startOnlineSplatInstall,
    cancelOnlineSplatInstall,
    importLocalSplatPack,
    deleteSplatPack,
    clearCurrentLogs,
    refreshEngineVersions,
    pickArchiveFile,
    fetchManifest,
    startOnlineEngineInstall,
    cancelOnlineEngineInstall,
    importLocalEngine,
    switchEngineVersion,
    deleteEngineVersion,
    runVCRedistInstall,
    checkAppUpdate,
    startAppSelfUpdate,
    cancelAppSelfUpdate,
    init
  }
})
