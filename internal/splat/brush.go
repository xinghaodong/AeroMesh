// 文件说明：Brush 训练进程启动参数封装（隔离 autotune 缓存并启用干净进度日志）。
// 核心职责：
// 1. 强制将 cmd.Dir 指向任务工作目录/缓存目录，避免 Brush 在客户端根目录生成 target/autotune/；
// 2. 默认注入 RUST_LOG=brush_cli=info,brush_process=info,brush_dataset=info，
//    既保留 GPU 适配器识别、Refine iter 进度与完成耗时日志，又过滤 cubecl 调优噪音。

package splat

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// DefaultBrushRustLog 仅开启关键进度与适配器信息日志。
const DefaultBrushRustLog = "brush_cli=info,brush_process=info,brush_dataset=info"

// BrushOptions 描述无界面调用 brush_app.exe 的参数。
type BrushOptions struct {
	BrushExe      string
	DatasetDir    string
	ExportDir     string
	WorkDir       string // 必填或自动回退到 ExportDir；防止 target/autotune 污染程序目录
	TotalSteps    int // 映射到 Brush 1.0+ 的 --total-train-iters
	MaxSplats     int // 可选：高斯数量上限（--max-splats），0 表示使用 Brush 默认值
	ExportEvery   int
	MaxResolution int
	SHDegree      int // 0~3；会显式透传 --sh-degree（含 0，避免回落到 Brush 默认的 3）
	WithViewer    bool
	RustLog       string
}

// BuildBrushCommand 构造隔离了工作目录和日志级别的 Brush 命令对象。
func BuildBrushCommand(ctx context.Context, opts BrushOptions) (*exec.Cmd, error) {
	if opts.BrushExe == "" || opts.DatasetDir == "" || opts.ExportDir == "" {
		return nil, errors.New("BrushExe、DatasetDir 与 ExportDir 不能为空")
	}
	workDir := opts.WorkDir
	if workDir == "" {
		workDir = opts.ExportDir
	}
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.ExportDir, 0o755); err != nil {
		return nil, err
	}

	args := []string{opts.DatasetDir, "--export-path", opts.ExportDir}
	if opts.WithViewer {
		args = append(args, "--with-viewer")
	}
	if opts.TotalSteps > 0 {
		args = append(args, "--total-train-iters", strconv.Itoa(opts.TotalSteps))
	}
	if opts.MaxSplats > 0 {
		args = append(args, "--max-splats", strconv.Itoa(opts.MaxSplats))
	}
	if opts.ExportEvery > 0 {
		args = append(args, "--export-every", strconv.Itoa(opts.ExportEvery))
	}
	if opts.MaxResolution > 0 {
		args = append(args, "--max-resolution", strconv.Itoa(opts.MaxResolution))
	}
	if opts.SHDegree >= 0 && opts.SHDegree <= 3 {
		args = append(args, "--sh-degree", strconv.Itoa(opts.SHDegree))
	}

	// 已知限制（2B1 暂缓，见 docs/security-hardening.md）：Windows 下 CommandContext 仅终止直接子进程，
	// 其派生的孙进程可能残留并继续占用 CPU / 写入临时目录，后续统一迁移到 internal/proc 进程树托管。
	cmd := exec.CommandContext(ctx, opts.BrushExe, args...)
	cmd.Dir = filepath.Clean(workDir)

	rustLog := opts.RustLog
	if rustLog == "" {
		rustLog = DefaultBrushRustLog
	}
	cmd.Env = replaceEnv(os.Environ(), "RUST_LOG", rustLog)
	return cmd, nil
}

func replaceEnv(base []string, key, val string) []string {
	prefix := strings.ToUpper(key) + "="
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if strings.HasPrefix(strings.ToUpper(kv), prefix) {
			continue
		}
		out = append(out, kv)
	}
	return append(out, key+"="+val)
}
