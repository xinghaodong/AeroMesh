package terrain

import (
	"aeromesh/internal/engine"
	"bufio"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

//go:embed scripts/terrain_tile.py
var embeddedScript []byte

// DemKind identifies the elevation raster type processed into Quantized-Mesh tiles.
type DemKind string

const (
	KindDTM DemKind = "dtm"
	KindDSM DemKind = "dsm"
)

// ExtentMeta describes a generated Quantized-Mesh terrain tile pyramid (extent.json).
type ExtentMeta struct {
	Kind        DemKind    `json:"kind"`
	Bounds      [4]float64 `json:"bounds"`
	RawBounds   [4]float64 `json:"rawBounds"`
	MinZoom     int        `json:"minZoom"`
	MaxZoom     int        `json:"maxZoom"`
	SnapZoom    int        `json:"snapZoom"`
	TileCount   int        `json:"tileCount"`
	MeanHeight  float64    `json:"meanHeight"`
	MinHeight   float64    `json:"minHeight"`
	MaxHeight   float64    `json:"maxHeight"`
	GeneratedAt string     `json:"generatedAt"`
}

// EnvStatus describes whether the portable engine Python environment supports terrain tiling.
type EnvStatus struct {
	Ready      bool   `json:"ready"`
	PythonPath string `json:"pythonPath,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// GenerateOptions controls Quantized-Mesh terrain tiling for a reconstruction task.
type GenerateOptions struct {
	WorkDir  string
	MaxZoom  int
	MaxError float64
	Workers  int
	Force    bool
	Log      func(line string)
}

// GenerateResult holds generated or cached extent metadata for DTM and DSM terrain pyramids.
type GenerateResult struct {
	DTM *ExtentMeta `json:"dtm,omitempty"`
	DSM *ExtentMeta `json:"dsm,omitempty"`
}

// ResolvePythonPath returns the portable engine venv Python executable path.
func ResolvePythonPath(engineRoot string) string {
	clean := strings.TrimSpace(engineRoot)
	if clean == "" {
		return ""
	}
	return filepath.Join(filepath.Clean(clean), "odx", "venv", "Scripts", "python.exe")
}

// CheckEnv verifies that the engine Python runtime and required terrain packages are available.
func CheckEnv(ctx context.Context, engineRoot string) EnvStatus {
	pyPath := ResolvePythonPath(engineRoot)
	if pyPath == "" {
		return EnvStatus{Ready: false, Reason: "未检测到便携引擎目录"}
	}
	if !isFile(pyPath) {
		return EnvStatus{Ready: false, PythonPath: pyPath, Reason: fmt.Sprintf("未找到引擎 Python 运行时: %s", pyPath)}
	}
	cmd := exec.CommandContext(ctx, pyPath, "-c", "import numpy, rasterio, pymartini, quantized_mesh_encoder")
	hideSubprocess(cmd)
	odxDir := filepath.Join(filepath.Clean(engineRoot), "odx")
	if env, err := engine.BuildCleanEnv(odxDir, os.TempDir(), 0); err == nil {
		cmd.Env = append(env, "PYTHONUTF8=1")
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		return EnvStatus{
			Ready:      false,
			PythonPath: pyPath,
			Reason:     fmt.Sprintf("引擎环境缺少地形切片依赖（pymartini / quantized-mesh-encoder）: %s", detail),
		}
	}
	return EnvStatus{Ready: true, PythonPath: pyPath}
}

// LoadExtent reads and validates extent.json from a generated terrain tile directory.
func LoadExtent(dir string) (*ExtentMeta, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "extent.json"))
	if err != nil {
		return nil, err
	}
	var meta ExtentMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return nil, err
	}
	return &meta, nil
}

// GenerateForTask builds Quantized-Mesh 1.0 terrain tiles for available DTM/DSM rasters inside taskDir.
func GenerateForTask(ctx context.Context, engineRoot, taskDir string, opts GenerateOptions) (GenerateResult, error) {
	var res GenerateResult
	cleanTask := filepath.Clean(strings.TrimSpace(taskDir))
	if cleanTask == "" || cleanTask == "." {
		return res, errors.New("任务目录为空")
	}

	maxZoom := opts.MaxZoom
	if maxZoom < 0 {
		maxZoom = 0
	}
	maxError := opts.MaxError
	if maxError <= 0 {
		maxError = 0.2
	}

	emit := func(line string) {
		if opts.Log != nil && strings.TrimSpace(line) != "" {
			opts.Log(line)
		}
	}

	var scriptPath string
	var cleanupScript func()
	envChecked := false
	pyPath := ResolvePythonPath(engineRoot)
	odxDir := filepath.Join(filepath.Clean(engineRoot), "odx")

	defer func() {
		if cleanupScript != nil {
			cleanupScript()
		}
	}()

	kinds := []DemKind{KindDTM, KindDSM}
	var processed int
	for _, kind := range kinds {
		srcTif := filepath.Join(cleanTask, "odm_dem", string(kind)+".tif")
		if !isFile(srcTif) {
			continue
		}
		processed++

		targetDir := filepath.Join(cleanTask, "terrain_tiles", string(kind))
		layerPath := filepath.Join(targetDir, "layer.json")
		if !opts.Force && isFile(layerPath) {
			if meta, err := LoadExtent(targetDir); err == nil {
				assignResult(&res, kind, meta)
				emit(fmt.Sprintf("[terrain] [%s] 已存在地形瓦片，跳过重切", strings.ToUpper(string(kind))))
				continue
			}
		}

		if !envChecked {
			status := CheckEnv(ctx, engineRoot)
			if !status.Ready {
				return res, errors.New(status.Reason)
			}
			tmpScript, err := os.CreateTemp("", "aeromesh-terrain-tile-*.py")
			if err != nil {
				return res, fmt.Errorf("创建临时切片脚本失败: %w", err)
			}
			if _, err := tmpScript.Write(embeddedScript); err != nil {
				_ = tmpScript.Close()
				_ = os.Remove(tmpScript.Name())
				return res, fmt.Errorf("写入临时切片脚本失败: %w", err)
			}
			_ = tmpScript.Close()
			scriptPath = tmpScript.Name()
			cleanupScript = func() { _ = os.Remove(scriptPath) }
			envChecked = true
		}

		args := []string{
			scriptPath,
			"--input", srcTif,
			"--output", targetDir,
			"--kind", string(kind),
			"--max-zoom", strconv.Itoa(maxZoom),
			"--max-error", strconv.FormatFloat(maxError, 'f', -1, 64),
		}
		if opts.Workers > 0 {
			args = append(args, "--workers", strconv.Itoa(opts.Workers))
		}
	// 已知限制（2B1 暂缓，见 docs/security-hardening.md）：Windows 下 CommandContext 仅终止直接子进程，
	// 其派生的孙进程可能残留并继续占用 CPU / 写入临时目录，后续统一迁移到 internal/proc 进程树托管。
		cmd := exec.CommandContext(ctx, pyPath, args...)
		hideSubprocess(cmd)

		workDir := opts.WorkDir
		if strings.TrimSpace(workDir) == "" {
			workDir = os.TempDir()
		}
		if env, err := engine.BuildCleanEnv(odxDir, workDir, 0); err == nil {
			cmd.Env = append(env, "PYTHONUTF8=1")
		} else {
			cmd.Env = append(os.Environ(), "PYTHONUTF8=1")
		}

		stdout, err := cmd.StdoutPipe()
		if err != nil {
			return res, err
		}
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return res, err
		}

		if err := cmd.Start(); err != nil {
			return res, fmt.Errorf("启动地形切片失败: %w", err)
		}

		var wg sync.WaitGroup
		var errMu sync.Mutex
		var lastErrLine string

		stream := func(r io.Reader, isErr bool) {
			defer wg.Done()
			sc := bufio.NewScanner(r)
			sc.Buffer(make([]byte, 0, 16*1024), 512*1024)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				if isErr {
					errMu.Lock()
					lastErrLine = line
					errMu.Unlock()
				}
				emit(line)
			}
		}

		wg.Add(2)
		go stream(stdout, false)
		go stream(stderr, true)
		wg.Wait()

		if err := cmd.Wait(); err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			errMu.Lock()
			msg := lastErrLine
			errMu.Unlock()
			if msg == "" {
				msg = err.Error()
			}
			return res, fmt.Errorf("[%s] 地形切片失败: %s", strings.ToUpper(string(kind)), msg)
		}

		meta, err := LoadExtent(targetDir)
		if err != nil {
			return res, fmt.Errorf("[%s] 地形切片完成但读取 extent.json 失败: %w", strings.ToUpper(string(kind)), err)
		}
		assignResult(&res, kind, meta)
	}

	if processed == 0 {
		return res, errors.New("当前任务未包含 odm_dem/dtm.tif 或 odm_dem/dsm.tif")
	}
	return res, nil
}

func assignResult(res *GenerateResult, kind DemKind, meta *ExtentMeta) {
	if kind == KindDTM {
		res.DTM = meta
	} else {
		res.DSM = meta
	}
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}
