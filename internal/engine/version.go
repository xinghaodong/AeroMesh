// 文件说明：引擎版本号（版本目录名）安全校验工具。
// 核心职责：统一约束版本号只能是 enginesDir 下的单个安全目录段，拒绝路径分隔符、
// 开头点号、active.json 等保留名，供 active.json 指针、安装/切换/删除与清单解析共用。

package engine

import (
	"errors"
	"strings"
)

// ErrInvalidVersionName 表示版本号不能安全地作为 enginesDir 下的单级目录名。
var ErrInvalidVersionName = errors.New("非法版本号：仅允许字母、数字以及 . _ - +，且不能以点开头或使用保留名")

// IsValidVersionName 判断 v 是否是安全的单段引擎版本目录名。
func IsValidVersionName(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || len(v) > 96 {
		return false
	}
	if v[0] == '.' || strings.EqualFold(v, "active.json") || strings.EqualFold(v, "engine.json") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '+' {
			continue
		}
		return false
	}
	return true
}
