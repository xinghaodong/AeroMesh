//go:build !windows

// 文件说明：Linux/Unix 磁盘剩余空间检查实现（条件编译文件）。
// 核心职责：通过 syscall.Statfs 读取目标挂载点可用块数并换算成可用字节数，确保安装引擎前空间充足。

package updater

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// FreeDiskBytes returns available free bytes for the filesystem containing dir.
func FreeDiskBytes(dir string) (uint64, error) {
	checkPath := filepath.Clean(dir)
	for checkPath != "" && checkPath != filepath.Dir(checkPath) {
		if _, err := os.Stat(checkPath); err == nil {
			break
		}
		checkPath = filepath.Dir(checkPath)
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(checkPath, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// CheckDiskSpace ensures at least requiredBytes of free disk space exist on dir's filesystem.
func CheckDiskSpace(dir string, requiredBytes int64) error {
	if requiredBytes <= 0 {
		return nil
	}
	free, err := FreeDiskBytes(dir)
	if err != nil {
		return nil
	}
	if free < uint64(requiredBytes) {
		return fmt.Errorf("磁盘剩余空间不足：需要 %.2f GB，当前仅剩 %.2f GB",
			float64(requiredBytes)/(1024*1024*1024),
			float64(free)/(1024*1024*1024),
		)
	}
	return nil
}
