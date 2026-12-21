// 文件说明：DirectODXBackend 直连 ODX 引擎调度器（v0.2.0 去 NodeODX 架构）。
// 核心职责：
// 1. 零 Node.js 进程、零 0.0.0.0 防火墙弹窗、零 NTFS Junction、零双账本误删；
// 2. 仅绑定 127.0.0.1:6367 UDP 回环接收 ODX 原生 PGUP/<pid>/<uuid>/<progress> 进度包（端口被占时自动回退阶段日志估算）；
// 3. 每个任务直接启动 odx/venv/Scripts/python.exe -X utf8 run.py 并绑定独立 Win32 Job Object，取消单个任务绝不误伤并发任务；
// 4. 动态读取并缓存 odx/modules/config.py 参数表，输出与旧 /options 完全兼容的结构。

package engine

import (
	"aeromesh/internal/nodeodx"
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

const odxProgressUDPAddr = "127.0.0.1:6367"

//go:embed scripts/extract_options.py
var extractODXOptionsScript string

// DirectODXBackend executes odx/run.py directly under per-task Job Object supervision.
type DirectODXBackend struct {
	mu            sync.RWMutex
	status        Status
	cfg           StartConfig
	odxDir        string
	logs          *RingLog
	onLog         LogHandler
	udpConn       *net.UDPConn
	progressCBs   map[string]func(float64)
	activeProcs   map[string]*supervisedProcess
	cachedRoot    string
	cachedOptions []nodeodx.OptionSpec
}

// NewDirectODXBackend constructs an idle DirectODXBackend.
func NewDirectODXBackend() *DirectODXBackend {
	return &DirectODXBackend{
		status: Status{
			State:   StateStopped,
			Backend: "direct-odx",
		},
		logs:        NewRingLog(800),
		progressCBs: make(map[string]func(float64)),
		activeProcs: make(map[string]*supervisedProcess),
	}
}

func (b *DirectODXBackend) Start(_ context.Context, cfg StartConfig, onLog LogHandler) error {
	b.mu.Lock()
	if b.status.State == StateRunning || b.status.State == StateStarting {
		b.mu.Unlock()
		return errors.New("引擎已在运行中")
	}
	b.logs.Clear()
	b.onLog = onLog
	b.status = Status{
		State:      StateStarting,
		Backend:    "direct-odx",
		EngineRoot: cfg.EngineRoot,
	}
	b.mu.Unlock()

	fail := func(err error) error {
		b.mu.Lock()
		b.status.State = StateError
		b.status.Error = err.Error()
		b.mu.Unlock()
		return err
	}

	odxDir, _, err := ValidatePortableEngineRoot(cfg.EngineRoot)
	if err != nil {
		return fail(err)
	}
	if err := RelocateODXVenv(odxDir); err != nil {
		return fail(fmt.Errorf("路径重定位失败: %w", err))
	}
	if err := os.MkdirAll(filepath.Clean(cfg.DataDir), 0o755); err != nil {
		return fail(err)
	}
	if err := os.MkdirAll(filepath.Clean(cfg.TmpDir), 0o755); err != nil {
		return fail(err)
	}

	var udpConn *net.UDPConn
	udpAddr, rerr := net.ResolveUDPAddr("udp4", odxProgressUDPAddr)
	if rerr == nil {
		if c, lerr := net.ListenUDP("udp4", udpAddr); lerr == nil {
			udpConn = c
		}
	}

	b.mu.Lock()
	b.cfg = cfg
	b.odxDir = odxDir
	b.udpConn = udpConn
	b.status = Status{
		State:      StateRunning,
		Backend:    "direct-odx",
		EngineRoot: cfg.EngineRoot,
	}
	b.mu.Unlock()

	if udpConn != nil {
		go b.udpLoop(udpConn)
		b.emitLog("[AeroMesh] Direct ODX 引擎已就绪（本地 127.0.0.1:6367 进度通道，零防火墙弹窗）")
	} else {
		b.emitLog("[AeroMesh] Direct ODX 引擎已就绪（UDP 6367 已被占用，自动使用日志阶段估算进度）")
	}
	return nil
}

func (b *DirectODXBackend) Stop() error {
	b.mu.Lock()
	udpConn := b.udpConn
	b.udpConn = nil
	procs := make([]*supervisedProcess, 0, len(b.activeProcs))
	for k, p := range b.activeProcs {
		procs = append(procs, p)
		delete(b.activeProcs, k)
	}
	b.progressCBs = make(map[string]func(float64))
	b.status.State = StateStopped
	b.status.PID = 0
	b.status.Port = 0
	b.status.Error = ""
	b.mu.Unlock()

	if udpConn != nil {
		_ = udpConn.Close()
	}
	for _, p := range procs {
		_ = p.Stop()
	}
	b.emitLog("[AeroMesh] Direct ODX 引擎已停止")
	return nil
}

func (b *DirectODXBackend) Status() Status {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status
}

func (b *DirectODXBackend) Endpoint() (baseURL, token string, ok bool) {
	// Direct ODX does not expose an HTTP endpoint; callers use RunTask/QueryOptions directly.
	return "", "", false
}

func (b *DirectODXBackend) Logs() []string {
	return b.logs.Snapshot()
}

// IsRunning reports whether DirectODXBackend is active and ready to execute tasks.
func (b *DirectODXBackend) IsRunning() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.status.State == StateRunning && b.odxDir != ""
}

