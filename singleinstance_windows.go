//go:build windows

// 文件说明：Windows 单实例互斥锁实现。
// 核心职责：通过当前用户会话命名空间的命名互斥体（Local\AeroMesh-SingleInstance）阻止重复启动，
// 第二个实例检测到已存在时弹出原生提示并退出，避免双开同抢任务数据目录。

package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

const singleInstanceMutexName = `Local\AeroMesh-SingleInstance`

var (
	procCreateMutexW = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreateMutexW")
	procMessageBoxW  = windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW")
)

type singleInstanceLock struct {
	handle windows.Handle
}

// acquireSingleInstanceLock 尝试获取当前用户会话级单实例锁；返回 false 表示已有实例在运行。
func acquireSingleInstanceLock() (*singleInstanceLock, bool) {
	namePtr, err := windows.UTF16PtrFromString(singleInstanceMutexName)
	if err != nil {
		return nil, true
	}
	h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
	if h == 0 {
		// 互斥体创建失败时不阻断启动，避免系统异常导致程序完全打不开。
		return nil, true
	}
	if callErr == windows.ERROR_ALREADY_EXISTS {
		_ = windows.CloseHandle(windows.Handle(h))
		return nil, false
	}
	return &singleInstanceLock{handle: windows.Handle(h)}, true
}

func (l *singleInstanceLock) Release() {
	if l != nil && l.handle != 0 {
		_ = windows.CloseHandle(l.handle)
		l.handle = 0
	}
}

// showAlreadyRunningNotice 通过原生 MessageBox 提示用户程序已在运行。
func showAlreadyRunningNotice() {
	msgPtr, _ := windows.UTF16PtrFromString("AeroMesh 已在运行中，请查看系统托盘图标。")
	titlePtr, _ := windows.UTF16PtrFromString("AeroMesh")
	const mbOK, mbIconInformation, mbSetForeground = 0x00000000, 0x00000040, 0x00010000
	_, _, _ = procMessageBoxW.Call(0, uintptr(unsafe.Pointer(msgPtr)), uintptr(unsafe.Pointer(titlePtr)), mbOK|mbIconInformation|mbSetForeground)
}
