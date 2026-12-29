// 文件说明：AeroMesh 多任务持久化队列与状态调度中枢（对应前端左侧任务列表与日志面板）。
// 核心职责：
// 1. 维护 tasks.json 持久化队列，软件重启后自动恢复历史工程或继续接管引擎中的任务；
// 2. 通过 goroutine 启动后台单线程串行“上传工人”（避免多任务同时拷贝海量照片把磁盘打满）+ 定时状态轮询；
// 3. 自动扫描成品目录识别 3D Tiles（KTX2）、DSM、DTM、正射 DOM 等交付物，并为每个任务保留独立环形日志缓存。

package tasks

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/nodeodx"
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// TaskState represents the lifecycle state of a reconstruction job in AeroMesh.
type TaskState string

const (
	StateWaiting   TaskState = "waiting"
	StateUploading TaskState = "uploading"
	StateQueued    TaskState = "queued"
	StateRunning   TaskState = "running"
	StateCompleted TaskState = "completed"
	StateFailed    TaskState = "failed"
	StateCanceled  TaskState = "canceled"
)

// TaskRecord persists metadata and live status for a single reconstruction job.
type TaskRecord struct {
	ID            string    `json:"id"`
	NodeUUID      string    `json:"nodeUuid,omitempty"`
	Name          string    `json:"name"`
	PhotoDir      string    `json:"photoDir"`
	Preset        string    `json:"preset"`
	Status                TaskState      `json:"status"`
	Progress              float64        `json:"progress"`
	Stage                 string         `json:"stage,omitempty"`
	StageDetail           string         `json:"stageDetail,omitempty"`
	IsSplit               bool           `json:"isSplit,omitempty"`
	SubmodelIndex         int            `json:"submodelIndex,omitempty"`
	SubmodelTotal         int            `json:"submodelTotal,omitempty"`
	SubmodelProgress      float64        `json:"submodelProgress,omitempty"`
	ProgressIndeterminate bool           `json:"progressIndeterminate,omitempty"`
	UploadDone            int            `json:"uploadDone"`
	UploadTotal           int            `json:"uploadTotal"`
	ImagesCount           int            `json:"imagesCount"`
	CreatedAt             int64          `json:"createdAt"`
	StartedAt             int64          `json:"startedAt,omitempty"`
	FinishedAt            int64          `json:"finishedAt,omitempty"`
	Error                 string         `json:"error,omitempty"`
	OutputDir             string         `json:"outputDir,omitempty"`
	Has3DTiles            bool           `json:"has3DTiles"`
	HasDSM                bool           `json:"hasDsm"`
	HasDTM                bool           `json:"hasDtm"`
	HasOrthophoto         bool           `json:"hasOrthophoto"`
	HasTerrainDTM         bool           `json:"hasTerrainDtm"`
	HasTerrainDSM         bool           `json:"hasTerrainDsm"`
	TerrainSlicing        bool           `json:"terrainSlicing,omitempty"`
	TerrainError          string         `json:"terrainError,omitempty"`
	HasOpenSfM            bool           `json:"hasOpenSfM,omitempty"`
	HasSplat              bool           `json:"hasSplat,omitempty"`
	HasSplatSourcePLY     bool           `json:"hasSplatSourcePly,omitempty"`
	HasSourceMesh         bool           `json:"hasSourceMesh,omitempty"`
	KeepSourceMesh        bool           `json:"keepSourceMesh,omitempty"`
	HasClip               bool           `json:"hasClip,omitempty"`
	ActiveCropDir         string         `json:"activeCropDir,omitempty"`
	SplatRunning          bool           `json:"splatRunning,omitempty"`
	SplatError            string         `json:"splatError,omitempty"`
	CustomOptions         map[string]any `json:"customOptions,omitempty"`
}

// EventSink notifies the desktop frontend when task list or logs update.
type EventSink interface {
	OnTasksChanged(tasks []TaskRecord)
	OnTaskLogs(taskID string, lines []string)
	OnActiveCountChanged(activeCount int)
}

type uploadJob struct {
	taskID     string
	images     []string
	maxConc    int
	preset     string
	options    []nodeodx.TaskOption
	client     *nodeodx.Client
	cancelChan chan struct{}
}

