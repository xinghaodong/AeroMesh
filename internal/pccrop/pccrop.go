// 文件说明：基于源点云（odm_georeferenced_model.laz）的 PDAL 精确裁剪与 Entwine 重切封装。
// 核心职责：
// 1. 探测源 LAZ 文件及引擎内置 Python / pdal.exe / entwine.exe；
// 2. 通过 //go:embed 内嵌 crop_pc.py，零外部文件依赖；
// 3. 复用 engine.BuildODXEnv 构建隔离运行环境，支持 context 取消与流式日志输出。

package pccrop

import (
	"aeromesh/internal/engine"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

//go:embed crop_pc.py
var cropPCScript []byte

// EngineTools 描述引擎内探测到的点云裁剪与切片工具路径。
type EngineTools struct {
	ODXDir     string
	PythonExe  string
	PDALExe    string
	EntwineExe string
}

// CropOptions 描述单次点云真裁剪与重切参数。
type CropOptions struct {
	TaskDir    string
	ClipJSON   string
	StageDir   string
	WorkDir    string
	EnginesDir string
	Threads    int
	BuildEPT   bool
	BuildTiles bool
	OnLog      func(string)
}

// FindSourceLAZ 返回任务目录中的源点云 LAZ 路径（若不存在返回空串）。
func FindSourceLAZ(taskDir string) string {
	p := filepath.Join(taskDir, "odm_georeferencing", "odm_georeferenced_model.laz")
	if isRegularFile(p) {
		return p
	}
	return ""
}

// FindEngineTools 在 EnginesDir 下探测可用的 Python、pdal 与 entwine 可执行文件。
func FindEngineTools(enginesDir string) EngineTools {
	if strings.TrimSpace(enginesDir) == "" {
		return EngineTools{}
	}
	entries, err := os.ReadDir(enginesDir)
	if err != nil {
		return EngineTools{}
	}
	pyName, pdalName, entName := "python", "pdal", "entwine"
	pySub := filepath.Join("venv", "bin", pyName)
	if runtime.GOOS == "windows" {
		pyName, pdalName, entName = "python.exe", "pdal.exe", "entwine.exe"
		pySub = filepath.Join("venv", "Scripts", pyName)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		odxDir := filepath.Join(enginesDir, ent.Name(), "odx")
		sbBin := filepath.Join(odxDir, "SuperBuild", "install", "bin")
		pyPath := filepath.Join(odxDir, pySub)
		pdalPath := filepath.Join(sbBin, pdalName)
		entPath := filepath.Join(sbBin, entName)
		if isRegularFile(pyPath) && isRegularFile(pdalPath) && isRegularFile(entPath) {
			return EngineTools{
				ODXDir:     odxDir,
				PythonExe:  pyPath,
				PDALExe:    pdalPath,
				EntwineExe: entPath,
			}
		}
	}
	return EngineTools{}
}

// CropAndTilePointCloud 按 clip.json 精确裁剪 LAZ 并按需重建 3D Tiles 点云与 EPT。
func CropAndTilePointCloud(ctx context.Context, opts CropOptions) error {
	if FindSourceLAZ(opts.TaskDir) == "" {
		return errors.New("未找到源点云 odm_georeferencing/odm_georeferenced_model.laz")
	}
	tools := FindEngineTools(opts.EnginesDir)
	if tools.PythonExe == "" || tools.PDALExe == "" || tools.EntwineExe == "" {
		return errors.New("未在引擎目录检测到 Python / pdal.exe / entwine.exe")
	}
	if opts.Threads <= 0 {
		n := runtime.NumCPU()
		if n < 2 {
			n = 2
		}
		if n > 12 {
			n = 12
		}
		opts.Threads = n
	}

	tmpDir := filepath.Join(opts.StageDir, ".pc_crop_tmp")
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return fmt.Errorf("创建点云裁剪临时目录失败: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	scriptPath := filepath.Join(tmpDir, "crop_pc.py")
	if err := os.WriteFile(scriptPath, cropPCScript, 0o644); err != nil {
		return fmt.Errorf("写入点云裁剪脚本失败: %w", err)
	}

	envWorkDir := opts.WorkDir
	if strings.TrimSpace(envWorkDir) == "" {
		envWorkDir = opts.StageDir
	}
	env, err := engine.BuildODXEnv(tools.ODXDir, envWorkDir, 4)
	if err != nil {
		return fmt.Errorf("构建引擎运行环境失败: %w", err)
	}

	args := []string{
		"-u",
		scriptPath,
		"--task-dir", opts.TaskDir,
		"--clip-json", opts.ClipJSON,
		"--stage-dir", opts.StageDir,
		"--work-dir", filepath.Join(tmpDir, "work"),
		"--pdal", tools.PDALExe,
		"--entwine", tools.EntwineExe,
		"--threads", strconv.Itoa(opts.Threads),
	}
	if opts.BuildEPT {
		args = append(args, "--build-ept")
	}
	if opts.BuildTiles {
		args = append(args, "--build-tiles")
	}

	// 已知限制（2B1 暂缓，见 docs/security-hardening.md）：Windows 下 CommandContext 仅终止直接子进程，
	// 其派生的孙进程可能残留并继续占用 CPU / 写入临时目录，后续统一迁移到 internal/proc 进程树托管。
	cmd := exec.CommandContext(ctx, tools.PythonExe, args...)
	cmd.Env = env
	hideSubprocessWindow(cmd)

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}

	var mu sync.Mutex
	var tail []string
	emit := func(line string) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			return
		}
		mu.Lock()
		if len(tail) < 10 {
			tail = append(tail, trimmed)
		} else {
			copy(tail, tail[1:])
			tail[len(tail)-1] = trimmed
		}
		mu.Unlock()
		if opts.OnLog != nil {
			opts.OnLog(trimmed)
		}
	}

	var wg sync.WaitGroup
	readStream := func(r io.Reader) {
		defer wg.Done()
		buf := make([]byte, 512)
		var pending strings.Builder
		for {
			n, rerr := r.Read(buf)
			if n > 0 {
				pending.Write(buf[:n])
				s := pending.String()
				for {
					idx := strings.IndexAny(s, "\r\n")
					if idx < 0 {
						break
					}
					emit(s[:idx])
					s = s[idx+1:]
				}
				pending.Reset()
				pending.WriteString(s)
			}
			if rerr != nil {
				if pending.Len() > 0 {
					emit(pending.String())
				}
				return
			}
		}
	}
	wg.Add(2)
	go readStream(stdout)
	go readStream(stderr)
	wg.Wait()

	if err := cmd.Wait(); err != nil {
		mu.Lock()
		msg := strings.Join(tail, " | ")
		mu.Unlock()
		if msg != "" {
			return fmt.Errorf("%s", msg)
		}
		return err
	}
	return nil
}

func isRegularFile(path string) bool {
	st, err := os.Stat(path)
	return err == nil && !st.IsDir()
}
