//go:build windows

// 文件说明：Windows 进程树托管与 WorkDir Junction 映射（条件编译文件）。
// 核心职责：
// 1. 使用 Win32 Job Object（JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE）绑定 NodeODX 进程树，确保主程序异常退出或停止引擎时不会残留孤儿 Python/PoissonRecon 进程；
// 2. 调用 mklink /J 把 nodeodx/data、tmp 映射（Junction）到用户的 WorkDir，实现程序盘与大数据目录物理分离。

package engine

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

type supervisedProcess struct {
	cmd *exec.Cmd
	job windows.Handle
	pid int
}

func startSupervised(cmd *exec.Cmd) (*supervisedProcess, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags |= windows.CREATE_NEW_PROCESS_GROUP

	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create win32 job object: %w", err)
	}

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	); err != nil {
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("configure win32 job object: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}

	procHandle, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		_ = cmd.Process.Kill()
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("open child process for job assignment: %w", err)
	}
	assignErr := windows.AssignProcessToJobObject(job, procHandle)
	_ = windows.CloseHandle(procHandle)
	if assignErr != nil {
		_ = cmd.Process.Kill()
		_ = windows.CloseHandle(job)
		return nil, fmt.Errorf("assign child process to job object: %w", assignErr)
	}

	return &supervisedProcess{
		cmd: cmd,
		job: job,
		pid: cmd.Process.Pid,
	}, nil
}

func (s *supervisedProcess) Stop() error {
	if s == nil {
		return nil
	}
	if s.pid > 0 {
		// Kill entire process tree quickly in addition to closing the Job Object handle.
		killCmd := exec.Command("taskkill", "/PID", strconv.Itoa(s.pid), "/T", "/F")
		killCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		_ = killCmd.Run()
	}
	if s.job != 0 {
		_ = windows.CloseHandle(s.job)
		s.job = 0
	}
	return nil
}

func hideCmdWindow(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
}

// BindWorkspaceJunctions links nodeodx/data and nodeodx/tmp to WorkDir via NTFS junctions without admin rights.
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
			ptr, perr := windows.UTF16PtrFromString(pair.link)
			attrs := uint32(windows.INVALID_FILE_ATTRIBUTES)
			if perr == nil {
				if a, aerr := windows.GetFileAttributes(ptr); aerr == nil {
					attrs = a
				}
			}
			isReparse := attrs != windows.INVALID_FILE_ATTRIBUTES && (attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0)
			if !isReparse {
				if entries, rerr := os.ReadDir(pair.link); rerr == nil {
					if len(entries) == 0 || (len(entries) == 1 && entries[0].Name() == ".gitignore") {
						_ = os.RemoveAll(pair.link)
					} else {
						return fmt.Errorf("引擎目录 %s 已存在非空真实文件，请先清理或迁移后再绑定工作区", pair.link)
					}
				}
			} else {
				curTarget, rerr := os.Readlink(pair.link)
				if rerr == nil && strings.EqualFold(filepath.Clean(curTarget), pair.target) {
					continue
				}
				rm := exec.Command("cmd", "/c", "rmdir", pair.link)
				rm.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
				_ = rm.Run()
			}
		}

		mk := exec.Command("cmd", "/c", "mklink", "/J", pair.link, pair.target)
		mk.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		out, err := mk.CombinedOutput()
		if err != nil {
			return fmt.Errorf("创建目录联接 %s -> %s 失败: %v (%s)", pair.link, pair.target, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

// DetachWorkspaceJunctions removes NTFS junctions under nodeodxDir without touching target data directories.
func DetachWorkspaceJunctions(nodeodxDir string) {
	for _, sub := range []string{"data", "tmp"} {
		link := filepath.Join(nodeodxDir, sub)
		if _, err := os.Lstat(link); err != nil {
			continue
		}
		ptr, perr := windows.UTF16PtrFromString(link)
		if perr != nil {
			continue
		}
		attrs, aerr := windows.GetFileAttributes(ptr)
		if aerr != nil || attrs == windows.INVALID_FILE_ATTRIBUTES {
			continue
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			rm := exec.Command("cmd", "/c", "rmdir", link)
			rm.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
			_ = rm.Run()
		}
	}
}
