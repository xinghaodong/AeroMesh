//go:build !windows

// 文件说明：非 Windows 平台防休眠空实现占位（保持跨平台调用接口一致）。

package engine

// SetPreventSleep is a no-op fallback on non-Windows platforms.
func SetPreventSleep(_ bool) {}
