// 文件说明：面向前端控制台的高频日志降噪采样器。
// 核心职责：
// 1. 仅作用于推送至内存 RingLog 与前端 UI 的日志副本（完整原始输出仍 100% 落盘 task_output.txt）；
// 2. 识别 Obj2Tiles 等高频刷屏行（tiling/splitting JSON、逐片 glb/LOD 转换行），按间隔采样推送；
// 3. 所有 INFO/WARN/ERROR/完成/异常等关键行 100% 透传，避免几千块瓦片把 WebView2 渲染进程顶爆。

package tasks

import (
	"strings"
	"sync"
	"time"
)

type uiLogLimiter struct {
	mu          sync.Mutex
	noisyCount  int
	lastEmitAt  time.Time
	emitEveryN  int
	emitMinGap  time.Duration
}

func newUILogLimiter() *uiLogLimiter {
	return &uiLogLimiter{
		emitEveryN: 200,
		emitMinGap: 5 * time.Second,
	}
}

func isHighFrequencyLogLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return true
	}
	if strings.HasPrefix(trimmed, "{\"stage\":\"tiling\"") || strings.HasPrefix(trimmed, "{\"stage\":\"splitting\"") {
		return true
	}
	if strings.HasPrefix(trimmed, "-> Converting to glb ") ||
		strings.HasPrefix(trimmed, "-> [LOD-") ||
		strings.HasPrefix(trimmed, "--> [LOD-") ||
		strings.HasPrefix(trimmed, "?> [LOD-") ||
		strings.HasPrefix(trimmed, "Working on atlas ") {
		return true
	}
	return false
}

// Allow reports whether line should be forwarded to the UI console ring buffer.
func (l *uiLogLimiter) Allow(line string) bool {
	if !isHighFrequencyLogLine(line) {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.noisyCount++
	now := time.Now()
	if l.noisyCount == 1 ||
		now.Sub(l.lastEmitAt) >= l.emitMinGap ||
		(l.noisyCount%l.emitEveryN == 0 && now.Sub(l.lastEmitAt) >= time.Second) {
		l.lastEmitAt = now
		return true
	}
	return false
}