// UpdateRuntimeLimits updates default WorkDir/DataDir/TmpDir/Ktx2Threads without restarting.
func (b *DirectODXBackend) UpdateRuntimeLimits(ktx2Threads int) {
	b.mu.Lock()
	b.cfg.Ktx2Threads = ktx2Threads
	b.mu.Unlock()
}

// QueryOptions extracts and caches live option specs from odx/modules/config.py.
func (b *DirectODXBackend) QueryOptions(ctx context.Context) ([]nodeodx.OptionSpec, error) {
	b.mu.RLock()
	odxDir := b.odxDir
	root := b.cfg.EngineRoot
	workDir := b.cfg.WorkDir
	ktx2 := b.cfg.Ktx2Threads
	if b.cachedRoot == root && len(b.cachedOptions) > 0 {
		out := make([]nodeodx.OptionSpec, len(b.cachedOptions))
		copy(out, b.cachedOptions)
		b.mu.RUnlock()
		return out, nil
	}
	b.mu.RUnlock()

	if odxDir == "" {
		return nil, errors.New("引擎未启动")
	}

	pyExe := ResolveODXPython(odxDir)
	env, err := BuildODXEnv(odxDir, workDir, ktx2)
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, pyExe, "-X", "utf8", "-c", extractODXOptionsScript, odxDir)
	cmd.Env = env
	if runtime.GOOS == "windows" {
		hideCmdWindow(cmd)
	}
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("读取 ODX 参数定义失败: %w", err)
	}

	var specs []nodeodx.OptionSpec
	if err := json.Unmarshal(out, &specs); err != nil {
		return nil, fmt.Errorf("解析 ODX 参数定义失败: %w", err)
	}

	b.mu.Lock()
	b.cachedRoot = root
	b.cachedOptions = specs
	b.mu.Unlock()
	return specs, nil
}

// RunTask executes odx/run.py directly for taskUUID inside dataDir with isolated Job Object supervision.
func (b *DirectODXBackend) RunTask(
	ctx context.Context,
	taskUUID string,
	dataDir string,
	options []nodeodx.TaskOption,
	ktx2Threads int,
	onLog func(line string),
	onProgress func(pct float64),
) error {
	b.mu.RLock()
	odxDir := b.odxDir
	workDir := b.cfg.WorkDir
	running := b.status.State == StateRunning
	if ktx2Threads <= 0 {
		ktx2Threads = b.cfg.Ktx2Threads
	}
	b.mu.RUnlock()

	if !running || odxDir == "" {
		return errors.New("ODX 引擎未就绪，请先启动引擎")
	}

	env, err := BuildODXEnv(odxDir, workDir, ktx2Threads)
	if err != nil {
		return fmt.Errorf("构造 ODX 运行环境失败: %w", err)
	}

	pyExe := ResolveODXPython(odxDir)
	runPy := filepath.Join(odxDir, "run.py")
	args := []string{"-X", "utf8", runPy}
	args = append(args, BuildODXCLIArgs(options)...)
	args = append(args, "--project-path", filepath.Clean(dataDir), taskUUID)

	cmd := exec.CommandContext(ctx, pyExe, args...)
	cmd.Dir = odxDir
	cmd.Env = env

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if onProgress != nil {
		// ODX's ODMMergeStage declares progress=100.0 even though odm_postprocess
		// (Obj2Tiles + entwine) still runs afterwards. Hold reported progress at 99%
		// until RunTask exits cleanly and explicitly reports 100%.
		cappedProgress := func(pct float64) {
			if pct > 99 {
				pct = 99
			}
			onProgress(pct)
		}
		b.mu.Lock()
		b.progressCBs[taskUUID] = cappedProgress
		b.mu.Unlock()
		defer func() {
			b.mu.Lock()
			delete(b.progressCBs, taskUUID)
			b.mu.Unlock()
		}()
	}

	sup, err := startSupervised(cmd)
	if err != nil {
		return fmt.Errorf("启动 ODX 进程失败: %w", err)
	}

	b.mu.Lock()
	b.activeProcs[taskUUID] = sup
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.activeProcs, taskUUID)
		b.mu.Unlock()
	}()

	stopDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = sup.Stop()
		case <-stopDone:
		}
	}()
	defer close(stopDone)

	var lastStagePct float64
	var pctMu sync.Mutex
	emitLine := func(line string) {
		if onLog != nil {
			onLog(line)
		}
		if onProgress != nil {
			if p := estimateStageProgress(line); p > 0 {
				pctMu.Lock()
				if p > lastStagePct {
					lastStagePct = p
					onProgress(p)
				}
				pctMu.Unlock()
			}
		}
	}

	var wg sync.WaitGroup
	stream := func(r io.Reader) {
		defer wg.Done()
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if strings.TrimSpace(line) != "" {
				emitLine(line)
			}
		}
	}
	wg.Add(2)
	go stream(stdoutPipe)
	go stream(stderrPipe)
	wg.Wait()

	waitErr := cmd.Wait()
	_ = sup.Stop()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if waitErr != nil {
		return fmt.Errorf("ODX 重建异常退出: %w", waitErr)
	}
	if onProgress != nil {
		onProgress(100)
	}
	return nil
}

