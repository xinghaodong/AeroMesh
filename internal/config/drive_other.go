//go:build !windows

// 文件说明：非 Windows 平台默认数据根目录选择（条件编译文件）。
// 核心职责：优先使用当前用户的家目录 ~/AeroMesh，获取失败时退回 /tmp/AeroMesh。

package config

import (
	"os"
	"path/filepath"
)

func pickDefaultDataRoot() string {
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, "AeroMesh")
	}
	return "/tmp/AeroMesh"
}