// Manager coordinates multi-task queuing, zero-copy direct ODX execution, legacy NodeODX polling, and persistence.
type Manager struct {
	mu            sync.RWMutex
	logFileMu     sync.Mutex
	workDir       string
	dataDir       string
	tasks         map[string]*TaskRecord
	logs          map[string]*engine.RingLog
	logPending    map[string][]string
	cancels       map[string]context.CancelFunc
	uploadCh      chan uploadJob
	directQueue   []directJob
	directRunning int
	maxParallel   int
	sink          EventSink
}

// NewManager initializes a Manager anchored to workDir and starts its upload queue worker.
func NewManager(workDir string, sink EventSink) *Manager {
	m := &Manager{
		workDir:     filepath.Clean(workDir),
		dataDir:     filepath.Join(filepath.Clean(workDir), "data"),
		tasks:       make(map[string]*TaskRecord),
		logs:        make(map[string]*engine.RingLog),
		logPending:  make(map[string][]string),
		cancels:     make(map[string]context.CancelFunc),
		uploadCh:    make(chan uploadJob, 128),
		maxParallel: 1,
		sink:        sink,
	}
	_ = m.Reload(workDir)
	go m.uploadWorker()
	go m.logFlushLoop()
	return m
}

// Reload switches storage paths, loads tasks.json, and discovers existing DataDir tasks.
func (m *Manager) Reload(workDir string) error {
	m.mu.Lock()
	if m.directRunning > 0 || len(m.cancels) > 0 {
		m.mu.Unlock()
		return errors.New("仍有建模任务正在运行或进程退出中，无法切换工作区")
	}
	m.workDir = filepath.Clean(workDir)
	m.dataDir = filepath.Join(m.workDir, "data")
	m.tasks = make(map[string]*TaskRecord)
	m.logs = make(map[string]*engine.RingLog)
	m.logPending = make(map[string][]string)
	m.cancels = make(map[string]context.CancelFunc)
	m.directQueue = nil
	m.directRunning = 0

	metaPath := filepath.Join(m.workDir, "tasks.json")
	canSave := true
	if raw, err := os.ReadFile(metaPath); err == nil {
		var list []TaskRecord
		if uerr := json.Unmarshal(raw, &list); uerr != nil {
			backup := fmt.Sprintf("%s.corrupt-%s", metaPath, time.Now().Format("20060102-150405"))
			backedUp := false
			if rerr := os.Rename(metaPath, backup); rerr == nil {
				backedUp = true
			} else if werr := os.WriteFile(backup, raw, 0o644); werr == nil {
				backedUp = true
			}
			if backedUp {
				log.Printf("[WARN] tasks.json 解析失败，原文件已备份到 %s: %v", backup, uerr)
			} else {
				log.Printf("[ERROR] tasks.json 解析失败且备份失败，跳过覆盖写入以保护原文件: %v", uerr)
				canSave = false
			}
		} else {
			for i := range list {
				rec := list[i]
				if isActiveState(rec.Status) {
					rec.Status = StateFailed
					if rec.Error == "" {
						rec.Error = "应用重启导致任务中断"
					}
					rec.FinishedAt = time.Now().UnixMilli()
				}
				rec.TerrainSlicing = false
				if rec.SplatRunning {
					rec.SplatRunning = false
					if rec.SplatError == "" {
						rec.SplatError = "应用重启导致高斯泼溅任务中断"
					}
				}
				m.refreshArtifactsLocked(&rec)
				copyRec := rec
				m.tasks[rec.ID] = &copyRec
			}
		}
	}

	if canSave {
		_ = m.saveLocked()
	}
	snapshot := m.sortedSnapshotLocked()
	m.mu.Unlock()

	if m.sink != nil {
		m.sink.OnTasksChanged(snapshot)
		m.sink.OnActiveCountChanged(0)
	}
	return nil
}

// List returns all known tasks sorted with active tasks first and newest first.
func (m *Manager) List() []TaskRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rec := range m.tasks {
		if rec.Status == StateCompleted || rec.Status == StateRunning {
			m.refreshArtifactsLocked(rec)
		}
	}
	return m.sortedSnapshotLocked()
}

// Get returns a copy of the TaskRecord for taskID if present.
func (m *Manager) Get(taskID string) (TaskRecord, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	rec, ok := m.tasks[taskID]
	if !ok {
		return TaskRecord{}, false
	}
	return *rec, true
}

