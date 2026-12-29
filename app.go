// 文件说明：Wails 后端核心控制器，负责暴露给前端 Vue/JS 调用的所有主流程方法。
// 核心职责：管理应用启动初始化、目录配置与算力规划查询、便携引擎启停（含崩溃自动回滚）、
// 建模任务入队/取消/删除、打开本地文件夹以及启动内网 3D 浏览器预览服务。

package main

import (
	"aeromesh/internal/config"
	"aeromesh/internal/engine"
	"aeromesh/internal/estimator"
	"aeromesh/internal/nodeodx"
	"aeromesh/internal/tasks"
	"aeromesh/internal/terrain"
	"aeromesh/internal/updater"
	"aeromesh/internal/viewer"
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

// AppVersion is injected at build time via -ldflags "-X main.AppVersion=<version>".
var AppVersion = "0.1.0-dev"

// AppOverview provides runtime paths, persisted config, hardware resource plan, engine status, and task queue.
type AppOverview struct {
	AppName        string              `json:"appName"`
	Version        string              `json:"version"`
	Config         config.AppConfig    `json:"config"`
	Paths          config.Paths        `json:"paths"`
	Plan           config.ResourcePlan `json:"plan"`
	EngineStatus   engine.Status       `json:"engineStatus"`
	DiscoveredRoot string              `json:"discoveredRoot"`
	EngineLogs     []string            `json:"engineLogs"`
	Tasks          []tasks.TaskRecord  `json:"tasks"`
}

// App is the thin Wails frontend bridge delegating to internal packages.
type App struct {
	wailsApp      *application.App
	mainWindow    *application.WebviewWindow
	notifier      *notifications.NotificationService
	mu            sync.Mutex
	store         *config.Store
	cfg           config.AppConfig
	paths         config.Paths
	hw            config.HardwareProfile
	backend       *engine.DirectODXBackend
	viewer             *viewer.Server
	tasks              *tasks.Manager
	installCancel      context.CancelFunc
	splatInstallCancel context.CancelFunc
	appUpdateCancel    context.CancelFunc
	appUpdaterProvider *updater.ManifestProvider
	terrainCancels     map[string]context.CancelFunc
	splatCancels       map[string]context.CancelFunc
	cropExportCancels  map[string]context.CancelFunc
	// opGate 控制存储目录切换：长任务准入持有共享读锁，SaveSettings 切换目录时独占写锁。
	opGate sync.RWMutex
	// taskOps 记录任务级子操作（地形切片 / 高斯泼溅 / 真裁剪导出），防止删除任务时与其并发写同一目录。
	taskOps map[string]string
	// removingTasks 标记正在删除的任务，防止子操作在删除过程中启动。
	removingTasks map[string]bool
}

type appTaskSink struct {
	app        *App
	mu         sync.Mutex
	lastStatus map[string]tasks.TaskState
}

func (s *appTaskSink) OnTasksChanged(list []tasks.TaskRecord) {
	finished, justCompleted := s.detectFinishedTransitions(list)
	s.app.emitEvent("tasks:updated", list)
	for _, rec := range finished {
		s.app.notifyTaskFinished(rec)
	}
	for _, rec := range justCompleted {
		go s.app.maybeAutoStartSplat(rec)
	}
}

func (s *appTaskSink) detectFinishedTransitions(list []tasks.TaskRecord) (finished, justCompleted []tasks.TaskRecord) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := make(map[string]tasks.TaskState, len(list))
	for _, rec := range list {
		next[rec.ID] = rec.Status
		prev, seen := s.lastStatus[rec.ID]
		if seen && prev == rec.Status {
			continue
		}
		if rec.Status == tasks.StateCompleted || rec.Status == tasks.StateFailed {
			finished = append(finished, rec)
		}
		if seen && rec.Status == tasks.StateCompleted &&
			(prev == tasks.StateRunning || prev == tasks.StateUploading || prev == tasks.StateQueued || prev == tasks.StateWaiting) {
			justCompleted = append(justCompleted, rec)
		}
	}
	s.lastStatus = next
	return finished, justCompleted
}

func (s *appTaskSink) OnTaskLogs(taskID string, lines []string) {
	s.app.emitEvent("task:logs", map[string]any{
		"taskId": taskID,
		"lines":  lines,
	})
}

func (s *appTaskSink) OnActiveCountChanged(activeCount int) {
	s.app.mu.Lock()
	prevent := s.app.cfg.PreventSleep
	s.app.mu.Unlock()
	engine.SetPreventSleep(activeCount > 0 && prevent)
}

