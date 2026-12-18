//go:build windows

// 文件说明：Windows 防休眠控制（条件编译文件）。
// 核心职责：调用 kernel32.dll 的 SetThreadExecutionState，在建模任务长时间运行（如通宵重建）期间阻止系统自动休眠中断任务。

package engine

import "golang.org/x/sys/windows"

const (
	esContinuous     uint32 = 0x80000000
	esSystemRequired uint32 = 0x00000001
)

var (
	kernel32                 = windows.NewLazySystemDLL("kernel32.dll")
	procSetThreadExecState   = kernel32.NewProc("SetThreadExecutionState")
)

// SetPreventSleep prevents Windows from entering idle sleep while long jobs are active.
func SetPreventSleep(active bool) {
	flags := esContinuous
	if active {
		flags |= esSystemRequired
	}
	_, _, _ = procSetThreadExecState.Call(uintptr(flags))
}