// Logs returns recent log lines for taskID, falling back to persisted task_output.txt on disk.
func (m *Manager) Logs(taskID string) []string {
	m.mu.RLock()
	ring := m.logs[taskID]
	rec := m.tasks[taskID]
	var outDir string
	if rec != nil {
		outDir = rec.OutputDir
	}
	m.mu.RUnlock()

	if ring != nil {
		snap := ring.Snapshot()
		if len(snap) > 0 {
			return snap
		}
	}
	if outDir != "" {
		return readTailLines(filepath.Join(outDir, "task_output.txt"), 400)
	}
	return nil
}

// ClearLogs empties the in-memory log buffer for taskID.
func (m *Manager) ClearLogs(taskID string) {
	m.mu.Lock()
	if ring := m.logs[taskID]; ring != nil {
		ring.Clear()
	}
	delete(m.logPending, taskID)
	m.mu.Unlock()
}

// SetActiveCropDir sets or clears the default active cropped copy directory basename for taskID.
func (m *Manager) SetActiveCropDir(taskID, dirName string) (TaskRecord, error) {
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return TaskRecord{}, errors.New("任务不存在")
	}
	rec.ActiveCropDir = strings.TrimSpace(dirName)
	copyRec := *rec
	_ = m.saveLocked()
	m.mu.Unlock()
	m.notifyChange()
	return copyRec, nil
}

// Enqueue adds a new task into the queue using preset defaults without custom parameter overrides.
func (m *Manager) Enqueue(client *nodeodx.Client, name, photoDir, preset string, images []string, maxConc int) (TaskRecord, error) {
	return m.EnqueueWithOptions(client, name, photoDir, preset, images, maxConc, nil, nil)
}

// EnqueueWithOptions validates optional custom ODX overrides against schema and queues a new reconstruction task.
func (m *Manager) EnqueueWithOptions(
	client *nodeodx.Client,
	name, photoDir, preset string,
	images []string,
	maxConc int,
	customOptions map[string]any,
	schema []OptionSchemaItem,
) (TaskRecord, error) {
	if client == nil {
		return TaskRecord{}, errors.New("引擎客户端未就绪")
	}
	if len(images) == 0 {
		return TaskRecord{}, errors.New("未找到有效航拍图片")
	}
	cleanPhoto := filepath.Clean(photoDir)
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = filepath.Base(cleanPhoto)
	}
	normPreset := NormalizePreset(preset)
	if maxConc <= 0 {
		maxConc = 8
	}

	resolvedOpts, cleanCustom, err := ValidateAndMergeOptions(normPreset, maxConc, customOptions, schema)
	if err != nil {
		return TaskRecord{}, err
	}

	id := newShortID()
	rec := TaskRecord{
		ID:            id,
		Name:          cleanName,
		PhotoDir:      cleanPhoto,
		Preset:        normPreset,
		Status:        StateWaiting,
		UploadTotal:   len(images),
		ImagesCount:   len(images),
		CreatedAt:     time.Now().UnixMilli(),
		OutputDir:      "",
		CustomOptions:  cleanCustom,
		KeepSourceMesh: ExtractKeepSourceMesh(cleanCustom),
	}

	m.mu.Lock()
	m.tasks[id] = &rec
	m.logs[id] = engine.NewRingLog(1000)
	_ = m.saveLocked()
	m.mu.Unlock()

	if len(cleanCustom) > 0 {
		m.appendLog(id, fmt.Sprintf("[AeroMesh] 任务已入队：%s（%d 张照片，方案=%s，自定义参数 %d 项）", cleanName, len(images), normPreset, len(cleanCustom)))
	} else {
		m.appendLog(id, fmt.Sprintf("[AeroMesh] 任务已入队：%s（%d 张照片，方案=%s）", cleanName, len(images), normPreset))
	}
	m.notifyChange()

	m.uploadCh <- uploadJob{
		taskID:  id,
		images:  images,
		maxConc: maxConc,
		preset:  normPreset,
		options: resolvedOpts,
		client:  client,
	}
	return rec, nil
}

