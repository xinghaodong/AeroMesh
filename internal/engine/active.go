// 文件说明：多版本引擎激活指针（active.json）与版本元数据（engine.json）管理。
// 核心职责：维护当前生效引擎版本（Current）与上一版本（Previous）指针，为升级失败自动回滚提供依据。

package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ActivePointer tracks the current and previous fallback engine versions in <EnginesDir>/active.json.
type ActivePointer struct {
	Current   string `json:"current"`
	Previous  string `json:"previous,omitempty"`
	UpdatedAt int64  `json:"updatedAt"`
}

// InstalledVersion describes metadata stored in <EnginesDir>/<version>/engine.json.
type InstalledVersion struct {
	Version     string `json:"version"`
	EngineType  string `json:"engineType"`
	SHA256      string `json:"sha256,omitempty"`
	Notes       string `json:"notes,omitempty"`
	InstalledAt int64  `json:"installedAt"`
	Path        string `json:"path"`
	IsActive    bool   `json:"isActive"`
	IsPrevious  bool   `json:"isPrevious"`
	SizeBytes   int64  `json:"sizeBytes"`
}

// LoadActivePointer reads <EnginesDir>/active.json if present.
func LoadActivePointer(enginesDir string) (ActivePointer, error) {
	p := filepath.Join(filepath.Clean(enginesDir), "active.json")
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return ActivePointer{}, nil
		}
		return ActivePointer{}, err
	}
	var ptr ActivePointer
	if uerr := json.Unmarshal(raw, &ptr); uerr != nil {
		return ActivePointer{}, uerr
	}
	// 指针只允许指向 enginesDir 下的单级安全版本目录，过滤被篡改的穿越路径或保留名。
	ptr.Current = strings.TrimSpace(ptr.Current)
	ptr.Previous = strings.TrimSpace(ptr.Previous)
	if !IsValidVersionName(ptr.Current) {
		ptr.Current = ""
	}
	if !IsValidVersionName(ptr.Previous) {
		ptr.Previous = ""
	}
	return ptr, nil
}

// SaveActivePointer atomically writes <EnginesDir>/active.json via temp file + rename.
func SaveActivePointer(enginesDir string, ptr ActivePointer) error {
	cleanDir := filepath.Clean(enginesDir)
	if ptr.Current != "" && !IsValidVersionName(ptr.Current) {
		return ErrInvalidVersionName
	}
	if ptr.Previous != "" && !IsValidVersionName(ptr.Previous) {
		return ErrInvalidVersionName
	}
	if err := os.MkdirAll(cleanDir, 0o755); err != nil {
		return err
	}
	ptr.UpdatedAt = time.Now().UnixMilli()
	data, err := json.MarshalIndent(ptr, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(cleanDir, "active.json")
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}