// NewApp creates a new App instance with config store, hardware detection, engine backend, viewer, and task manager.
func NewApp(embeddedAssets embed.FS) *App {
	store := config.NewStore()
	cfg, paths, err := store.LoadOrInit()
	if err != nil {
		cfg = config.DefaultConfig()
		paths = config.ResolveDefaultPaths()
	}
	cesiumDir := filepath.Join(paths.AppDir, "cesium")
	embeddedDist, _ := fs.Sub(embeddedAssets, "frontend/dist")
	a := &App{
		store:          store,
		cfg:            cfg,
		paths:          paths,
		hw:             config.DetectHardware(),
		backend:        engine.NewDirectODXBackend(),
		viewer:         viewer.NewServer(paths.DataDir, cesiumDir, embeddedDist),
		terrainCancels:    make(map[string]context.CancelFunc),
		splatCancels:      make(map[string]context.CancelFunc),
		cropExportCancels: make(map[string]context.CancelFunc),
		taskOps:           make(map[string]string),
		removingTasks:     make(map[string]bool),
	}
	sink := &appTaskSink{
		app:        a,
		lastStatus: make(map[string]tasks.TaskState),
	}
	a.tasks = tasks.NewManager(paths.WorkDir, sink)
	initPlan := config.ResolveResourcePlan(cfg, a.hw)
	a.tasks.SetMaxParallel(initPlan.EffectiveParallelQueue)
	for _, rec := range a.tasks.List() {
		sink.lastStatus[rec.ID] = rec.Status
	}
	return a
}

func (a *App) attachRuntime(wailsApp *application.App, mainWindow *application.WebviewWindow, notifier *notifications.NotificationService) {
	a.wailsApp = wailsApp
	a.mainWindow = mainWindow
	a.notifier = notifier
	if notifier != nil {
		notifier.OnNotificationResponse(a.handleNotificationResponse)
	}
}

func (a *App) attachAppUpdater(provider *updater.ManifestProvider) {
	a.mu.Lock()
	a.appUpdaterProvider = provider
	a.mu.Unlock()
}

func restoreMainWindow(win *application.WebviewWindow) {
	if win == nil {
		return
	}
	if win.IsMinimised() {
		win.UnMinimise()
	}
	win.Show()
	win.Focus()
}

func (a *App) handleNotificationResponse(result notifications.NotificationResult) {
	if result.Error != nil {
		return
	}
	restoreMainWindow(a.mainWindow)
	if taskID, ok := result.Response.UserInfo["taskId"].(string); ok && taskID != "" {
		a.emitEvent("task:focus", taskID)
	}
}

func notificationThreadID(id string) string {
	// Wails v3.1.0 emits <header id="..." title="..."></header> without the
	// required `arguments` attribute on Windows, causing Windows 11 to reject
	// the toast layout and show a generic "New notification" fallback.
	if runtime.GOOS == "windows" {
		return ""
	}
	return id
}

func (a *App) notifyTaskFinished(rec tasks.TaskRecord) {
	if a.notifier == nil {
		return
	}
	title, body := buildTaskNotificationContent(rec)
	opts := notifications.NotificationOptions{
		ID:       fmt.Sprintf("aeromesh-task-%s-%s", rec.ID, rec.Status),
		Title:    title,
		Body:     body,
		ThreadID: notificationThreadID("aeromesh-tasks"),
		Data: map[string]any{
			"taskId": rec.ID,
		},
	}
	go func() {
		_ = a.notifier.SendNotification(opts)
	}()
}

func buildTaskNotificationContent(rec tasks.TaskRecord) (string, string) {
	if rec.Status == tasks.StateCompleted {
		var outputs []string
		if rec.Has3DTiles {
			outputs = append(outputs, "3D Tiles")
		}
		if rec.HasDSM {
			outputs = append(outputs, "DSM")
		}
		if rec.HasDTM {
			outputs = append(outputs, "DTM")
		}
		if rec.HasOrthophoto {
			outputs = append(outputs, "正射 DOM")
		}
		body := "三维重建已完成，点击查看成果"
		if len(outputs) > 0 {
			body = "已生成：" + strings.Join(outputs, "、")
		}
		return fmt.Sprintf("建模完成：%s", rec.Name), body
	}

	errText := strings.TrimSpace(rec.Error)
	if len([]rune(errText)) > 120 {
		errText = string([]rune(errText)[:120]) + "..."
	}
	if errText == "" {
		errText = "重建过程异常中断，点击查看控制台日志"
	}
	return fmt.Sprintf("建模失败：%s", rec.Name), errText
}

