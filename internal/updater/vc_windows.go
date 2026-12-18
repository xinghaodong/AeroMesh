//go:build windows

// 文件说明：Windows VC++ 运行库环境检查实现（条件编译文件）。
// 核心职责：检查 System32 下是否缺少 VCOMP140.DLL / MSVCP140.dll / VCRUNTIME140_1.dll（OpenMP 与 C++ 运行时），
// 缺失时返回引擎包内置 redist/vc_redist.x64.exe 路径以便引导用户一键安装。

package updater

import (
	"os"
	"path/filepath"
)

// CheckVCRedistMissing returns true plus the bundled installer path if System32 lacks VC++ / OpenMP runtimes.
func CheckVCRedistMissing(engineRoot string) (missing bool, installerPath string) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	sys32 := filepath.Join(sysRoot, "System32")
	for _, dll := range []string{"VCOMP140.DLL", "MSVCP140.dll", "VCRUNTIME140_1.dll"} {
		if _, err := os.Stat(filepath.Join(sys32, dll)); err != nil {
			missing = true
			break
		}
	}
	candidate := filepath.Join(filepath.Clean(engineRoot), "redist", "vc_redist.x64.exe")
	if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
		installerPath = candidate
	}
	return missing, installerPath
}
