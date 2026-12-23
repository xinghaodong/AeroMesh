//go:build !windows

// 文件说明：非 Windows 平台物理内存探测实现（条件编译文件）。
// 核心职责：读取 Linux 的 /proc/meminfo 中的 MemTotal 行，换算为物理内存总字节数。

package config

import (
	"os"
	"strconv"
	"strings"
)

func detectTotalRAMBytes() uint64 {
	raw, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "MemTotal:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				if kb, perr := strconv.ParseUint(fields[1], 10, 64); perr == nil {
					return kb * 1024
				}
			}
		}
	}
	return 0
}

func detectNvidiaGPU() (hasGPU bool, name string, count int, vramGB float64) {
	return false, "", 0, 0
}