func (a *App) activeWorkSummary() (taskCount, terrainCount int, installing bool) {
	for _, rec := range a.tasks.List() {
		switch rec.Status {
		case tasks.StateWaiting, tasks.StateUploading, tasks.StateQueued, tasks.StateRunning:
			taskCount++
		}
	}
	a.mu.Lock()
	terrainCount = len(a.terrainCancels) + len(a.splatCancels) + len(a.cropExportCancels)
	installing = a.installCancel != nil || a.splatInstallCancel != nil
	a.mu.Unlock()
	return taskCount, terrainCount, installing
}

func (a *App) notifyHiddenToTray() {
	if a.notifier == nil {
		return
	}
	opts := notifications.NotificationOptions{
		ID:       "aeromesh-tray-hidden",
		Title:    "AeroMesh 仍在后台运行",
		Body:     "窗口已最小化到系统托盘，任务将在后台继续运行。点击托盘图标可重新打开。",
		ThreadID: notificationThreadID("aeromesh-tray"),
	}
	go func() {
		_ = a.notifier.SendNotification(opts)
	}()
}

func buildQuitConfirmMessage(taskCount, terrainCount int, installing bool) string {
	var parts []string
	if taskCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 个建模任务", taskCount))
	}
	if terrainCount > 0 {
		parts = append(parts, fmt.Sprintf("%d 个地形切片任务", terrainCount))
	}
	if installing {
		parts = append(parts, "1 个引擎下载/安装任务")
	}
	if len(parts) == 0 {
		return "确定要退出 AeroMesh 吗？"
	}
	return fmt.Sprintf("当前仍有 %s正在运行，退出将停止引擎并中断任务。\n确定要退出 AeroMesh 吗？", strings.Join(parts, "、"))
}

// ServiceStartup implements application.ServiceStartup.
//
//wails:ignore
func (a *App) ServiceStartup(_ context.Context, _ application.ServiceOptions) error {
	_ = config.EnsureWorkspaceDirs(a.paths)
	_ = a.viewer.Start()
	go a.ensureEngineReady()
	return nil
}

func (a *App) hasActiveModelingTasks() bool {
	for _, rec := range a.tasks.List() {
		switch rec.Status {
		case tasks.StateWaiting, tasks.StateUploading, tasks.StateQueued, tasks.StateRunning:
			return true
		}
	}
	return false
}

func (a *App) ensureEngineReady() {
	if st := a.backend.Status(); st.State == engine.StateRunning || st.State == engine.StateStarting {
		return
	}
	a.mu.Lock()
	root := engine.DiscoverEngineRoot(a.cfg.EnginesDir, a.cfg.ActiveEngine)
	a.mu.Unlock()
	if root == "" {
		// 尚未安装引擎包时不报红，保持 stopped 状态由界面引导去引擎管理安装
		return
	}
	_, _ = a.StartEngine()
}

// ServiceShutdown implements application.ServiceShutdown.
//
//wails:ignore
func (a *App) ServiceShutdown() error {
	a.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(a.terrainCancels)+len(a.splatCancels))
	for id, fn := range a.terrainCancels {
		cancels = append(cancels, fn)
		delete(a.terrainCancels, id)
	}
	for id, fn := range a.splatCancels {
		cancels = append(cancels, fn)
		delete(a.splatCancels, id)
	}
	for id, fn := range a.cropExportCancels {
		cancels = append(cancels, fn)
		delete(a.cropExportCancels, id)
	}
	if a.splatInstallCancel != nil {
		cancels = append(cancels, a.splatInstallCancel)
		a.splatInstallCancel = nil
	}
	a.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}

	engine.SetPreventSleep(false)
	_ = a.backend.Stop()
	_ = a.viewer.Stop()
	return nil
}

func (a *App) emitEvent(name string, data ...any) {
	if a.wailsApp != nil {
		a.wailsApp.Event.Emit(name, data...)
	}
}

// GetOverview returns application metadata, paths, resolved hardware plan, engine status, and task list.
func (a *App) GetOverview() AppOverview {
	a.mu.Lock()
	cfg := a.cfg
	paths := a.paths
	hw := a.hw
	a.mu.Unlock()

	return AppOverview{
		AppName:        "AeroMesh",
		Version:        AppVersion,
		Config:         cfg,
		Paths:          paths,
		Plan:           config.ResolveResourcePlan(cfg, hw),
		EngineStatus:   a.backend.Status(),
		DiscoveredRoot: engine.DiscoverEngineRoot(cfg.EnginesDir, cfg.ActiveEngine),
		EngineLogs:     a.backend.Logs(),
		Tasks:          a.tasks.List(),
	}
}

