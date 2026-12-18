//go:build !windows

// 文件说明：非 Windows 平台 VC++ 运行库检查空实现占位（Linux 不需要 vc_redist）。

package updater

// CheckVCRedistMissing is a no-op on non-Windows platforms.
func CheckVCRedistMissing(_ string) (bool, string) {
	return false, ""
}
