// 文件说明：建模引擎后端抽象接口（Backend interface）与线程安全的环形日志缓冲区（RingLog）。
// 核心职责：
// 1. 通过 Backend 接口解耦“本地便携引擎”与未来的“Docker/远程引擎”；
// 2. 用 sync.RWMutex 实现高并发安全的内存环形日志队列，供前端控制台实时读取。

package engine

import (
	"context"
	"sync"
)

// State represents the runtime lifecycle of a managed engine backend.
type State string

const (
	StateStopped  State = "stopped"
	StateStarting State = "starting"
	StateRunning  State = "running"
	StateError    State = "error"
)

// Status describes the current observable engine state for UI and API callers.
type Status struct {
	State      State  `json:"state"`
	Backend    string `json:"backend"`
	Port       int    `json:"port"`
	PID        int    `json:"pid"`
	EngineRoot string `json:"engineRoot"`
	Error      string `json:"error,omitempty"`
}

// StartConfig specifies validated directories and tuning flags for starting an engine backend.
type StartConfig struct {
	EngineRoot     string
	DataDir        string
	TmpDir         string
	WorkDir        string
	MaxConcurrency int
	Ktx2Threads    int
	ParallelQueue  int
}

// LogHandler receives live log lines emitted by the engine process.
type LogHandler func(line string)

// Backend abstracts local portable Windows engines and Linux Docker engines behind one contract.
type Backend interface {
	Start(ctx context.Context, cfg StartConfig, onLog LogHandler) error
	Stop() error
	Status() Status
	Endpoint() (baseURL, token string, ok bool)
	Logs() []string
}

// RingLog stores a bounded recent history of engine stdout/stderr lines.
type RingLog struct {
	mu    sync.Mutex
	cap   int
	lines []string
}

// NewRingLog creates a RingLog keeping at most maxLines lines.
func NewRingLog(maxLines int) *RingLog {
	if maxLines <= 0 {
		maxLines = 500
	}
	return &RingLog{cap: maxLines}
}

// Append adds a line and trims the oldest line when capacity is exceeded.
func (r *RingLog) Append(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.lines) >= r.cap {
		copy(r.lines, r.lines[1:])
		r.lines[len(r.lines)-1] = line
		return
	}
	r.lines = append(r.lines, line)
}

// Snapshot returns a copy of buffered log lines.
func (r *RingLog) Snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.lines))
	copy(out, r.lines)
	return out
}

// Clear resets all buffered log lines.
func (r *RingLog) Clear() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = nil
}