// BrowseDirectory opens the native OS directory picker dialog.
func (a *App) BrowseDirectory(title, currentDir string) (string, error) {
	if a.wailsApp == nil {
		return "", errors.New("app context not ready")
	}
	dlg := a.wailsApp.Dialog.OpenFile().
		CanChooseDirectories(true).
		CanChooseFiles(false)
	if title != "" {
		dlg.SetTitle(title)
	}
	if currentDir != "" {
		dlg.SetDirectory(currentDir)
	}
	if a.mainWindow != nil {
		dlg.AttachToWindow(a.mainWindow)
	}
	return dlg.PromptForSingleSelection()
}

// SaveSettings persists storage directories, concurrency/thread limits (0 = auto), sleep guard, and removal preferences.
func (a *App) SaveSettings(enginesDir, workDir string, parallelQueue, maxConcurrency int, preventSleep, deleteOutputOnRemove bool) (AppOverview, error) {
	nextEngines, nextWork, err := config.ValidateSeparatedDirs(enginesDir, workDir)
	if err != nil {
		return a.GetOverview(), err
	}

	a.mu.Lock()
	oldEngines := a.cfg.EnginesDir
	oldWork := a.cfg.WorkDir
	hw := a.hw
	a.mu.Unlock()

	pathsChanged := nextEngines != oldEngines || nextWork != oldWork
	if pathsChanged {
		if reason := a.blockingWorkReason(); reason != "" {
			return a.GetOverview(), errors.New(reason)
		}
		a.opGate.Lock()
		defer a.opGate.Unlock()
		if reason := a.blockingWorkReason(); reason != "" {
			return a.GetOverview(), errors.New(reason)
		}
	}

	maxQ, maxT := config.HardwareCaps(hw)
	if parallelQueue < 0 {
		parallelQueue = 0
	} else if parallelQueue > maxQ {
		parallelQueue = maxQ
	}
	if maxConcurrency < 0 {
		maxConcurrency = 0
	} else if maxConcurrency > maxT {
		maxConcurrency = maxT
	}

	a.mu.Lock()
	nextCfg := a.cfg
	nextCfg.EnginesDir = nextEngines
	nextCfg.WorkDir = nextWork
	nextCfg.ParallelQueue = parallelQueue
	nextCfg.MaxConcurrency = maxConcurrency
	nextCfg.PreventSleep = preventSleep
	nextCfg.DeleteOutputOnRemove = deleteOutputOnRemove

	candidatePlan := config.ResolveResourcePlan(nextCfg, hw)
	if hw.CPUCores > 0 && candidatePlan.EffectiveParallelQueue*candidatePlan.EffectiveMaxConcurrency > hw.CPUCores {
		a.mu.Unlock()
		perTaskCap := hw.CPUCores / candidatePlan.EffectiveParallelQueue
		if perTaskCap < 1 {
			perTaskCap = 1
		}
		return a.GetOverview(), fmt.Errorf(
			"并发总线程超限：%d 并发 × %d 线程 = %d 线程，已超出本机 %d 线程上限（%d 并发时单任务最多设 %d 线程）",
			candidatePlan.EffectiveParallelQueue,
			candidatePlan.EffectiveMaxConcurrency,
			candidatePlan.EffectiveParallelQueue*candidatePlan.EffectiveMaxConcurrency,
			hw.CPUCores,
			candidatePlan.EffectiveParallelQueue,
			perTaskCap,
		)
	}

	if err := a.store.Save(nextCfg); err != nil {
		a.mu.Unlock()
		return a.GetOverview(), err
	}
	_, nextPaths, err := a.store.LoadOrInit()
	if err != nil {
		a.mu.Unlock()
		return a.GetOverview(), err
	}
	if err := config.EnsureWorkspaceDirs(nextPaths); err != nil {
		a.mu.Unlock()
		return a.GetOverview(), err
	}
	a.cfg = nextCfg
	a.paths = nextPaths
	a.mu.Unlock()

	plan := config.ResolveResourcePlan(nextCfg, hw)
	a.tasks.SetMaxParallel(plan.EffectiveParallelQueue)
	a.backend.UpdateRuntimeLimits(plan.EffectiveKtx2Threads)
	if pathsChanged {
		a.viewer.UpdateDataDir(nextPaths.DataDir)
		if rerr := a.tasks.Reload(nextPaths.WorkDir); rerr != nil {
			return a.GetOverview(), fmt.Errorf("切换工作区失败: %w", rerr)
		}
		_ = a.backend.Stop()
		go a.ensureEngineReady()
	}
	return a.GetOverview(), nil
}

