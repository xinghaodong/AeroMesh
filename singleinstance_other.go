//go:build !windows

// 文件说明：非 Windows 平台单实例锁实现。
// 核心职责：在临时目录对固定锁文件加 flock 独占锁，阻止同一用户同时启动多个 AeroMesh 实例。

package main

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

type singleInstanceLock struct {
	file *os.File
}

// acquireSingleInstanceLock 尝试获取单实例文件锁；返回 false 表示已有实例在运行。
func acquireSingleInstanceLock() (*singleInstanceLock, bool) {
	path := filepath.Join(os.TempDir(), "aeromesh-single-instance.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		// 无法创建锁文件时不阻断启动。
		return nil, true
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, false
	}
	return &singleInstanceLock{file: f}, true
}

func (l *singleInstanceLock) Release() {
	if l != nil && l.file != nil {
		_ = unix.Flock(int(l.file.Fd()), unix.LOCK_UN)
		_ = l.file.Close()
		l.file = nil
	}
}

// showAlreadyRunningNotice 在终端输出已在运行的提示。
func showAlreadyRunningNotice() {
	fmt.Fprintln(os.Stderr, "AeroMesh 已在运行中，请查看系统托盘图标。")
}
