// 文件说明：基于源网格（odm_textured_model_geo.obj）的多线框精确裁剪与 Obj2Tiles 重切封装。
// 核心职责：
// 1. 探测任务源网格路径及引擎内置 Python / Obj2Tiles.exe；
// 2. 使用 embed 内嵌 crop_obj.py，零外部文件依赖；
// 3. 复用 engine.BuildODXEnv 构建隔离运行环境，避免宿主机 Python/PROJ/GDAL 污染；
// 4. 支持 context 取消、流式日志输出与临时工作目录清理。

package meshcrop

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

//go:embed crop_obj.py
var cropObjScript []byte

// EngineTools 描述引擎内探测到的网格裁剪与重切工具路径。
type EngineTools struct {
	ODXDir       string
	PythonExe    string
	Obj2TilesExe string
}

// CropOptions 描述单次源网格真裁剪与 3D Tiles 重切参数。
type CropOptions struct {
	TaskDir     string
	ClipJSON    string
	OutDir      string // 目标 3d_tiles/model 目录
	StageDir    string // 临时工作目录父级（脚本与临时 OBJ 仅写入此目录）
	WorkDir     string // 引擎隔离运行目录（TEMP/APPDATA 等）
	EnginesDir  string
	KTX2Threads int
	OnLog       func(string)
}

// FindSourceMeshOBJ 返回任务目录中存在的源网格 OBJ 路径（优先 odm_texturing，回退 odm_25dtexturing）。
func FindSourceMeshOBJ(taskDir string) string {
	candidates := []string{
		filepath.Join(taskDir, "odm_texturing", "odm_textured_model_geo.obj"),
		filepath.Join(taskDir, "odm_25dtexturing", "odm_textured_model_geo.obj"),
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

// FindEngineTools 在 EnginesDir 下探测可用的 Python 与 Obj2Tiles 可执行文件。
func FindEngineTools(enginesDir string) EngineTools {
	if strings.TrimSpace(enginesDir) == "" {
		return EngineTools{}
	}
	entries, err := os.ReadDir(enginesDir)
	if err != nil {
		return EngineTools{}
	}
	pyName := "python"
	tilerName := "Obj2Tiles"
	pySub := filepath.Join("venv", "bin", pyName)
	if runtime.GOOS == "windows" {
		pyName = "python.exe"
		tilerName = "Obj2Tiles.exe"
		pySub = filepath.Join("venv", "Scripts", pyName)
	}
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		odxDir := filepath.Join(enginesDir, ent.Name(), "odx")
		pyPath := filepath.Join(odxDir, pySub)
		tilerPath := filepath.Join(odxDir, "SuperBuild", "install", "bin", tilerName)
		if isRegularFile(pyPath) && isRegularFile(tilerPath) {
			return EngineTools{
				ODXDir:       odxDir,
				PythonExe:    pyPath,
				Obj2TilesExe: tilerPath,
			}
		}
	}
	return EngineTools{}
}

// CropAndTileMesh 按 clip.json 精确裁剪源网格并调用 Obj2Tiles 生成新的 3D Tiles。
func CropAndTileMesh(ctx context.Context, opts CropOptions) error {
	if FindSourceMeshOBJ(opts.TaskDir) == "" {
		return errors.New("未找到源网格 odm_textured_model_geo.obj")
	}
	tools := FindEngineTools(opts.EnginesDir)
	if tools.PythonExe == "" || tools.Obj2TilesExe == "" {
		return errors.New("未在引擎目录检测到 Python 或 Obj2Tiles.exe")
	}
	if opts.KTX2Threads <= 0 {
		n := runtime.NumCPU()
		if n < 2 {
			n = 2
		}
		if n > 12 {
			n = 12
		}
		opts.KTX2Threads = n
	}

	tmpDir := filepath.Join(opts.StageDir, ".mesh_crop_tmp")
	_ = os.RemoveAll(tmpDir)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return fmt.Errorf("创建网格裁剪临时目录失败: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	scriptPath := filepath.Join(tmpDir, "crop_obj.py")
	if err := os.WriteFile(scriptPath, cropObjScript, 0o644); err != nil {
		return fmt.Errorf("写入裁剪脚本失败: %w", err)
	}

	envWorkDir := opts.WorkDir
	if strings.TrimSpace(envWorkDir) == "" {
		envWorkDir = opts.StageDir
	}
	env, err := engine.BuildODXEnv(tools.ODXDir, envWorkDir, opts.KTX2Threads)
	if err != nil {
		return fmt.Errorf("构建引擎运行环境失败: %w", err)
	}

	args := []string{
		"-u",
		scriptPath,
		"--task-dir", opts.TaskDir,
		"--clip-json", opts.ClipJSON,
		"--out-dir", opts.OutDir,
		"--work-dir", filepath.Join(tmpDir, "obj_work"),
		"--obj2tiles", tools.Obj2TilesExe,
		"--ktx2-threads", strconv.Itoa(opts.KTX2Threads),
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