// StartEngine validates the discovered portable engine, relocates venv paths, and starts NodeODX.
// If the active version from active.json fails to start and a valid previous version exists, it rolls back automatically.
func (a *App) StartEngine() (engine.Status, error) {
	a.mu.Lock()
	cfg := a.cfg
	paths := a.paths
	hw := a.hw
	a.mu.Unlock()

	root := engine.DiscoverEngineRoot(cfg.EnginesDir, cfg.ActiveEngine)
	if root == "" {
		return a.backend.Status(), fmt.Errorf("未在 %s 下找到有效便携引擎（需包含 odx/ 与 nodeodx/）", cfg.EnginesDir)
	}
	if err := config.EnsureWorkspaceDirs(paths); err != nil {
		return a.backend.Status(), err
	}

	plan := config.ResolveResourcePlan(cfg, hw)
	startCfg := engine.StartConfig{
		EngineRoot:     root,
		DataDir:        paths.DataDir,
		TmpDir:         paths.TmpDir,
		WorkDir:        paths.WorkDir,
		MaxConcurrency: plan.EffectiveMaxConcurrency,
		Ktx2Threads:    plan.EffectiveKtx2Threads,
		ParallelQueue:  plan.EffectiveParallelQueue,
	}

	err := a.backend.Start(context.Background(), startCfg, func(line string) {
		a.emitEvent("engine:log", line)
	})
	if err != nil {
		if ptr, perr := engine.LoadActivePointer(cfg.EnginesDir); perr == nil && ptr.Previous != "" && ptr.Previous != ptr.Current {
			prevRoot := filepath.Join(cfg.EnginesDir, ptr.Previous)
			if _, _, verr := engine.ValidatePortableEngineRoot(prevRoot); verr == nil {
				a.emitEvent("engine:log", fmt.Sprintf("[AeroMesh] 当前引擎 (%s) 启动失败，自动回滚到上一版本 (%s)...", ptr.Current, ptr.Previous))
				ptr.Current = ptr.Previous
				ptr.Previous = ""
				_ = engine.SaveActivePointer(cfg.EnginesDir, ptr)
				startCfg.EngineRoot = prevRoot
				err = a.backend.Start(context.Background(), startCfg, func(line string) {
					a.emitEvent("engine:log", line)
				})
			}
		}
	}
	st := a.backend.Status()
	a.emitEvent("engine:status", st)
	return st, err
}

// StopEngine terminates the supervised NodeODX process tree.
func (a *App) StopEngine() (engine.Status, error) {
	engine.SetPreventSleep(false)
	err := a.backend.Stop()
	st := a.backend.Status()
	a.emitEvent("engine:status", st)
	return st, err
}

// ListTasks returns the current sorted task queue.
func (a *App) ListTasks() []tasks.TaskRecord {
	return a.tasks.List()
}

// GetTaskLogs returns buffered or persisted console output for a specific task.
func (a *App) GetTaskLogs(taskID string) []string {
	return a.tasks.Logs(taskID)
}

// ClearTaskLogs clears in-memory logs for a specific task.
func (a *App) ClearTaskLogs(taskID string) {
	a.tasks.ClearLogs(taskID)
}

// GetOptionsCatalog extracts live ODX config.py options when running, falling back to built-in specs otherwise.
func (a *App) GetOptionsCatalog() tasks.OptionsCatalogResponse {
	if a.backend.IsRunning() {
		if raw, err := a.backend.QueryOptions(context.Background()); err == nil && len(raw) > 0 {
			return tasks.BuildOptionsCatalog(raw, "live")
		}
	}
	return tasks.BuildOptionsCatalog(tasks.FallbackRawOptions(), "fallback")
}

// CountPhotosInDir counts supported aerial image files inside photoDir without queueing a task.
func (a *App) CountPhotosInDir(photoDir string) (int, error) {
	cleanPhoto := strings.TrimSpace(photoDir)
	if cleanPhoto == "" || !filepath.IsAbs(filepath.Clean(cleanPhoto)) {
		return 0, errors.New("请选择有效的航拍照片绝对目录路径")
	}
	images, err := collectImages(cleanPhoto)
	if err != nil {
		return 0, fmt.Errorf("无法读取照片目录: %w", err)
	}
	return len(images), nil
}

