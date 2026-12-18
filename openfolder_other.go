//go:build !windows

// 文件说明：非 Windows 平台（Linux 等）“打开本地文件夹”兜底实现（!windows 表示排除 Windows 平台）。
// 核心职责：调用系统默认的 xdg-open 打开目标目录。

package main

import (
	"os/exec"
	"path/filepath"
)

func openOSFolder(dir string) error {
	return exec.Command("xdg-open", filepath.Clean(dir)).Start()
}
