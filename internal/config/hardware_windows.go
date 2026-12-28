//go:build windows

// 文件说明：Windows 平台物理内存探测实现（条件编译文件）。
// 核心职责：通过 golang.org/x/sys/windows 动态加载 kernel32.dll 的 GlobalMemoryStatusEx API，
// 使用 unsafe.Sizeof 传入结构体大小后读取宿主机总物理内存字节数。

package config

import (
	"context"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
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
	kernel32Mem              = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = kernel32Mem.NewProc("GlobalMemoryStatusEx")
)

func detectMemoryStats() (totalPhys, commitLimit, commitAvail uint64) {
	var st memoryStatusEx
	st.dwLength = uint32(unsafe.Sizeof(st))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 {
		return 0, 0, 0
	}
	return st.ullTotalPhys, st.ullTotalPageFile, st.ullAvailPageFile
}

func detectNvidiaGPU() (hasGPU bool, name string, count int, vramGB float64) {
	exe, err := exec.LookPath("nvidia-smi")
	if err != nil {
		fallback := `C:\Windows\System32\nvidia-smi.exe`
		if _, serr := os.Stat(fallback); serr == nil {
			exe = fallback
		} else {
			return false, "", 0, 0
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, exe, "--query-gpu=name,memory.total", "--format=csv,noheader,nounits")
	cmd.SysProcAttr = &windows.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
	out, err := cmd.Output()
	if err != nil {
		return false, "", 0, 0
	}
	return parseNvidiaSMIOutput(string(out))
}

func parseNvidiaSMIOutput(raw string) (hasGPU bool, name string, count int, vramGB float64) {
	var maxMiB float64
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			continue
		}
		gName := strings.TrimSpace(parts[0])
		mib, perr := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
		if perr != nil || mib <= 0 {
			continue
		}
		count++
		if name == "" {
			name = gName
		}
		if mib > maxMiB {
			maxMiB = mib
		}
	}
	if count == 0 {
		return false, "", 0, 0
	}
	return true, name, count, math.Round((maxMiB/1024.0)*10) / 10
}
