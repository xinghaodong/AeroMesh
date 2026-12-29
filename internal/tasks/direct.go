// 文件说明：Direct ODX 任务调度器扩展（去 NodeODX 模式）。
// 核心职责：
// 1. 同盘照片优先使用 os.Link 硬链接零拷贝导入（1000 张 10GB 秒级完成、零双倍占盘），跨盘自动回退流式拷贝；
// 2. 使用轻量 Go 并发槽位队列（maxParallel 运行时动态生效，改并发/线程无需重启引擎）；
// 3. 每个任务独立绑定 Win32 Job Object，实时接收 127.0.0.1:6367 UDP 进度并持久化 task_output.txt。

package tasks

import (
	"aeromesh/internal/engine"
	"aeromesh/internal/nodeodx"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// DirectRunner executes an ODX reconstruction directly without NodeODX.
type DirectRunner interface {
	RunTask(ctx context.Context, taskUUID, dataDir string, options []nodeodx.TaskOption, ktx2Threads int, onLog func(line string), onProgress func(upd engine.ProgressUpdate)) error
}

type directJob struct {
	taskID      string
	nodeUUID    string
	images      []string
	options     []nodeodx.TaskOption
	ktx2Threads int
	runner      DirectRunner
}

// SetMaxParallel updates the direct ODX queue concurrency limit immediately without restarting.
func (m *Manager) SetMaxParallel(n int) {
	if n <= 0 {
		n = 1
	}
	m.mu.Lock()
	m.maxParallel = n
	m.mu.Unlock()
	m.dispatchDirectLocked()
}

// EnqueueDirect validates options, hardlinks/copies photos into DataDir/<uuid>/images, and runs ODX directly.
func (m *Manager) EnqueueDirect(
	runner DirectRunner,
	name, photoDir, preset string,
	images []string,
	maxConc, ktx2Threads int,
	customOptions map[string]any,
	schema []OptionSchemaItem,
) (TaskRecord, error) {
	if runner == nil {
		return TaskRecord{}, errors.New("ODX 引擎尚未就绪，请等待自动初始化完成")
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
	nodeUUID := newUUIDv4()
	m.mu.RLock()
	dataDir := m.dataDir
	m.mu.RUnlock()
	taskDir := filepath.Join(dataDir, nodeUUID)
	rec := TaskRecord{
		ID:             id,
		NodeUUID:       nodeUUID,
		Name:           cleanName,
		PhotoDir:       cleanPhoto,
		Preset:         normPreset,
		Status:         StateWaiting,
		UploadTotal:    len(images),
		ImagesCount:    len(images),
		CreatedAt:      time.Now().UnixMilli(),
		OutputDir:      taskDir,
		CustomOptions:  cleanCustom,
		KeepSourceMesh: ExtractKeepSourceMesh(cleanCustom),
	}

	m.mu.Lock()
	m.tasks[id] = &rec
	m.logs[id] = engine.NewRingLog(1000)
	m.directQueue = append(m.directQueue, directJob{
		taskID:      id,
		nodeUUID:    nodeUUID,
		images:      images,
		options:     resolvedOpts,
		ktx2Threads: ktx2Threads,
		runner:      runner,
	})
	_ = m.saveLocked()
	m.mu.Unlock()

	if len(cleanCustom) > 0 {
		m.appendLog(id, fmt.Sprintf("[AeroMesh] 任务已入队：%s（%d 张照片，方案=%s，自定义参数 %d 项，线程=%d）", cleanName, len(images), normPreset, len(cleanCustom), maxConc))
	} else {
		m.appendLog(id, fmt.Sprintf("[AeroMesh] 任务已入队：%s（%d 张照片，方案=%s，线程=%d）", cleanName, len(images), normPreset, maxConc))
	}
	m.notifyChange()
	m.dispatchDirectLocked()
	return rec, nil
}

func (m *Manager) dispatchDirectLocked() {
	m.mu.Lock()
	limit := m.maxParallel
	if limit <= 0 {
		limit = 1
	}
	var toStart []directJob
	for m.directRunning < limit && len(m.directQueue) > 0 {
		job := m.directQueue[0]
		m.directQueue = m.directQueue[1:]

		rec, ok := m.tasks[job.taskID]
		if !ok || rec.Status == StateCanceled {
			continue
		}
		m.directRunning++
		toStart = append(toStart, job)
	}
	m.mu.Unlock()

	for _, job := range toStart {
		go m.executeDirectJob(job)
	}
}

func (m *Manager) executeDirectJob(job directJob) {
	defer func() {
		m.mu.Lock()
		if m.directRunning > 0 {
			m.directRunning--
		}
		delete(m.cancels, job.taskID)
		m.mu.Unlock()
		m.dispatchDirectLocked()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	m.mu.Lock()
	rec, ok := m.tasks[job.taskID]
	if !ok || rec.Status == StateCanceled {
		m.mu.Unlock()
		return
	}
	m.cancels[job.taskID] = cancel
	rec.Status = StateUploading
	_ = m.saveLocked()
	dataDir := m.dataDir
	taskDir := filepath.Join(dataDir, job.nodeUUID)
	m.mu.Unlock()
	m.notifyChange()

	imagesDir := filepath.Join(taskDir, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		m.finishDirectFailure(job.taskID, err)
		return
	}

	var logMu sync.Mutex
	logFile, _ := os.OpenFile(filepath.Join(taskDir, "task_output.txt"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if logFile != nil {
		defer logFile.Close()
	}
	uiLimiter := newUILogLimiter()
	writeLog := func(line string) {
		if logFile != nil {
			logMu.Lock()
			_, _ = logFile.WriteString(line + "\n")
			logMu.Unlock()
		}
		if uiLimiter.Allow(line) {
			m.appendLog(job.taskID, line)
		}
	}

	linked, copied, err := prepareTaskImages(ctx, imagesDir, job.images, func(done, total int) {
		m.mu.Lock()
		if cur, exists := m.tasks[job.taskID]; exists {
			cur.UploadDone = done
			cur.UploadTotal = total
		}
		m.mu.Unlock()
		m.notifyChange()
	})
	if err != nil {
		m.finishDirectFailure(job.taskID, err)
		return
	}
	if linked > 0 && copied == 0 {
		writeLog(fmt.Sprintf("[AeroMesh] 照片已零拷贝就绪：%d 张（硬链接，不占额外磁盘）", linked))
	} else {
		writeLog(fmt.Sprintf("[AeroMesh] 照片已就绪：硬链接 %d 张，跨盘拷贝 %d 张", linked, copied))
	}

	m.mu.Lock()
	if cur, exists := m.tasks[job.taskID]; exists && cur.Status != StateCanceled {
		cur.Status = StateRunning
		if cur.StartedAt == 0 {
			cur.StartedAt = time.Now().UnixMilli()
		}
		cur.Stage = "启动重建引擎"
		cur.UploadDone = len(job.images)
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	m.notifyChange()

	writeLog(fmt.Sprintf("[AeroMesh] 直连启动 ODX 重建引擎 (UUID=%s)...", job.nodeUUID))

	var lastNotify time.Time
	var pctMu sync.Mutex
	onProgress := func(upd engine.ProgressUpdate) {
		stageOrSubChanged := false
		m.mu.Lock()
		if cur, exists := m.tasks[job.taskID]; exists && cur.Status == StateRunning {
			if upd.Stage != "" && upd.Stage != cur.Stage {
				cur.Stage = upd.Stage
				if !strings.Contains(cur.Stage, "稠密点云重建") {
					cur.StageDetail = ""
				}
				stageOrSubChanged = true
			}
			if upd.IsSplit != cur.IsSplit || upd.SubmodelIndex != cur.SubmodelIndex || upd.SubmodelTotal != cur.SubmodelTotal || upd.ProgressIndeterminate != cur.ProgressIndeterminate {
				stageOrSubChanged = true
			}
			cur.IsSplit = upd.IsSplit
			cur.SubmodelIndex = upd.SubmodelIndex
			cur.SubmodelTotal = upd.SubmodelTotal
			cur.SubmodelProgress = upd.SubmodelProgress
			cur.ProgressIndeterminate = upd.ProgressIndeterminate
			if !upd.ProgressIndeterminate && upd.Percent > cur.Progress {
				cur.Progress = upd.Percent
			}
		}
		m.mu.Unlock()

		pctMu.Lock()
		now := time.Now()
		shouldEmit := stageOrSubChanged || upd.Percent >= 100 || now.Sub(lastNotify) >= 250*time.Millisecond
		if shouldEmit {
			lastNotify = now
		}
		pctMu.Unlock()
		if shouldEmit {
			m.notifyChange()
		}
	}

	probeDone := make(chan struct{})
	go func() {
		probe := newDepthmapProbe(taskDir, len(job.images))
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		var lastHeartbeatDetail string
		var lastHeartbeatAt time.Time
		var stageDetailSince time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case <-probeDone:
				return
			case <-ticker.C:
				m.mu.RLock()
				cur, exists := m.tasks[job.taskID]
				active := exists && cur.Status == StateRunning && strings.Contains(cur.Stage, "稠密点云重建")
				isSplit := false
				subIdx := 0
				prevDetail := ""
				if exists {
					isSplit = cur.IsSplit
					subIdx = cur.SubmodelIndex
					prevDetail = cur.StageDetail
				}
				m.mu.RUnlock()

				if !active {
					continue
				}
				detail := probe.Poll(isSplit, subIdx)
				now := time.Now()
				if detail != "" && detail != prevDetail {
					stageDetailSince = now
				}
				if detail != "" && stageDetailSince.IsZero() {
					stageDetailSince = now
				}
				if shouldEmitDepthmapHeartbeat(detail, lastHeartbeatDetail, now.Sub(lastHeartbeatAt)) {
					if detail == lastHeartbeatDetail {
						mins := int(now.Sub(stageDetailSince).Minutes())
						if mins < 1 {
							mins = 1
						}
						writeLog(fmt.Sprintf("[AeroMesh] 稠密点云仍在执行（%s），本子阶段已持续 %d 分钟", detail, mins))
					} else {
						writeLog(fmt.Sprintf("[AeroMesh] 稠密点云进度：%s", detail))
					}
					lastHeartbeatDetail = detail
					lastHeartbeatAt = now
				}
				if detail == prevDetail {
					continue
				}
				m.mu.Lock()
				if cur, exists := m.tasks[job.taskID]; exists && cur.Status == StateRunning && strings.Contains(cur.Stage, "稠密点云重建") {
					cur.StageDetail = detail
				}
				m.mu.Unlock()
				m.notifyChange()
			}
		}
	}()

	runErr := job.runner.RunTask(ctx, job.nodeUUID, dataDir, job.options, job.ktx2Threads, writeLog, onProgress)
	close(probeDone)
	if runErr != nil {
		m.finishDirectFailure(job.taskID, runErr)
		return
	}

	m.mu.Lock()
	if cur, exists := m.tasks[job.taskID]; exists && cur.Status == StateRunning && cur.IsSplit {
		cur.Stage = "合并分块 3D Tiles"
		cur.StageDetail = ""
		cur.ProgressIndeterminate = false
		if cur.Progress < 99 {
			cur.Progress = 99
		}
	}
	m.mu.Unlock()
	m.notifyChange()

	if res, merr := MergeSubmodelTilesetsIfNeeded(taskDir); merr != nil {
		writeLog(fmt.Sprintf("[AeroMesh][WARN] 合并分块 3D Tiles 失败：%v", merr))
	} else if res != nil {
		writeLog(fmt.Sprintf("[AeroMesh] 已自动合并 %d 个分块子模型的 3D Tiles（硬链接 %d / 拷贝 %d，共 %d 个根节点）", res.SubmodelCount, res.LinkedFiles, res.CopiedFiles, res.ChildCount))
	}

	var keepSourceMesh bool
	m.mu.RLock()
	if cur, exists := m.tasks[job.taskID]; exists {
		keepSourceMesh = cur.KeepSourceMesh || ExtractKeepSourceMesh(cur.CustomOptions)
	}
	m.mu.RUnlock()

	if cres, cerr := CleanupIntermediateArtifacts(taskDir, CleanupOptions{KeepSourceMesh: keepSourceMesh}); cerr != nil {
		writeLog(fmt.Sprintf("[AeroMesh][WARN] 自动清理中间缓存部分失败：%v", cerr))
	} else if len(cres.RemovedEntries) > 0 {
		writeLog(fmt.Sprintf("[AeroMesh] 已自动清理 %d 项中间缓存，释放 %s 磁盘空间", len(cres.RemovedEntries), formatBytesGB(cres.ReclaimedBytes)))
	}
	if keepSourceMesh {
		writeLog("[AeroMesh] 已按任务配置保留源网格目录（odm_texturing），支持后续导出真裁剪 3D Tiles")
	}

	m.mu.Lock()
	if cur, exists := m.tasks[job.taskID]; exists && cur.Status != StateCanceled {
		cur.Status = StateCompleted
		cur.Progress = 100
		cur.Stage = ""
		cur.StageDetail = ""
		cur.SubmodelProgress = 0
		cur.ProgressIndeterminate = false
		cur.FinishedAt = time.Now().UnixMilli()
		m.refreshArtifactsLocked(cur)
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	writeLog("[AeroMesh] 三维重建已完成")
	m.flushTaskLogs(job.taskID)
	m.notifyChange()
}

func (m *Manager) finishDirectFailure(taskID string, err error) {
	m.mu.Lock()
	cur, exists := m.tasks[taskID]
	if exists && cur.Status != StateCanceled {
		if errors.Is(err, context.Canceled) {
			cur.Status = StateCanceled
		} else {
			cur.Status = StateFailed
			cur.Error = err.Error()
		}
		cur.StageDetail = ""
		cur.ProgressIndeterminate = false
		cur.FinishedAt = time.Now().UnixMilli()
		m.refreshArtifactsLocked(cur)
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	if !errors.Is(err, context.Canceled) {
		m.appendLog(taskID, "[ERROR] "+err.Error())
	}
	m.flushTaskLogs(taskID)
	m.notifyChange()
}

func prepareTaskImages(ctx context.Context, imagesDir string, images []string, onProgress func(done, total int)) (linked, copied int, err error) {
	total := len(images)
	usedNames := make(map[string]struct{}, total)
	for i, src := range images {
		if err := ctx.Err(); err != nil {
			return linked, copied, err
		}
		targetName := uniqueImageFilename(src, usedNames)
		dst := filepath.Join(imagesDir, targetName)
		if _, statErr := os.Stat(dst); statErr == nil {
			linked++
		} else if lerr := os.Link(src, dst); lerr == nil {
			linked++
		} else {
			if cerr := copySingleFile(src, dst); cerr != nil {
				return linked, copied, fmt.Errorf("导入照片 %s 失败: %w", targetName, cerr)
			}
			copied++
		}
		if onProgress != nil && ((i+1)%20 == 0 || i+1 == total) {
			onProgress(i+1, total)
		}
	}
	return linked, copied, nil
}

func sanitizeASCIIFilename(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "._")
}

func uniqueImageFilename(src string, used map[string]struct{}) string {
	base := filepath.Base(src)
	ext := strings.ToLower(filepath.Ext(base))
	stem := sanitizeASCIIFilename(strings.TrimSuffix(base, filepath.Ext(base)))
	if stem == "" {
		stem = "img"
	}
	cand := stem + ext
	key := strings.ToLower(cand)
	if _, exists := used[key]; !exists {
		used[key] = struct{}{}
		return cand
	}
	for n := 2; ; n++ {
		cand = fmt.Sprintf("%s_%d%s", stem, n, ext)
		ckey := strings.ToLower(cand)
		if _, exists := used[ckey]; !exists {
			used[ckey] = struct{}{}
			return cand
		}
	}
}

func copySingleFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func shouldEmitDepthmapHeartbeat(detail, lastDetail string, elapsed time.Duration) bool {
	if detail == "" {
		return false
	}
	if lastDetail == "" {
		return true
	}
	if detail == lastDetail {
		// Keepalive log when a sub-stage appears frozen (e.g., fusing/filtering or genuine hang).
		return elapsed >= 4*time.Minute
	}
	for _, milestone := range []string{"几何优化第 ", "几何优化完成", "点云融合完成", "点云过滤完成"} {
		if strings.Contains(detail, milestone) && !strings.Contains(lastDetail, milestone) {
			return true
		}
	}
	return elapsed >= 60*time.Second
}

func newUUIDv4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
