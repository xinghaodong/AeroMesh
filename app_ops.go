// 文件说明：应用级操作门与任务子操作登记表。
// 核心职责：
// 1. 为入队、地形切片、高斯泼溅、裁剪导出、安装更新等长操作提供共享读锁，切换存储目录时独占写锁；
// 2. 登记每个任务正在执行的后台子操作（地形 / 高斯 / 裁剪），供删除任务前统一校验，避免并发写同一目录。

package main

import (
	"errors"
	"fmt"

	"aeromesh/internal/config"
)

const (
	taskOpTerrain    = "地形切片"
	taskOpSplat      = "高斯泼溅"
	taskOpCropExport = "真裁剪导出"
)

// beginSharedOp 准入长操作（持有操作门读锁）；返回释放函数。
func (a *App) beginSharedOp() func() {
	a.opGate.RLock()
	return a.opGate.RUnlock
}

// blockingWorkReason 汇总当前阻止切换存储目录的后台工作，返回空串表示空闲。
func (a *App) blockingWorkReason() string {
	if a.tasks != nil && a.hasActiveModelingTasks() {
		return "当前有建模任务正在运行，请等待完成后再修改存储目录"
	}
	if a.tasks != nil && a.tasks.HasActiveExecutions() {
		return "建模任务仍在运行或进程退出中，请稍后再切换存储目录"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.taskOps) > 0 || len(a.terrainCancels) > 0 || len(a.splatCancels) > 0 || len(a.cropExportCancels) > 0 {
		return "当前有地形切片 / 高斯泼溅 / 裁剪导出任务正在运行，请等待完成或取消后再修改存储目录"
	}
	if a.installCancel != nil || a.splatInstallCancel != nil || a.appUpdateCancel != nil {
		return "当前有引擎或程序安装更新正在进行，请等待完成后再修改存储目录"
	}
	if len(a.removingTasks) > 0 {
		return "当前有任务正在删除，请稍后再修改存储目录"
	}
	return ""
}

// beginTaskOpLocked 在已持有 a.mu 时检查并登记任务子操作。
func (a *App) beginTaskOpLocked(taskID, opLabel string) error {
	if a.removingTasks[taskID] {
		return errors.New("该任务正在删除中，请稍后再试")
	}
	if existing, ok := a.taskOps[taskID]; ok {
		return fmt.Errorf("该任务正在执行「%s」，请等待完成或取消", existing)
	}
	if a.taskOps == nil {
		a.taskOps = make(map[string]string)
	}
	a.taskOps[taskID] = opLabel
	return nil
}

// endTaskOp 注销任务子操作登记。
func (a *App) endTaskOp(taskID, opLabel string) {
	a.mu.Lock()
	if cur, ok := a.taskOps[taskID]; ok && cur == opLabel {
		delete(a.taskOps, taskID)
	}
	a.mu.Unlock()
}

// snapshotPaths 返回当前路径配置快照（避免无锁读取 a.paths 与 SaveSettings 竞态）。
func (a *App) snapshotPaths() config.Paths {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.paths
}

// snapshotDataDir 返回当前数据目录快照。
func (a *App) snapshotDataDir() string {
	return a.snapshotPaths().DataDir
}
