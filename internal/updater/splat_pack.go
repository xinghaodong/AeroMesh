// 文件说明：高斯泼溅扩展包（Brush + gotiler）清单解析、安全安装与单版本治理模块。
// 核心职责：
// 1. 定义并解析 splat-manifest.json，与 ODX 引擎包及客户端主包完全解耦；
// 2. 复用 VerifySHA256 与 ExtractZipSafe（防 ZipSlip）安全解压到 .staging-*，校验 brush.exe 与 gotiler.exe 完整性；
// 3. 采用单版本覆盖策略（splatDir/current），通过备份→重命名原子切换，避免半残废目录。

package updater

import (
	"aeromesh/internal/engine"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SplatManifest 描述独立高斯泼溅扩展包（Brush + gotiler + share/）。
type SplatManifest struct {
	SchemaVersion int      `json:"schemaVersion"`
	Version       string   `json:"version"`
	Platform      string   `json:"platform"`
	Arch          string   `json:"arch"`
	Size          int64    `json:"size"`
	UnpackedSize  int64    `json:"unpackedSize,omitempty"`
	SHA256        string   `json:"sha256"`
	URLs          []string `json:"urls"`
	Notes         string   `json:"notes,omitempty"`
}

// SplatPackInfo 记录已安装高斯扩展包（单版本）的本地元数据。
type SplatPackInfo struct {
	Version     string `json:"version"`
	SHA256      string `json:"sha256,omitempty"`
	Path        string `json:"path"`
	BrushPath   string `json:"brushPath"`
	GotilerPath string `json:"gotilerPath"`
	SizeBytes   int64  `json:"sizeBytes"`
	InstalledAt int64  `json:"installedAt"`
}

type splatMetaFile struct {
	Version     string `json:"version"`
	SHA256      string `json:"sha256,omitempty"`
	InstalledAt int64  `json:"installedAt"`
}

// ParseSplatManifest 校验并解析 splat-manifest.json 字节。
func ParseSplatManifest(raw []byte) (SplatManifest, error) {
	var m SplatManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return SplatManifest{}, err
	}
	m.Version = strings.TrimSpace(m.Version)
	m.SHA256 = strings.ToLower(strings.TrimSpace(m.SHA256))
	if m.Version == "" {
		return SplatManifest{}, errors.New("splat-manifest 缺少 version 字段")
	}
	if len(m.URLs) == 0 {
		return SplatManifest{}, errors.New("splat-manifest 缺少下载链接 urls")
	}
	return m, nil
}

// FetchSplatManifest 拉取远端 splat-manifest.json，并校验在线安装必需字段。
func FetchSplatManifest(ctx context.Context, manifestURL string) (SplatManifest, error) {
	raw, err := fetchJSONBytes(ctx, manifestURL, 10*time.Second)
	if err != nil {
		return SplatManifest{}, err
	}
	m, err := ParseSplatManifest(raw)
	if err != nil {
		return SplatManifest{}, err
	}
	if !engine.IsValidVersionName(m.Version) {
		return SplatManifest{}, fmt.Errorf("splat 清单版本号无效：%q", m.Version)
	}
	if !isHexSHA256(m.SHA256) {
		return SplatManifest{}, errors.New("splat 清单缺少有效的 sha256（需 64 位十六进制），已拒绝在线下载安装")
	}
	if err := validateOnlinePlatform(m.Platform, m.Arch); err != nil {
		return SplatManifest{}, err
	}
	if m.Size <= 0 || m.Size > maxArchiveDownloadBytes {
		return SplatManifest{}, fmt.Errorf("splat 清单 size 字段无效或超出上限：%d", m.Size)
	}
	if _, err := validateOnlineURLs(m.URLs); err != nil {
		return SplatManifest{}, err
	}
	return m, nil
}

