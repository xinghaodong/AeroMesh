//go:build windows

// 文件说明：Windows 平台“打开本地文件夹”实现（通过 //go:build windows 条件编译，仅在 Windows 下参与编译）。
// 核心职责：调用 explorer.exe 打开指定任务成果目录或工作区目录。

package main

import (
	"os/exec"
	"path/filepath"
	"syscall"
)

func openOSFolder(dir string) error {
	cmd := exec.Command("explorer.exe", filepath.Clean(dir))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: false}
	return cmd.Start()
}