// ResolveODXPython returns the portable venv Python executable path for odxDir.
func ResolveODXPython(odxDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(filepath.Clean(odxDir), "venv", "Scripts", "python.exe")
	}
	return filepath.Join(filepath.Clean(odxDir), "venv", "bin", "python3")
}

// BuildODXCLIArgs converts typed TaskOption values into odx/run.py CLI flags.
func BuildODXCLIArgs(options []nodeodx.TaskOption) []string {
	args := make([]string, 0, len(options)*2)
	for _, opt := range options {
		name := strings.TrimSpace(opt.Name)
		if name == "" {
			continue
		}
		flag := "--" + name
		switch v := opt.Value.(type) {
		case bool:
			if v {
				args = append(args, flag)
			}
		case nil:
			continue
		case string:
			trimmed := strings.TrimSpace(v)
			if trimmed == "" {
				continue
			}
			args = append(args, flag, trimmed)
		case float64:
			args = append(args, flag, strconv.FormatFloat(v, 'f', -1, 64))
		case float32:
			args = append(args, flag, strconv.FormatFloat(float64(v), 'f', -1, 32))
		case int:
			args = append(args, flag, strconv.Itoa(v))
		case int64:
			args = append(args, flag, strconv.FormatInt(v, 10))
		default:
			args = append(args, flag, fmt.Sprint(v))
		}
	}
	return args
}

func (b *DirectODXBackend) udpLoop(conn *net.UDPConn) {
	buf := make([]byte, 2048)
	for {
		n, _, err := conn.ReadFromUDP(buf)
		if err != nil {
			return
		}
		msg := strings.TrimSpace(string(buf[:n]))
		// Format from odx/modules/progress.py: PGUP/<pid>/<project_name>/<float_progress>
		if !strings.HasPrefix(msg, "PGUP/") {
			continue
		}
		parts := strings.Split(msg, "/")
		if len(parts) < 4 {
			continue
		}
		uuid := parts[2]
		pct, perr := strconv.ParseFloat(parts[3], 64)
		if perr != nil {
			continue
		}
		if pct < 0 {
			pct = 0
		} else if pct > 100 {
			pct = 100
		}
		b.mu.RLock()
		cb := b.progressCBs[uuid]
		b.mu.RUnlock()
		if cb != nil {
			cb(pct)
		}
	}
}

func (b *DirectODXBackend) emitLog(line string) {
	b.logs.Append(line)
	b.mu.RLock()
	fn := b.onLog
	b.mu.RUnlock()
	if fn != nil {
		fn(line)
	}
}

func estimateStageProgress(line string) float64 {
	lower := strings.ToLower(line)
	switch {
	case strings.Contains(lower, "running dataset stage"):
		return 3
	case strings.Contains(lower, "running split stage"):
		return 6
	case strings.Contains(lower, "running opensfm stage"):
		return 15
	case strings.Contains(lower, "running openmvs stage"):
		return 35
	case strings.Contains(lower, "running odm_filterpoints"):
		return 50
	case strings.Contains(lower, "running odm_meshing"):
		return 60
	case strings.Contains(lower, "running mvs_texturing"):
		return 72
	case strings.Contains(lower, "running odm_georeferencing"):
		return 82
	case strings.Contains(lower, "running odm_dem"):
		return 88
	case strings.Contains(lower, "running odm_orthophoto"):
		return 93
	case strings.Contains(lower, "running odm_report"):
		return 96
	case strings.Contains(lower, "running odm_postprocess"):
		return 98
	default:
		return 0
	}
}
