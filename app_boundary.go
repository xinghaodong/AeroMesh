// 文件说明：AeroMesh 建模范围（GeoJSON / KML）导入、校验与落盘 Wails 控制器。
// 核心职责：
// 1. 解析校验前端粘贴的 GeoJSON/KML 文本；
// 2. 弹出系统文件选择框选取 .geojson / .json / .kml 文件并校验规范化；
// 3. 将校验通过的边界保存为 <taskDir>/boundary.geojson，或读取已有任务边界摘要供详情面板展示/导出。

package main

import (
	"aeromesh/internal/tasks"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxBoundaryFileBytes = 10 * 1024 * 1024 // 10 MB 上限，避免误选超大文件

// BoundaryParseResult 描述边界文本或文件解析校验后的规范化结果。
type BoundaryParseResult struct {
	NormalizedGeoJSON string             `json:"normalizedGeoJson"`
	Info              tasks.BoundaryInfo `json:"info"`
	SourceName        string             `json:"sourceName,omitempty"`
}

// ParseBoundaryText 解析并校验粘贴的 GeoJSON 或 KML 文本。
func (a *App) ParseBoundaryText(raw string) (BoundaryParseResult, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return BoundaryParseResult{}, errors.New("边界内容为空")
	}
	if len(trimmed) > maxBoundaryFileBytes {
		return BoundaryParseResult{}, errors.New("边界文本超过 10 MB 上限")
	}

	var (
		normalized string
		info       tasks.BoundaryInfo
		err        error
	)
	if strings.HasPrefix(trimmed, "<") {
		normalized, info, err = tasks.ParseKMLBoundary([]byte(trimmed))
	} else {
		normalized, info, err = tasks.ParseAndValidateBoundary(trimmed)
	}
	if err != nil {
		return BoundaryParseResult{}, err
	}
	return BoundaryParseResult{
		NormalizedGeoJSON: normalized,
		Info:              info,
	}, nil
}

// SelectAndParseBoundaryFile 弹出系统文件选择框选择 .geojson / .json / .kml 并解析校验。
// 用户取消选择时返回零值 BoundaryParseResult 与 nil error。
func (a *App) SelectAndParseBoundaryFile() (BoundaryParseResult, error) {
	if a.wailsApp == nil {
		return BoundaryParseResult{}, errors.New("应用尚未就绪")
	}
	dlg := a.wailsApp.Dialog.OpenFile().
		SetTitle("选择建模范围边界文件").
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("边界文件 (*.geojson;*.json;*.kml)", "*.geojson;*.json;*.kml")
	if a.mainWindow != nil {
		dlg.AttachToWindow(a.mainWindow)
	}
	selected, err := dlg.PromptForSingleSelection()
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "cancel") {
			return BoundaryParseResult{}, nil
		}
		return BoundaryParseResult{}, err
	}
	if strings.TrimSpace(selected) == "" {
		return BoundaryParseResult{}, nil
	}
	return a.ValidateBoundaryFilePath(selected)
}

// ValidateBoundaryFilePath 读取并校验本地边界文件路径（支持 .geojson / .json / .kml）。
func (a *App) ValidateBoundaryFilePath(path string) (BoundaryParseResult, error) {
	clean := filepath.Clean(strings.TrimSpace(path))
	if clean == "" || clean == "." {
		return BoundaryParseResult{}, errors.New("边界文件路径为空")
	}
	if !filepath.IsAbs(clean) {
		return BoundaryParseResult{}, errors.New("请提供边界文件的绝对路径")
	}
	stat, err := os.Stat(clean)
	if err != nil {
		return BoundaryParseResult{}, fmt.Errorf("无法访问边界文件: %w", err)
	}
	if stat.IsDir() {
		return BoundaryParseResult{}, errors.New("所选路径是目录，请选择具体的边界文件")
	}
	if stat.Size() > maxBoundaryFileBytes {
		return BoundaryParseResult{}, errors.New("边界文件超过 10 MB 上限")
	}

	rawBytes, err := os.ReadFile(clean)
	if err != nil {
		return BoundaryParseResult{}, fmt.Errorf("读取边界文件失败: %w", err)
	}

	ext := strings.ToLower(filepath.Ext(clean))
	var (
		normalized string
		info       tasks.BoundaryInfo
	)
	switch ext {
	case ".kml":
		normalized, info, err = tasks.ParseKMLBoundary(rawBytes)
	case ".geojson", ".json":
		normalized, info, err = tasks.ParseAndValidateBoundary(string(rawBytes))
	default:
		return BoundaryParseResult{}, fmt.Errorf("不支持的边界文件格式 %q，请使用 .geojson / .json / .kml", ext)
	}
	if err != nil {
		return BoundaryParseResult{}, err
	}
	return BoundaryParseResult{
		NormalizedGeoJSON: normalized,
		Info:              info,
		SourceName:        filepath.Base(clean),
	}, nil
}

// SaveTaskBoundary 校验并将边界规范化写入 <taskDir>/boundary.geojson。
func (a *App) SaveTaskBoundary(taskDir string, geojson string) error {
	clean := filepath.Clean(strings.TrimSpace(taskDir))
	if clean == "" || clean == "." || !filepath.IsAbs(clean) {
		return errors.New("任务目录必须为有效的绝对路径")
	}
	return tasks.SaveTaskBoundary(clean, geojson)
}

// ReadTaskBoundary 读取任务目录下的 boundary.geojson 并返回校验摘要；不存在时返回零值与 nil error。
func (a *App) ReadTaskBoundary(taskDir string) (BoundaryParseResult, error) {
	clean := filepath.Clean(strings.TrimSpace(taskDir))
	if clean == "" || clean == "." || !filepath.IsAbs(clean) {
		return BoundaryParseResult{}, nil
	}
	target := filepath.Join(clean, "boundary.geojson")
	if _, err := os.Stat(target); err != nil {
		if os.IsNotExist(err) {
			return BoundaryParseResult{}, nil
		}
		return BoundaryParseResult{}, err
	}
	return a.ValidateBoundaryFilePath(target)
}