// EnqueueTask scans photoDir and appends a new task into the queue using preset defaults.
func (a *App) EnqueueTask(taskName, photoDir, preset string) (tasks.TaskRecord, error) {
	return a.EnqueueTaskWithOptions(taskName, photoDir, preset, nil)
}

// EnqueueTaskWithOptions scans photoDir, validates optional custom ODX overrides, and executes ODX directly.
func (a *App) EnqueueTaskWithOptions(taskName, photoDir, preset string, customOptions map[string]any) (tasks.TaskRecord, error) {
	release := a.beginSharedOp()
	defer release()
	if !a.backend.IsRunning() {
		return tasks.TaskRecord{}, errors.New("引擎未启动，请先启动 ODX 引擎")
	}

	cleanPhoto := strings.TrimSpace(photoDir)
	if cleanPhoto == "" || !filepath.IsAbs(filepath.Clean(cleanPhoto)) {
		return tasks.TaskRecord{}, errors.New("请选择有效的航拍照片绝对目录路径")
	}
	cleanName := strings.TrimSpace(taskName)
	runes := []rune(cleanName)
	if len(runes) > 80 {
		cleanName = string(runes[:80])
	}

	images, err := collectImages(cleanPhoto)
	if err != nil {
		return tasks.TaskRecord{}, fmt.Errorf("无法读取照片目录: %w", err)
	}
	if len(images) == 0 {
		return tasks.TaskRecord{}, errors.New("所选目录未找到支持的图片文件（.jpg/.jpeg/.png/.tif）")
	}

	a.mu.Lock()
	cfg := a.cfg
	hw := a.hw
	a.mu.Unlock()

	config.RefreshMemoryStatus(&hw)
	plan := config.ResolveResourcePlan(cfg, hw)
	a.tasks.SetMaxParallel(plan.EffectiveParallelQueue)

	var schema []tasks.OptionSchemaItem
	raw, oerr := a.backend.QueryOptions(context.Background())
	if oerr == nil && len(raw) > 0 {
		schema = tasks.EnrichOptions(raw)
	} else {
		schema = tasks.EnrichOptions(tasks.FallbackRawOptions())
	}
	return a.tasks.EnqueueDirect(a.backend, cleanName, cleanPhoto, preset, images, plan.EffectiveMaxConcurrency, plan.EffectiveKtx2Threads, customOptions, schema)
}

// CancelTask stops a queued or running task.
func (a *App) CancelTask(taskID string) error {
	var client *nodeodx.Client
	if baseURL, token, ok := a.backend.Endpoint(); ok {
		client = nodeodx.NewClient(baseURL, token)
	}
	return a.tasks.Cancel(taskID, client)
}

// RemoveTask deletes a finished/canceled/failed task from the queue list, optionally deleting its DataDir output folder.
func (a *App) RemoveTask(taskID string, deleteFiles bool) error {
	a.mu.Lock()
	if a.removingTasks[taskID] {
		a.mu.Unlock()
		return errors.New("该任务正在删除中，请稍候")
	}
	if op, exists := a.taskOps[taskID]; exists {
		a.mu.Unlock()
		return fmt.Errorf("该任务正在执行「%s」，请等待完成或取消后再删除", op)
	}
	if _, running := a.terrainCancels[taskID]; running {
		a.mu.Unlock()
		return fmt.Errorf("该任务正在执行「%s」，请等待完成或取消后再删除", taskOpTerrain)
	}
	if _, running := a.splatCancels[taskID]; running {
		a.mu.Unlock()
		return fmt.Errorf("该任务正在执行「%s」，请等待完成或取消后再删除", taskOpSplat)
	}
	if _, running := a.cropExportCancels[taskID]; running {
		a.mu.Unlock()
		return fmt.Errorf("该任务正在执行「%s」，请等待完成或取消后再删除", taskOpCropExport)
	}
	a.removingTasks[taskID] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.removingTasks, taskID)
		a.mu.Unlock()
	}()

	var client *nodeodx.Client
	if baseURL, token, ok := a.backend.Endpoint(); ok {
		client = nodeodx.NewClient(baseURL, token)
	}
	return a.tasks.Remove(taskID, client, deleteFiles)
}

// OpenFolder opens an existing local folder in the OS file manager.
func (a *App) OpenFolder(dir string) error {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return errors.New("目录路径为空")
	}
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("目录不存在: %s", clean)
	}
	return openOSFolder(clean)
}

