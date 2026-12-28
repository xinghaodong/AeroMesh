// 文件说明：硬件资源探测与自动算力调度规划器。
// 核心职责：根据本机逻辑 CPU 核心数与物理内存大小，自动计算安全的并发任务数（-q）、
// 单任务最大计算线程数（封顶 24 防止工作站爆内存）以及 KTX2 纹理压制线程数；同时校验手动设置是否过载并输出告警摘要。

package config

import (
	"fmt"
	"math"
	"runtime"
)

// HardwareProfile describes host CPU logical threads, physical memory, Windows commit/pagefile limits, and optional NVIDIA GPU.
type HardwareProfile struct {
	CPUCores      int     `json:"cpuCores"`
	TotalRAMGB    float64 `json:"totalRamGb"`
	CommitLimitGB float64 `json:"commitLimitGb,omitempty"`
	PageFileGB    float64 `json:"pageFileGb,omitempty"`
	CommitAvailGB float64 `json:"commitAvailGb,omitempty"`
	HasGPU        bool    `json:"hasGpu"`
	GPUName       string  `json:"gpuName,omitempty"`
	GPUCount      int     `json:"gpuCount,omitempty"`
	GPUVRAMGB     float64 `json:"gpuVramGb,omitempty"`
}

func bytesToGBRound1(b uint64) float64 {
	return math.Round((float64(b)/(1024*1024*1024))*10) / 10
}

// RefreshMemoryStatus updates host physical RAM, commit limit, pagefile size, and current available commit in-place.
func RefreshMemoryStatus(hw *HardwareProfile) {
	if hw == nil {
		return
	}
	physBytes, commitLimitBytes, commitAvailBytes := detectMemoryStats()
	if physBytes > 0 {
		hw.TotalRAMGB = bytesToGBRound1(physBytes)
	}
	if commitLimitBytes > physBytes && physBytes > 0 {
		hw.CommitLimitGB = bytesToGBRound1(commitLimitBytes)
		hw.PageFileGB = math.Round((float64(commitLimitBytes-physBytes)/(1024*1024*1024))*10) / 10
		hw.CommitAvailGB = bytesToGBRound1(commitAvailBytes)
	} else {
		hw.CommitLimitGB = 0
		hw.PageFileGB = 0
		hw.CommitAvailGB = 0
	}
}

// ResourcePlan holds resolved concurrency and thread limits derived from config and hardware.
type ResourcePlan struct {
	Hardware                HardwareProfile `json:"hardware"`
	AutoQueue               bool            `json:"autoQueue"`
	AutoThreads             bool            `json:"autoThreads"`
	MaxAllowedQueue         int             `json:"maxAllowedQueue"`
	MaxAllowedThreads       int             `json:"maxAllowedThreads"`
	EffectiveParallelQueue  int             `json:"effectiveParallelQueue"`
	EffectiveMaxConcurrency int             `json:"effectiveMaxConcurrency"`
	EffectiveKtx2Threads    int             `json:"effectiveKtx2Threads"`
	Warning                 string          `json:"warning,omitempty"`
	Summary                 string          `json:"summary"`
}

// DetectHardware reads host logical CPU count, physical/virtual memory stats, and NVIDIA GPU metadata.
func DetectHardware() HardwareProfile {
	cores := runtime.NumCPU()
	if cores < 1 {
		cores = 1
	}
	hasGPU, gpuName, gpuCount, gpuVRAMGB := detectNvidiaGPU()
	hw := HardwareProfile{
		CPUCores:  cores,
		HasGPU:    hasGPU,
		GPUName:   gpuName,
		GPUCount:  gpuCount,
		GPUVRAMGB: gpuVRAMGB,
	}
	RefreshMemoryStatus(&hw)
	return hw
}

// HardwareCaps computes safe maximum manual overrides supported by the current machine.
func HardwareCaps(hw HardwareProfile) (maxQueue, maxThreads int) {
	cores := hw.CPUCores
	if cores < 1 {
		cores = 1
	}
	maxThreads = cores
	if maxThreads > 64 {
		maxThreads = 64
	}

	ramGB := hw.TotalRAMGB
	switch {
	case ramGB >= 96 && cores >= 24:
		maxQueue = 4
	case ramGB >= 48 && cores >= 16:
		maxQueue = 3
	case (ramGB == 0 || ramGB >= 16) && cores >= 8:
		maxQueue = 2
	default:
		maxQueue = 1
	}
	return maxQueue, maxThreads
}

// ResolveResourcePlan computes safe per-task thread and queue limits from cfg and hw.
// Zero values in cfg.ParallelQueue or cfg.MaxConcurrency select automatic allocation.
func ResolveResourcePlan(cfg AppConfig, hw HardwareProfile) ResourcePlan {
	cores := hw.CPUCores
	if cores < 1 {
		cores = 1
	}
	ramGB := hw.TotalRAMGB
	maxQueue, maxThreads := HardwareCaps(hw)

	autoQueue := cfg.ParallelQueue <= 0
	queue := cfg.ParallelQueue
	if autoQueue {
		switch {
		case ramGB >= 256 && cores >= 48:
			queue = 3
		case ramGB >= 96 && cores >= 24:
			queue = 2
		default:
			queue = 1
		}
	}
	if queue < 1 {
		queue = 1
	} else if queue > maxQueue {
		queue = maxQueue
	}

	autoThreads := cfg.MaxConcurrency <= 0
	threads := cfg.MaxConcurrency
	if autoThreads {
		if queue == 1 && cores >= 8 {
			threads = cores - 2
		} else {
			threads = cores / queue
		}

		if ramGB > 0 {
			ramPerQueue := ramGB / float64(queue)
			ramCap := int(ramPerQueue / 2.0)
			if ramCap < 2 {
				ramCap = 2
			}
			if threads > ramCap {
				threads = ramCap
			}
		}

		if threads > 24 {
			threads = 24
		}
		if threads < 2 {
			threads = 2
		}
		if threads > cores {
			threads = cores
		}
	} else {
		if threads < 1 {
			threads = 1
		} else if threads > maxThreads {
			threads = maxThreads
		}
	}

	ktx2 := cfg.Ktx2Threads
	if ktx2 <= 0 {
		// Obj2Tiles 外层已按逻辑核数并发处理瓦片（Parallel.ForEach），单张纹理内层默认 1 线程避免超订
		ktx2 = 1
	} else {
		if ktx2 > 32 {
			ktx2 = 32
		}
		if ktx2 < 1 {
			ktx2 = 1
		}
	}

	var warning string
	if !autoThreads && queue*threads > cores {
		warning = fmt.Sprintf("当前手动设置 %d 并发 × %d 线程 = %d 线程，已超出本机 %d 线程上限，跑大图建议开启自动分配", queue, threads, queue*threads, cores)
	}

	ramLabel := "未知内存"
	if ramGB > 0 {
		ramLabel = fmt.Sprintf("%.1f GB 内存", ramGB)
	}
	summary := fmt.Sprintf("本机 %d 线程 / %s -> 队列 %d · 每任务 %d 线程 · KTX2 %d 线程",
		cores, ramLabel, queue, threads, ktx2)

	return ResourcePlan{
		Hardware:                hw,
		AutoQueue:               autoQueue,
		AutoThreads:             autoThreads,
		MaxAllowedQueue:         maxQueue,
		MaxAllowedThreads:       maxThreads,
		EffectiveParallelQueue:  queue,
		EffectiveMaxConcurrency: threads,
		EffectiveKtx2Threads:    ktx2,
		Warning:                 warning,
		Summary:                 summary,
	}
}