// Cancel cancels a waiting, uploading, queued, or running task.
func (m *Manager) Cancel(taskID string, client *nodeodx.Client) error {
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return errors.New("任务不存在")
	}
	nodeUUID := rec.NodeUUID
	status := rec.Status
	cancelFn := m.cancels[taskID]
	if status == StateWaiting || status == StateUploading || status == StateQueued || status == StateRunning {
		// Remove from directQueue if not yet started.
		filtered := m.directQueue[:0]
		for _, j := range m.directQueue {
			if j.taskID != taskID {
				filtered = append(filtered, j)
			}
		}
		m.directQueue = filtered
		if status == StateWaiting || status == StateUploading || cancelFn != nil {
			rec.Status = StateCanceled
			rec.FinishedAt = time.Now().UnixMilli()
			_ = m.saveLocked()
		}
	}
	m.mu.Unlock()

	if cancelFn != nil {
		cancelFn()
	}
	if nodeUUID != "" && client != nil && (status == StateQueued || status == StateRunning) {
		if err := client.CancelTask(context.Background(), nodeUUID); err != nil {
			return err
		}
		m.mu.Lock()
		if cur, exists := m.tasks[taskID]; exists {
			cur.Status = StateCanceled
			cur.FinishedAt = time.Now().UnixMilli()
			_ = m.saveLocked()
		}
		m.mu.Unlock()
	}
	m.appendLog(taskID, "[AeroMesh] 已请求取消任务")
	m.notifyChange()
	return nil
}

// Remove deletes a non-running task record and optionally deletes its output directory under DataDir.
// PhotoDir is never modified or deleted.
func (m *Manager) Remove(taskID string, client *nodeodx.Client, deleteFiles bool) error {
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return nil
	}
	if isActiveState(rec.Status) {
		m.mu.Unlock()
		return errors.New("请先取消运行中或排队中的任务后再移除")
	}
	if _, exiting := m.cancels[taskID]; exiting {
		m.mu.Unlock()
		return errors.New("任务进程仍在退出中，请稍后再删除")
	}
	nodeUUID := rec.NodeUUID
	dataDir := m.dataDir
	m.mu.Unlock()

	if deleteFiles && nodeUUID != "" {
		targetDir, err := safeTaskOutputDir(dataDir, nodeUUID)
		if err != nil {
			return err
		}
		if err := os.RemoveAll(targetDir); err != nil {
			return fmt.Errorf("删除磁盘成果目录失败（请确认目录未被占用）: %w", err)
		}
	}

	m.mu.Lock()
	if cur, exists := m.tasks[taskID]; exists {
		if isActiveState(cur.Status) {
			m.mu.Unlock()
			return errors.New("请先取消运行中或排队中的任务后再移除")
		}
		if _, exiting := m.cancels[taskID]; exiting {
			m.mu.Unlock()
			return errors.New("任务进程仍在退出中，请稍后再删除")
		}
		delete(m.tasks, taskID)
		delete(m.logs, taskID)
		_ = m.saveLocked()
	}
	m.mu.Unlock()

	if nodeUUID != "" && client != nil {
		_ = client.RemoveTask(context.Background(), nodeUUID)
	}
	m.notifyChange()
	return nil
}

