//go:build !windows

// 文件说明：非 Windows 平台物理内存探测实现（条件编译文件）。
// 核心职责：读取 Linux 的 /proc/meminfo 中的 MemTotal 行，换算为物理内存总字节数。

package config

import (
	"os"
	"strconv"
	"strings"
)

func detectMemoryStats() (totalPhys, commitLimit, commitAvail uint64) {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0, 0, 0
	}
	var swapTotal, memAvail, swapFree uint64
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		kb, perr := strconv.ParseUint(fields[1], 10, 64)
		if perr != nil {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			totalPhys = kb * 1024
		case "SwapTotal:":
			swapTotal = kb * 1024
		case "MemAvailable:":
			memAvail = kb * 1024
		case "SwapFree:":
			swapFree = kb * 1024
		}
	}
	if totalPhys > 0 && swapTotal > 0 {
		commitLimit = totalPhys + swapTotal
		commitAvail = memAvail + swapFree
	}
	return totalPhys, commitLimit, commitAvail
}

func detectNvidiaGPU() (hasGPU bool, name string, count int, vramGB float64) {
	return false, "", 0, 0
}
