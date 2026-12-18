//go:build windows

// 文件说明：Windows 平台物理内存探测实现（条件编译文件）。
// 核心职责：通过 golang.org/x/sys/windows 动态加载 kernel32.dll 的 GlobalMemoryStatusEx API，
// 使用 unsafe.Sizeof 传入结构体大小后读取宿主机总物理内存字节数。

package config

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

type memoryStatusEx struct {
	dwLength                uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

var (
	kernel32Mem                = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx   = kernel32Mem.NewProc("GlobalMemoryStatusEx")
)

func detectTotalRAMBytes() uint64 {
	var st memoryStatusEx
	st.dwLength = uint32(unsafe.Sizeof(st))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 {
		return 0
	}
	return st.ullTotalPhys
}