func safeTaskOutputDir(dataDir, nodeUUID string) (string, error) {
	cleanData := filepath.Clean(strings.TrimSpace(dataDir))
	uuid := strings.TrimSpace(nodeUUID)
	if cleanData == "" || cleanData == "." || uuid == "" || uuid == "." || uuid == ".." || strings.ContainsAny(uuid, `/\`) || filepath.Base(uuid) != uuid {
		return "", errors.New("任务输出目录路径非法，已拒绝删除")
	}
	target := filepath.Join(cleanData, uuid)
	rel, err := filepath.Rel(cleanData, target)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.ContainsAny(rel, `/\`) {
		return "", errors.New("任务输出目录超出工作区范围，已拒绝删除")
	}
	return target, nil
}

func (m *Manager) uploadWorker() {
	for job := range m.uploadCh {
		m.executeUploadAndTrack(job)
	}
}

func (m *Manager) executeUploadAndTrack(job uploadJob) {
	m.mu.Lock()
	rec, ok := m.tasks[job.taskID]
	if !ok || rec.Status == StateCanceled {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancels[job.taskID] = cancel
	rec.Status = StateUploading
	recName := rec.Name
	_ = m.saveLocked()
	m.mu.Unlock()

	m.notifyChange()
	m.appendLog(job.taskID, fmt.Sprintf("[AeroMesh] 开始创建 NodeODX 任务并流式上传 %d 张照片...", len(job.images)))

	opts := job.options
	if len(opts) == 0 {
		opts = PresetOptions(job.preset, job.maxConc)
	}
	nodeUUID, err := job.client.InitTask(ctx, recName, opts)
	if err != nil {
		m.markUploadFailure(job.taskID, cancel, err)
		return
	}

	m.mu.Lock()
	var taskDir string
	var customOpts map[string]any
	if cur, exists := m.tasks[job.taskID]; exists {
		cur.NodeUUID = nodeUUID
		taskDir = filepath.Join(m.dataDir, nodeUUID)
		cur.OutputDir = taskDir
		customOpts = cur.CustomOptions
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	if taskDir != "" {
		if berr := persistTaskBoundaryFromOptions(taskDir, customOpts); berr != nil {
			m.appendLog(job.taskID, fmt.Sprintf("[WARN] 写入 boundary.geojson 失败: %v", berr))
		}
	}

	err = job.client.UploadImages(ctx, nodeUUID, job.images, func(up, tot int) {
		m.mu.Lock()
		if cur, exists := m.tasks[job.taskID]; exists {
			cur.UploadDone = up
			cur.UploadTotal = tot
		}
		m.mu.Unlock()
		m.notifyChange()
	})
	if err != nil {
		m.markUploadFailure(job.taskID, cancel, err)
		return
	}

	if err := job.client.CommitTask(ctx, nodeUUID); err != nil {
		m.markUploadFailure(job.taskID, cancel, err)
		return
	}

	m.mu.Lock()
	if cur, exists := m.tasks[job.taskID]; exists && cur.Status != StateCanceled {
		cur.Status = StateQueued
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	m.appendLog(job.taskID, fmt.Sprintf("[AeroMesh] 照片上传完成，已交由引擎队列调度 (UUID=%s)", nodeUUID))
	m.notifyChange()

	go m.pollTaskLoop(ctx, cancel, job.taskID, nodeUUID, job.client)
}

func (m *Manager) markUploadFailure(taskID string, cancel context.CancelFunc, err error) {
	cancel()
	m.mu.Lock()
	delete(m.cancels, taskID)
	if cur, exists := m.tasks[taskID]; exists && cur.Status != StateCanceled {
		if errors.Is(err, context.Canceled) {
			cur.Status = StateCanceled
		} else {
			cur.Status = StateFailed
			cur.Error = err.Error()
		}
		cur.FinishedAt = time.Now().UnixMilli()
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	m.appendLog(taskID, "[ERROR] "+err.Error())
	m.notifyChange()
}

func (m *Manager) pollTaskLoop(ctx context.Context, cancel context.CancelFunc, taskID, nodeUUID string, client *nodeodx.Client) {
	defer func() {
		cancel()
		m.mu.Lock()
		delete(m.cancels, taskID)
		m.mu.Unlock()
	}()

	lastLine := 0
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		info, ierr := client.GetTaskInfo(context.Background(), nodeUUID)
		lines, lerr := client.GetTaskOutput(context.Background(), nodeUUID, lastLine)
		if lerr == nil && len(lines) > 0 {
			lastLine += len(lines)
			m.appendLogs(taskID, lines)
		}

		if ierr == nil {
			m.mu.Lock()
			cur, exists := m.tasks[taskID]
			if !exists {
				m.mu.Unlock()
				return
			}
			cur.Progress = info.Progress
			switch info.Status.Code {
			case 10:
				cur.Status = StateQueued
			case 20:
				cur.Status = StateRunning
				if cur.StartedAt == 0 {
					cur.StartedAt = time.Now().UnixMilli()
				}
			case 30:
				cur.Status = StateFailed
				cur.Error = info.Status.ErrorMessage
				cur.FinishedAt = time.Now().UnixMilli()
			case 40:
				cur.Status = StateCompleted
				cur.Progress = 100
				cur.FinishedAt = time.Now().UnixMilli()
			case 50:
				cur.Status = StateCanceled
				cur.FinishedAt = time.Now().UnixMilli()
			}
			m.refreshArtifactsLocked(cur)
			done := !isActiveState(cur.Status)
			_ = m.saveLocked()
			m.mu.Unlock()

			m.notifyChange()
			if done {
				return
			}
		} else if ctx.Err() != nil {
			return
		}

		select {
		case <-ctx.Done():
			// Continue polling briefly if canceled in NodeODX until status 50 is confirmed,
			// unless task record was deleted.
		case <-ticker.C:
		}
	}
}

// AppendTaskLog appends an external subsystem log line (such as crop export, terrain tiling, or splatting)
// to both the in-memory ring buffer and the task's persisted task_output.txt so logs survive app restarts.
func (m *Manager) AppendTaskLog(taskID, line string) {
	m.appendLog(taskID, line)
	m.persistTaskLogLine(taskID, line)
}

func (m *Manager) persistTaskLogLine(taskID, line string) {
	m.mu.RLock()
	rec := m.tasks[taskID]
	var outDir string
	if rec != nil {
		outDir = rec.OutputDir
		if outDir == "" && rec.NodeUUID != "" {
			outDir = filepath.Join(m.dataDir, rec.NodeUUID)
		}
	}
	m.mu.RUnlock()
	if outDir == "" {
		return
	}
	if info, err := os.Stat(outDir); err != nil || !info.IsDir() {
		return
	}
	m.logFileMu.Lock()
	defer m.logFileMu.Unlock()
	f, err := os.OpenFile(filepath.Join(outDir, "task_output.txt"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line + "\n")
}

// SetTerrainState updates terrain slicing status, refreshes discovered terrain artifacts, and persists state.
func (m *Manager) SetTerrainState(taskID string, slicing bool, errMsg string) {
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return
	}
	rec.TerrainSlicing = slicing
	rec.TerrainError = strings.TrimSpace(errMsg)
	m.refreshArtifactsLocked(rec)
	_ = m.saveLocked()
	m.mu.Unlock()
	m.notifyChange()
}

// SetSplatState updates Gaussian splatting generation status, refreshes discovered splat artifacts, and persists state.
func (m *Manager) SetSplatState(taskID string, running bool, errMsg string) {
	m.mu.Lock()
	rec, ok := m.tasks[taskID]
	if !ok {
		m.mu.Unlock()
		return
	}
	rec.SplatRunning = running
	rec.SplatError = strings.TrimSpace(errMsg)
	m.refreshArtifactsLocked(rec)
	_ = m.saveLocked()
	m.mu.Unlock()
	m.notifyChange()
}

func (m *Manager) appendLog(taskID, line string) {
	m.appendLogs(taskID, []string{line})
}

func (m *Manager) appendLogs(taskID string, lines []string) {
	if len(lines) == 0 {
		return
	}
	var immediate []string
	m.mu.Lock()
	ring := m.logs[taskID]
	if ring == nil {
		ring = engine.NewRingLog(1000)
		m.logs[taskID] = ring
	}
	for _, ln := range lines {
		ring.Append(ln)
	}
	if m.logPending == nil {
		m.logPending = make(map[string][]string)
	}
	buf := append(m.logPending[taskID], lines...)
	if len(buf) >= 80 {
		immediate = buf
		delete(m.logPending, taskID)
	} else {
		m.logPending[taskID] = buf
	}
	m.mu.Unlock()

	if len(immediate) > 0 && m.sink != nil {
		m.sink.OnTaskLogs(taskID, immediate)
	}
}

func (m *Manager) logFlushLoop() {
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		m.flushAllPendingLogs()
	}
}

func (m *Manager) flushAllPendingLogs() {
	if m.sink == nil {
		return
	}
	m.mu.Lock()
	if len(m.logPending) == 0 {
		m.mu.Unlock()
		return
	}
	batch := m.logPending
	m.logPending = make(map[string][]string)
	m.mu.Unlock()

	for id, lines := range batch {
		if len(lines) > 0 {
			m.sink.OnTaskLogs(id, lines)
		}
	}
}

func (m *Manager) flushTaskLogs(taskID string) {
	if m.sink == nil {
		return
	}
	m.mu.Lock()
	lines := m.logPending[taskID]
	delete(m.logPending, taskID)
	m.mu.Unlock()
	if len(lines) > 0 {
		m.sink.OnTaskLogs(taskID, lines)
	}
}

func (m *Manager) notifyChange() {
	m.mu.RLock()
	snap := m.sortedSnapshotLocked()
	m.mu.RUnlock()

	active := 0
	for _, t := range snap {
		if isActiveState(t.Status) {
			active++
		}
	}
	if m.sink != nil {
		m.sink.OnTasksChanged(snap)
		m.sink.OnActiveCountChanged(active)
	}
}


func (m *Manager) refreshArtifactsLocked(rec *TaskRecord) {
	dirName := rec.NodeUUID
	if dirName == "" {
		return
	}
	tdir := filepath.Join(m.dataDir, dirName)
	rec.OutputDir = tdir
	rootTileset := filepath.Join(tdir, "3d_tiles", "model", "tileset.json")
	if !isFile(rootTileset) && rec.Status == StateCompleted {
		_, _ = MergeSubmodelTilesetsIfNeeded(tdir)
	}
	rec.Has3DTiles = isFile(rootTileset)
	rec.HasDSM = isFile(filepath.Join(tdir, "odm_dem", "dsm.tif"))
	rec.HasDTM = isFile(filepath.Join(tdir, "odm_dem", "dtm.tif"))
	rec.HasOrthophoto = isFile(filepath.Join(tdir, "odm_orthophoto", "odm_orthophoto.tif"))
	rec.HasTerrainDTM = isFile(filepath.Join(tdir, "terrain_tiles", "dtm", "layer.json"))
	rec.HasTerrainDSM = isFile(filepath.Join(tdir, "terrain_tiles", "dsm", "layer.json"))
	rec.HasOpenSfM = isFile(filepath.Join(tdir, "opensfm", "reconstruction.json")) && isFile(filepath.Join(tdir, "opensfm", "reference_lla.json"))
	rec.HasSplat = isFile(filepath.Join(tdir, "splat_tiles", "tileset.json"))
	rec.HasSplatSourcePLY = isFile(filepath.Join(tdir, "splat_source.ply"))
	rec.HasSourceMesh = isFile(filepath.Join(tdir, "odm_texturing", "odm_textured_model_geo.obj")) || isFile(filepath.Join(tdir, "odm_25dtexturing", "odm_textured_model_geo.obj"))
	rec.HasClip = isFile(filepath.Join(tdir, "clip.json"))
}

func (m *Manager) sortedSnapshotLocked() []TaskRecord {
	out := make([]TaskRecord, 0, len(m.tasks))
	for _, rec := range m.tasks {
		out = append(out, *rec)
	}
	sort.Slice(out, func(i, j int) bool {
		ai, aj := stateRank(out[i].Status), stateRank(out[j].Status)
		if ai != aj {
			return ai < aj
		}
		return out[i].CreatedAt > out[j].CreatedAt
	})
	return out
}

func stateRank(s TaskState) int {
	switch s {
	case StateRunning:
		return 0
	case StateUploading:
		return 1
	case StateQueued:
		return 2
	case StateWaiting:
		return 3
	default:
		return 4
	}
}

func isActiveState(s TaskState) bool {
	return s == StateWaiting || s == StateUploading || s == StateQueued || s == StateRunning
}

// HasRunningTask reports whether any modeling task is currently uploading or running.
func (m *Manager) HasRunningTask() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, rec := range m.tasks {
		if rec.Status == StateRunning || rec.Status == StateUploading {
			return true
		}
	}
	return false
}

// HasActiveExecutions reports whether any direct job is running or its process is still exiting.
func (m *Manager) HasActiveExecutions() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.directRunning > 0 || len(m.cancels) > 0
}

func (m *Manager) saveLocked() error {
	if err := os.MkdirAll(m.workDir, 0o755); err != nil {
		log.Printf("[ERROR] 创建任务目录失败: %v", err)
		return err
	}
	list := m.sortedSnapshotLocked()
	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		log.Printf("[ERROR] 序列化 tasks.json 失败: %v", err)
		return err
	}
	metaPath := filepath.Join(m.workDir, "tasks.json")
	tmpPath := metaPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0o644); err != nil {
		log.Printf("[ERROR] 写入 tasks.json 临时文件失败: %v", err)
		return err
	}
	if err := os.Rename(tmpPath, metaPath); err != nil {
		log.Printf("[ERROR] 替换 tasks.json 失败: %v", err)
		return err
	}
	return nil
}

// PresetOptions converts an AeroMesh preset name ("fast", "standard", "fine", "split") into NodeODX options.
func PresetOptions(preset string, maxConc int) []nodeodx.TaskOption {
	switch preset {
	case "fast":
		return []nodeodx.TaskOption{
			{Name: "3d-tiles", Value: true},
			{Name: "3d-tiles-leaf", Value: 64},
			{Name: "3d-tiles-max-finest", Value: 6},
			{Name: "3d-tiles-max-texture-size", Value: 1024},
			{Name: "auto-boundary", Value: true},
			{Name: "feature-quality", Value: "low"},
			{Name: "pc-quality", Value: "lowest"},
			{Name: "mesh-octree-depth", Value: 9},
			{Name: "mesh-size", Value: 150000},
			{Name: "max-concurrency", Value: maxConc},
			{Name: "optimize-disk-space", Value: true},
			{Name: "skip-orthophoto", Value: true},
			{Name: "use-3dmesh", Value: true},
			{Name: "use-exif", Value: true},
		}
	case "fine":
		return []nodeodx.TaskOption{
			{Name: "3d-tiles", Value: true},
			{Name: "3d-tiles-leaf", Value: 16},
			{Name: "3d-tiles-max-finest", Value: 8},
			{Name: "3d-tiles-max-texture-size", Value: 2048},
			{Name: "auto-boundary", Value: true},
			{Name: "cog", Value: true},
			{Name: "crop", Value: 3},
			{Name: "dem-gapfill-steps", Value: 3},
			{Name: "dem-resolution", Value: 5},
			{Name: "dsm", Value: true},
			{Name: "dtm", Value: true},
			{Name: "feature-quality", Value: "high"},
			{Name: "gltf", Value: true},
			{Name: "max-concurrency", Value: maxConc},
			{Name: "mesh-octree-depth", Value: 11},
			{Name: "mesh-size", Value: 500000},
			{Name: "optimize-disk-space", Value: true},
			{Name: "orthophoto-png", Value: true},
			{Name: "orthophoto-resolution", Value: 5},
			{Name: "pc-classify", Value: true},
			{Name: "pc-ept", Value: true},
			{Name: "pc-filter", Value: 5},
			{Name: "pc-quality", Value: "medium"},
			{Name: "tiles", Value: true},
			{Name: "use-exif", Value: true},
		}
	case "split":
		return []nodeodx.TaskOption{
			{Name: "3d-tiles", Value: true},
			{Name: "3d-tiles-leaf", Value: 32},
			{Name: "3d-tiles-max-finest", Value: 8},
			{Name: "3d-tiles-max-texture-size", Value: 2048},
			{Name: "auto-boundary", Value: true},
			{Name: "cog", Value: true},
			{Name: "crop", Value: 3},
			{Name: "dem-gapfill-steps", Value: 3},
			{Name: "dem-resolution", Value: 5},
			{Name: "dsm", Value: true},
			{Name: "dtm", Value: true},
			{Name: "feature-quality", Value: "medium"},
			{Name: "gltf", Value: true},
			{Name: "max-concurrency", Value: maxConc},
			{Name: "merge", Value: "all"},
			{Name: "mesh-octree-depth", Value: 10},
			{Name: "mesh-size", Value: 300000},
			{Name: "optimize-disk-space", Value: true},
			{Name: "orthophoto-png", Value: true},
			{Name: "orthophoto-resolution", Value: 5},
			{Name: "pc-classify", Value: true},
			{Name: "pc-ept", Value: true},
			{Name: "pc-filter", Value: 5},
			{Name: "pc-quality", Value: "low"},
			{Name: "split", Value: 250},
			{Name: "split-overlap", Value: 150},
			{Name: "tiles", Value: true},
			{Name: "use-exif", Value: true},
		}
	default:
		return []nodeodx.TaskOption{
			{Name: "3d-tiles", Value: true},
			{Name: "3d-tiles-leaf", Value: 32},
			{Name: "3d-tiles-max-finest", Value: 8},
			{Name: "3d-tiles-max-texture-size", Value: 2048},
			{Name: "auto-boundary", Value: true},
			{Name: "cog", Value: true},
			{Name: "crop", Value: 3},
			{Name: "dem-gapfill-steps", Value: 3},
			{Name: "dem-resolution", Value: 5},
			{Name: "dsm", Value: true},
			{Name: "dtm", Value: true},
			{Name: "feature-quality", Value: "medium"},
			{Name: "gltf", Value: true},
			{Name: "max-concurrency", Value: maxConc},
			{Name: "mesh-octree-depth", Value: 10},
			{Name: "mesh-size", Value: 300000},
			{Name: "optimize-disk-space", Value: true},
			{Name: "orthophoto-png", Value: true},
			{Name: "orthophoto-resolution", Value: 5},
			{Name: "pc-classify", Value: true},
			{Name: "pc-ept", Value: true},
			{Name: "pc-filter", Value: 5},
			{Name: "pc-quality", Value: "low"},
			{Name: "tiles", Value: true},
			{Name: "use-exif", Value: true},
		}
	}
}

func newShortID() string {
	buf := make([]byte, 6)
	_, _ = rand.Read(buf)
	return "job-" + hex.EncodeToString(buf)
}


func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func readTailLines(path string, maxLines int) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()

	var lines []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		lines = append(lines, sc.Text())
		if len(lines) > maxLines {
			lines = lines[1:]
		}
	}
	return lines
}
