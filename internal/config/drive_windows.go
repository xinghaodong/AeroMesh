//go:build windows

// 文件说明：Windows 平台默认数据盘自动选盘实现（条件编译文件）。
// 核心职责：遍历 D:\ ~ Z:\ 本地固定硬盘（跳过系统盘 C:\），通过 Win32 API 查询剩余可用空间，
// 选择剩余空间最大的盘符作为默认 <盘符>\AeroMesh 根目录。

package config

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

func pickDefaultDataRoot() string {
	sysDrive := strings.ToUpper(os.Getenv("SystemDrive"))
	if sysDrive == "" {
		sysDrive = "C:"
	}

	var bestDrive string
	var maxFree uint64

	for letter := 'D'; letter <= 'Z'; letter++ {
		root := string(letter) + `:\`
		if strings.HasPrefix(strings.ToUpper(root), sysDrive) {
			continue
		}
		ptr, err := windows.UTF16PtrFromString(root)
		if err != nil {
			continue
		}
		if windows.GetDriveType(ptr) != windows.DRIVE_FIXED {
			continue
		}
		var freeBytes uint64
		if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytes, nil, nil); err != nil {
			continue
		}
		if freeBytes > maxFree {
			maxFree = freeBytes
			bestDrive = root
		}
	}

	if bestDrive != "" {
		return filepath.Join(bestDrive, "AeroMesh")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "AeroMesh")
	}
	return filepath.Join(sysDrive+`\`, "AeroMesh")
}