// InstallSplatPackFromZip 校验 SHA-256、安全解压并原子替换单版本高斯扩展包目录 splatDir/current。
func InstallSplatPackFromZip(ctx context.Context, zipPath, splatDir, version, expectedSHA256 string, onProgress ProgressFunc) (SplatPackInfo, error) {
	if strings.TrimSpace(splatDir) == "" {
		return SplatPackInfo{}, errors.New("splatDir 不能为空")
	}
	if err := os.MkdirAll(splatDir, 0o755); err != nil {
		return SplatPackInfo{}, fmt.Errorf("创建高斯扩展包目录失败: %w", err)
	}

	var totalSize int64
	if info, err := os.Stat(zipPath); err == nil {
		totalSize = info.Size()
	}
	if onProgress != nil {
		onProgress(DownloadProgress{
			Phase:      "verifying",
			Version:    version,
			Downloaded: totalSize,
			Total:      totalSize,
			Percent:    100,
			Message:    "正在校验高斯扩展包 SHA-256...",
		})
	}
	actualSHA, err := VerifySHA256(zipPath, expectedSHA256)
	if err != nil {
		return SplatPackInfo{}, err
	}

	if onProgress != nil {
		onProgress(DownloadProgress{
			Phase:   "extracting",
			Version: version,
			Percent: 0,
			Message: "正在安全解压高斯扩展包...",
		})
	}

	stagingDir := filepath.Join(splatDir, fmt.Sprintf(".staging-%d", time.Now().UnixNano()))
	defer os.RemoveAll(stagingDir)

	if err := ExtractZipSafe(ctx, zipPath, stagingDir); err != nil {
		return SplatPackInfo{}, err
	}

	// 验证包内必须包含 brush（或 brush_app）与 gotiler 可执行文件
	brushRel, gotilerRel, err := locateSplatExecutables(stagingDir)
	if err != nil {
		return SplatPackInfo{}, err
	}

	ver := strings.TrimSpace(version)
	if ver == "" {
		ver = strings.TrimSuffix(filepath.Base(zipPath), filepath.Ext(zipPath))
	}
	meta := splatMetaFile{
		Version:     ver,
		SHA256:      actualSHA,
		InstalledAt: time.Now().UnixMilli(),
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return SplatPackInfo{}, err
	}
	if err := os.WriteFile(filepath.Join(stagingDir, "meta.json"), metaBytes, 0o644); err != nil {
		return SplatPackInfo{}, err
	}

	// 单版本原子替换：splatDir/current
	currentDir := filepath.Join(splatDir, "current")
	backupDir := filepath.Join(splatDir, ".old")
	_ = os.RemoveAll(backupDir)
	if _, serr := os.Stat(currentDir); serr == nil {
		if err := os.Rename(currentDir, backupDir); err != nil {
			return SplatPackInfo{}, fmt.Errorf("备份旧高斯扩展包失败（请确认没有正在运行的高斯任务）: %w", err)
		}
	}
	if err := os.Rename(stagingDir, currentDir); err != nil {
		_ = os.Rename(backupDir, currentDir)
		return SplatPackInfo{}, fmt.Errorf("切换高斯扩展包失败: %w", err)
	}
	_ = os.RemoveAll(backupDir)

	res := SplatPackInfo{
		Version:     ver,
		SHA256:      actualSHA,
		Path:        currentDir,
		BrushPath:   filepath.Join(currentDir, brushRel),
		GotilerPath: filepath.Join(currentDir, gotilerRel),
		SizeBytes:   dirSizeBytes(currentDir),
		InstalledAt: meta.InstalledAt,
	}
	if onProgress != nil {
		onProgress(DownloadProgress{
			Phase:   "done",
			Version: ver,
			Percent: 100,
			Message: "高斯扩展包安装完成",
		})
	}
	return res, nil
}

// ReadInstalledSplatPack 读取 splatDir/current 下已安装的高斯扩展包信息。
func ReadInstalledSplatPack(splatDir string) (SplatPackInfo, bool) {
	currentDir := filepath.Join(splatDir, "current")
	brushRel, gotilerRel, err := locateSplatExecutables(currentDir)
	if err != nil {
		return SplatPackInfo{}, false
	}
	info := SplatPackInfo{
		Version:     "local",
		Path:        currentDir,
		BrushPath:   filepath.Join(currentDir, brushRel),
		GotilerPath: filepath.Join(currentDir, gotilerRel),
		SizeBytes:   dirSizeBytes(currentDir),
	}
	if raw, rerr := os.ReadFile(filepath.Join(currentDir, "meta.json")); rerr == nil {
		var meta splatMetaFile
		if jerr := json.Unmarshal(raw, &meta); jerr == nil {
			if strings.TrimSpace(meta.Version) != "" {
				info.Version = meta.Version
			}
			info.SHA256 = meta.SHA256
			info.InstalledAt = meta.InstalledAt
		}
	}
	return info, true
}

// RemoveInstalledSplatPack 删除 splatDir/current 已安装的高斯扩展包。
func RemoveInstalledSplatPack(splatDir string) error {
	currentDir := filepath.Join(splatDir, "current")
	if _, err := os.Stat(currentDir); os.IsNotExist(err) {
		return nil
	}
	if err := os.RemoveAll(currentDir); err != nil {
		return fmt.Errorf("删除高斯扩展包失败（请确认没有正在运行的高斯任务）: %w", err)
	}
	return nil
}

func locateSplatExecutables(root string) (brushRel, gotilerRel string, err error) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		// 仅接受根目录或一层子目录内的可执行文件，避免误扫无关深层文件。
		if strings.Count(filepath.ToSlash(rel), "/") > 1 {
			return nil
		}
		lower := strings.ToLower(d.Name())
		switch lower {
		case "brush.exe", "brush_app.exe", "brush":
			if brushRel == "" || lower == "brush.exe" {
				brushRel = rel
			}
		case "gotiler.exe", "gotiler":
			if gotilerRel == "" || lower == "gotiler.exe" {
				gotilerRel = rel
			}
		}
		return nil
	})
	if brushRel == "" || gotilerRel == "" {
		return "", "", fmt.Errorf("高斯扩展包缺少必要可执行文件（brush=%q, gotiler=%q）", brushRel, gotilerRel)
	}
	return brushRel, gotilerRel, nil
}
