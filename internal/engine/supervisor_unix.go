//go:build !windows

// 文件说明：Linux/Unix 进程组托管与符号链接映射（条件编译文件）。
// 核心职责：利用 Setpgid 与 Pdeathsig 防止子进程逃逸成为孤儿进程，并在 Stop 时发送 SIGTERM/SIGKILL 清理整个进程组。

package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

type supervisedProcess struct {
	cmd *exec.Cmd
	pid int
}

func startSupervised(cmd *exec.Cmd) (*supervisedProcess, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL

	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &supervisedProcess{
		cmd: cmd,
		pid: cmd.Process.Pid,
	}, nil
}

func (s *supervisedProcess) Stop() error {
	if s == nil || s.pid <= 0 {
		return nil
	}
	_ = syscall.Kill(-s.pid, syscall.SIGKILL)
	return nil
}

func hideCmdWindow(_ *exec.Cmd) {}

// BindWorkspaceJunctions links nodeodx/data and nodeodx/tmp to WorkDir via symlinks on Unix.
func BindWorkspaceJunctions(nodeodxDir, dataDir, tmpDir string) error {
	pairs := []struct {
		link   string
		target string
	}{
		{link: filepath.Join(nodeodxDir, "data"), target: filepath.Clean(dataDir)},
		{link: filepath.Join(nodeodxDir, "tmp"), target: filepath.Clean(tmpDir)},
	}
	for _, pair := range pairs {
		if err := os.MkdirAll(pair.target, 0o755); err != nil {
			return err
		}
		if _, err := os.Lstat(pair.link); err == nil {
			if cur, rerr := os.Readlink(pair.link); rerr == nil && cur == pair.target {
				continue
			}
			_ = os.RemoveAll(pair.link)
		}
		if err := os.Symlink(pair.target, pair.link); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", pair.link, pair.target, err)
		}
	}
	return nil
}

// DetachWorkspaceJunctions removes symlinks under nodeodxDir without touching target data directories.
func DetachWorkspaceJunctions(nodeodxDir string) {
	for _, sub := range []string{"data", "tmp"} {
		link := filepath.Join(nodeodxDir, sub)
		fi, err := os.Lstat(link)
		if err != nil {
			continue
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			_ = os.Remove(link)
		}
	}
}