// OpenTaskPreview launches the external browser pointing to the local tokenized 127.0.0.1 viewer URL.
func (a *App) OpenTaskPreview(taskID string) (string, error) {
	rec, ok := a.tasks.Get(taskID)
	dirUUID := taskID
	if ok && rec.NodeUUID != "" {
		dirUUID = rec.NodeUUID
	}
	if err := viewer.ValidateDataSubdir(a.snapshotDataDir(), dirUUID); err != nil {
		return "", err
	}
	_, previewURL, ok := a.viewer.TaskTilesURL(dirUUID)
	if !ok {
		return "", errors.New("本地预览服务尚未就绪")
	}
	if a.wailsApp != nil {
		if err := a.wailsApp.Browser.OpenURL(previewURL); err != nil {
			return "", err
		}
	}
	return previewURL, nil
}

// OpenRawDirPreview 以纯原始模式（&raw=1，不加载/不叠加 clip.json）预览 dataDir 下的导出副本目录（如 -cropped）。
func (a *App) OpenRawDirPreview(dirPath string) (string, error) {
	clean := filepath.Clean(strings.TrimSpace(dirPath))
	if clean == "" || clean == "." {
		return "", errors.New("预览目录为空")
	}
	dataDir := a.snapshotDataDir()
	dataAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", fmt.Errorf("解析数据目录失败: %w", err)
	}
	targetAbs, err := filepath.Abs(clean)
	if err != nil {
		return "", fmt.Errorf("解析预览目录失败: %w", err)
	}
	rel, err := filepath.Rel(dataAbs, targetAbs)
	if err != nil || rel == "." || rel == ".." || strings.Contains(rel, "..") || strings.ContainsAny(rel, `/\`) {
		return "", errors.New("仅支持预览数据根目录下的导出副本目录")
	}
	if err := viewer.ValidateDataSubdir(dataDir, rel); err != nil {
		return "", err
	}
	_, previewURL, ok := a.viewer.TaskTilesURL(rel)
	if !ok {
		return "", errors.New("本地预览服务尚未就绪")
	}
	rawURL := previewURL + "&raw=1"
	if a.wailsApp != nil {
		if err := a.wailsApp.Browser.OpenURL(rawURL); err != nil {
			return "", err
		}
	}
	return rawURL, nil
}

// GenerateTaskTerrain runs zero-Docker Quantized-Mesh terrain tiling asynchronously for a task's DTM/DSM rasters.
func (a *App) GenerateTaskTerrain(taskID string, force bool) error {
	release := a.beginSharedOp()
	defer release()
	rec, ok := a.tasks.Get(taskID)
	if !ok {
		return errors.New("任务不存在")
	}
	if !rec.HasDTM && !rec.HasDSM {
		return errors.New("该任务未产出 DTM 或 DSM 高程文件")
	}
	if a.tasks.HasRunningTask() {
		return errors.New("当前有建模任务正在运行，请等待完成后再生成地形切片")
	}
	taskDir := strings.TrimSpace(rec.OutputDir)
	if taskDir == "" {
		return errors.New("任务输出目录为空")
	}
	targetDir := taskDir
	targetLabel := "原版"
	if activeCrop := strings.TrimSpace(rec.ActiveCropDir); activeCrop != "" {
		dataDir := a.snapshotDataDir()
		if err := validateActiveCropExportDir(dataDir, taskDir, activeCrop); err != nil {
			return fmt.Errorf("当前默认裁剪副本不可用（%s），请先恢复原版或重新设为默认: %w", activeCrop, err)
		}
		targetDir = filepath.Join(filepath.Clean(dataDir), activeCrop)
		targetLabel = activeCrop
		if !isRegularFile(filepath.Join(targetDir, "odm_dem", "dtm.tif")) && !isRegularFile(filepath.Join(targetDir, "odm_dem", "dsm.tif")) {
			return fmt.Errorf("当前主版本 %s 未导出 DTM/DSM 高程文件，无法重切地形", activeCrop)
		}
	}

	a.mu.Lock()
	if err := a.beginTaskOpLocked(taskID, taskOpTerrain); err != nil {
		a.mu.Unlock()
		return err
	}
	if _, running := a.terrainCancels[taskID]; running {
		a.mu.Unlock()
		a.endTaskOp(taskID, taskOpTerrain)
		return errors.New("该任务正在生成地形切片")
	}
	cfg := a.cfg
	hw := a.hw
	workDir := a.paths.WorkDir
	engineRoot := engine.DiscoverEngineRoot(cfg.EnginesDir, cfg.ActiveEngine)
	if engineRoot == "" {
		delete(a.taskOps, taskID)
		a.mu.Unlock()
		return errors.New("未检测到可用的便携引擎目录")
	}
	plan := config.ResolveResourcePlan(cfg, hw)
	ctx, cancel := context.WithCancel(context.Background())
	a.terrainCancels[taskID] = cancel
	a.mu.Unlock()

	a.tasks.SetTerrainState(taskID, true, "")
	a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 开始生成 Quantized-Mesh 离线地形切片（目标=%s，并发进程=%d）...", targetLabel, plan.EffectiveMaxConcurrency))

	go func() {
		defer func() {
			cancel()
			a.mu.Lock()
			delete(a.terrainCancels, taskID)
			if cur, ok := a.taskOps[taskID]; ok && cur == taskOpTerrain {
				delete(a.taskOps, taskID)
			}
			a.mu.Unlock()
		}()

		res, err := terrain.GenerateForTask(ctx, engineRoot, targetDir, terrain.GenerateOptions{
			WorkDir: workDir,
			Workers: plan.EffectiveMaxConcurrency,
			Force:   force,
			Log: func(line string) {
				a.tasks.AppendTaskLog(taskID, line)
			},
		})
		if err != nil {
			a.tasks.AppendTaskLog(taskID, "[ERROR] "+err.Error())
			a.tasks.SetTerrainState(taskID, false, err.Error())
			return
		}
		var built []string
		if res.DTM != nil {
			built = append(built, fmt.Sprintf("DTM(%d 块)", res.DTM.TileCount))
		}
		if res.DSM != nil {
			built = append(built, fmt.Sprintf("DSM(%d 块)", res.DSM.TileCount))
		}
		a.tasks.AppendTaskLog(taskID, fmt.Sprintf("[AeroMesh] 地形切片就绪（%s）: %s", targetLabel, strings.Join(built, " / ")))
		a.tasks.SetTerrainState(taskID, false, "")
	}()
	return nil
}

// EstimateTask computes expected duration, peak RAM/VRAM, disk usage, and output list
// for a candidate job, calibrated against completed local task history.
func (a *App) EstimateTask(photoCount int, preset string, customOptions map[string]any) estimator.TaskEstimate {
	a.mu.Lock()
	cfg := a.cfg
	hw := a.hw
	a.mu.Unlock()

	config.RefreshMemoryStatus(&hw)
	plan := config.ResolveResourcePlan(cfg, hw)
	var history []estimator.HistorySample
	for _, rec := range a.tasks.List() {
		if rec.Status != tasks.StateCompleted || rec.ImagesCount <= 0 || rec.StartedAt <= 0 || rec.FinishedAt <= rec.StartedAt {
			continue
		}
		durMin := float64(rec.FinishedAt-rec.StartedAt) / 60000.0
		if durMin <= 0.2 {
			continue
		}
		history = append(history, estimator.HistorySample{
			PhotoCount:    rec.ImagesCount,
			Preset:        rec.Preset,
			CustomOptions: rec.CustomOptions,
			ActualMinutes: durMin,
		})
	}
	return estimator.Estimate(
		estimator.Input{
			PhotoCount:    photoCount,
			Preset:        preset,
			CustomOptions: customOptions,
			ParallelTasks: plan.EffectiveParallelQueue,
		},
		hw,
		plan.EffectiveMaxConcurrency,
		history,
	)
}

func (a *App) handleFilesDropped(paths []string) {
	if len(paths) == 0 {
		return
	}
	var resolvedDir string
	for _, raw := range paths {
		p := filepath.Clean(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		info, err := os.Stat(p)
		if err != nil {
			continue
		}
		if info.IsDir() {
			resolvedDir = p
			break
		}
		resolvedDir = filepath.Dir(p)
		break
	}
	if resolvedDir == "" {
		return
	}
	count, _ := a.CountPhotosInDir(resolvedDir)
	a.emitEvent("files:dropped", map[string]any{
		"dir":   resolvedDir,
		"count": count,
	})
}

func collectImages(dir string) ([]string, error) {
	root := filepath.Clean(dir)
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path != root {
				name := d.Name()
				if strings.HasPrefix(name, ".") || name == "__MACOSX" {
					return filepath.SkipDir
				}
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext == ".jpg" || ext == ".jpeg" || ext == ".png" || ext == ".tif" || ext == ".tiff" {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}
