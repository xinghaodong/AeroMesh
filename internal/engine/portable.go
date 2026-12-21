// 文件说明：PortableBackend 本地便携式引擎生命周期管理器（实现 engine.Backend 接口）。
// 核心职责：
// 1. 动态挑选 127.0.0.1 空闲端口、生成随机 SimpleToken；
// 2. 注入干净环境变量与 NTFS Junction 目录映射后，拉起 nodeodx.exe 并通过 HTTP 轮询 /info 确认就绪；
// 3. 启动独立 goroutine 异步流式捕获 stdout/stderr 日志，并在 Stop 时安全清理进程树。

package engine

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// PortableBackend supervises a local portable NodeODX + ODX process tree.
type PortableBackend struct {
	mu       sync.RWMutex
	status   Status
	token    string
	sup      *supervisedProcess
	logs     *RingLog
	cancelFn context.CancelFunc
}

// NewPortableBackend constructs an idle PortableBackend.
func NewPortableBackend() *PortableBackend {
	return &PortableBackend{
		status: Status{
			State:   StateStopped,
			Backend: "portable-nodeodx",
		},
		logs: NewRingLog(800),
	}
}

func (b *PortableBackend) Start(ctx context.Context, cfg StartConfig, onLog LogHandler) error {
	b.mu.Lock()
	if b.status.State == StateStarting || b.status.State == StateRunning {
		b.mu.Unlock()
		return errors.New("引擎已在运行中")
	}
	b.logs.Clear()
	b.status = Status{
		State:      StateStarting,
		Backend:    "portable-nodeodx",
		EngineRoot: cfg.EngineRoot,
	}
	b.mu.Unlock()

	fail := func(err error) error {
		b.mu.Lock()
		b.status.State = StateError
		b.status.Error = err.Error()
		b.status.PID = 0
		b.status.Port = 0
		b.mu.Unlock()
		return err
	}

	odxDir, nodeodxDir, err := ValidatePortableEngineRoot(cfg.EngineRoot)
	if err != nil {
		return fail(err)
	}
	if err := RelocateODXVenv(odxDir); err != nil {
		return fail(fmt.Errorf("路径重定位失败: %w", err))
	}
	if err := BindWorkspaceJunctions(nodeodxDir, cfg.DataDir, cfg.TmpDir); err != nil {
		return fail(err)
	}
	// Protect existing output folders from NodeODX startup orphan-directory removal after ungraceful exits.
	if err := SyncNodeODXTasksDump(cfg.DataDir); err != nil {
		return fail(fmt.Errorf("同步任务保护清单失败: %w", err))
	}
	env, err := BuildCleanEnv(odxDir, cfg.WorkDir, cfg.Ktx2Threads)
	if err != nil {
		return fail(fmt.Errorf("构造纯净环境变量失败: %w", err))
	}

	port, err := pickFreeLoopbackPort()
	if err != nil {
		return fail(fmt.Errorf("探测空闲端口失败: %w", err))
	}
	token, err := randomTokenHex(16)
	if err != nil {
		return fail(fmt.Errorf("生成引擎 Token 失败: %w", err))
	}

	exePath := filepath.Join(nodeodxDir, "nodeodx.exe")
	if runtime.GOOS != "windows" {
		exePath = filepath.Join(nodeodxDir, "nodeodx")
	}
	parallelQueue := cfg.ParallelQueue
	if parallelQueue <= 0 {
		parallelQueue = 1
	}
	args := []string{
		"--odx_path", odxDir,
		"-p", strconv.Itoa(port),
		"--token", token,
		"-q", strconv.Itoa(parallelQueue),
		"--cleanup_tasks_after", DisableCleanupMinutes,
		"--cleanup_uploads_after", DisableCleanupMinutes,
		"--log_level", "info",
	}
	if cfg.MaxConcurrency > 0 {
		args = append(args, "--max_concurrency", strconv.Itoa(cfg.MaxConcurrency))
	}

	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, exePath, args...)
	cmd.Dir = nodeodxDir
	cmd.Env = env

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return fail(err)
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		cancel()
		return fail(err)
	}

	sup, err := startSupervised(cmd)
	if err != nil {
		cancel()
		return fail(fmt.Errorf("启动 NodeODX 进程失败: %w", err))
	}

	b.mu.Lock()
	b.sup = sup
	b.token = token
	b.cancelFn = cancel
	b.status.Port = port
	b.status.PID = sup.pid
	b.mu.Unlock()

	emitLog := func(line string) {
		b.logs.Append(line)
		if onLog != nil {
			onLog(line)
		}
	}

	pipeDone := make(chan struct{}, 2)
	readPipe := func(prefix string, r io.Reader) {
		defer func() { pipeDone <- struct{}{} }()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			emitLog(prefix + scanner.Text())
		}
	}
	go readPipe("", stdoutPipe)
	go readPipe("[ERR] ", stderrPipe)

	waitCh := make(chan error, 1)
	go func() {
		<-pipeDone
		<-pipeDone
		waitErr := cmd.Wait()
		waitCh <- waitErr

		b.mu.Lock()
		if b.status.State != StateStopped {
			if waitErr != nil {
				b.status.State = StateError
				b.status.Error = fmt.Sprintf("引擎意外退出: %v", waitErr)
			} else {
				b.status.State = StateStopped
			}
			b.status.PID = 0
			b.status.Port = 0
		}
		b.mu.Unlock()
	}()

	readyURL := fmt.Sprintf("http://127.0.0.1:%d/options?token=%s", port, token)
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			_ = b.Stop()
			return fail(ctx.Err())
		case werr := <-waitCh:
			_ = b.Stop()
			return fail(fmt.Errorf("NodeODX 未就绪即退出: %v", werr))
		case <-deadline.C:
			_ = b.Stop()
			return fail(errors.New("等待 NodeODX /options 就绪超时 (30s)"))
		case <-ticker.C:
			resp, rerr := client.Get(readyURL)
			if rerr == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					b.mu.Lock()
					b.status.State = StateRunning
					b.status.Error = ""
					b.mu.Unlock()
					emitLog(fmt.Sprintf("[AeroMesh] NodeODX 已就绪 (127.0.0.1:%d, PID=%d)", port, sup.pid))
					return nil
				}
			}
		}
	}
}

func (b *PortableBackend) Stop() error {
	b.mu.Lock()
	b.status.State = StateStopped
	b.status.Error = ""
	sup := b.sup
	cancel := b.cancelFn
	b.sup = nil
	b.cancelFn = nil
	b.status.PID = 0
	b.status.Port = 0
	b.token = ""
	b.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if sup != nil {
		return sup.Stop()
	}
	return nil
}

func (b *PortableBackend) Status() Status {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status
}

func (b *PortableBackend) Endpoint() (string, string, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.status.State != StateRunning || b.status.Port <= 0 {
		return "", "", false
	}
	return fmt.Sprintf("http://127.0.0.1:%d", b.status.Port), b.token, true
}

func (b *PortableBackend) Logs() []string {
	return b.logs.Snapshot()
}

func pickFreeLoopbackPort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		return 0, errors.New("unexpected listener address type")
	}
	return addr.Port, nil
}

func randomTokenHex(nBytes int) (string, error) {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
