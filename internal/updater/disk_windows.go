//go:build windows

// 文件说明：Windows 磁盘剩余空间检查实现（条件编译文件）。
// 核心职责：沿待写入路径向上找到已存在的目录（例如磁盘分区根路径），
// 调用 Win32 GetDiskFreeSpaceEx 获取剩余可用字节数，并在下载或解压前预留安全余量，防止硬盘写爆。

package updater

import (
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// FreeDiskBytes returns available free bytes for the volume containing dir.
func FreeDiskBytes(dir string) (uint64, error) {
	checkPath := filepath.Clean(dir)
	for checkPath != "" && checkPath != filepath.Dir(checkPath) {
		if _, err := os.Stat(checkPath); err == nil {
			break
		}
		checkPath = filepath.Dir(checkPath)
	}
	ptr, err := windows.UTF16PtrFromString(checkPath)
	if err != nil {
		return 0, err
	}
	var freeBytes uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytes, nil, nil); err != nil {
		return 0, err
	}
	return freeBytes, nil
}

// CheckDiskSpace ensures at least requiredBytes of free disk space exist on dir's volume.
func CheckDiskSpace(dir string, requiredBytes int64) error {
	if requiredBytes <= 0 {
		return nil
	}
	free, err := FreeDiskBytes(dir)
	if err != nil {
		return nil
	}
	if free < uint64(requiredBytes) {
		return fmt.Errorf("目标磁盘剩余空间不足：需要约 %.2f GB，当前仅剩 %.2f GB",
			float64(requiredBytes)/(1024*1024*1024),
			float64(free)/(1024*1024*1024),
		)
	}
	return nil
}
