// 文件说明：在线清单解析与语义化版本比较模块。
// 核心职责：
// 1. 定义与解析 engine-manifest.json（引擎清单）与 app-manifest.json（客户端清单）；
// 2. 通过 HTTP 拉取远端 JSON 清单，使用 CompareSemver 对比版本号以判断客户端/引擎是否有新版本。

package updater

import (
	"aeromesh/internal/engine"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// EngineManifest describes a distributable AeroMesh portable or Docker engine bundle.
type EngineManifest struct {
	SchemaVersion int      `json:"schemaVersion"`
	Version       string   `json:"version"`
	EngineType    string   `json:"engineType"`
	Platform      string   `json:"platform"`
	Arch          string   `json:"arch"`
	MinAppVersion string   `json:"minAppVersion,omitempty"`
	Size          int64    `json:"size"`
	UnpackedSize  int64    `json:"unpackedSize"`
	SHA256        string   `json:"sha256"`
	URLs          []string `json:"urls"`
	Notes         string   `json:"notes,omitempty"`
}

// AppManifest describes an AeroMesh desktop shell release for non-blocking self-update checks.
type AppManifest struct {
	Version          string   `json:"version"`
	MinEngineVersion string   `json:"minEngineVersion,omitempty"`
	Platform         string   `json:"platform"`
	Arch             string   `json:"arch"`
	Size             int64    `json:"size"`
	SHA256           string   `json:"sha256"`
	URLs             []string `json:"urls"`
	Notes            string   `json:"notes,omitempty"`
}

// AppUpdateCheck summarizes the result of checking app-manifest.json.
type AppUpdateCheck struct {
	CurrentVersion string       `json:"currentVersion"`
	HasUpdate      bool         `json:"hasUpdate"`
	Manifest       *AppManifest `json:"manifest,omitempty"`
	CheckedAt      int64        `json:"checkedAt"`
	OfflineOrError string       `json:"offlineOrError,omitempty"`
}

// ReadEngineManifestFile parses a local engine-manifest.json file.
func ReadEngineManifestFile(path string) (EngineManifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return EngineManifest{}, err
	}
	return ParseEngineManifest(raw)
}

// ParseEngineManifest validates and decodes JSON bytes into an EngineManifest.
func ParseEngineManifest(raw []byte) (EngineManifest, error) {
	var m EngineManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return EngineManifest{}, err
	}
	m.Version = strings.TrimSpace(m.Version)
	m.SHA256 = strings.ToLower(strings.TrimSpace(m.SHA256))
	if m.Version == "" {
		return EngineManifest{}, errors.New("manifest 缺少 version 字段")
	}
	if m.EngineType == "" {
		m.EngineType = "odx"
	}
	return m, nil
}

// FetchEngineManifest retrieves an EngineManifest from manifestURL with a short offline-safe timeout.
func FetchEngineManifest(ctx context.Context, manifestURL string) (EngineManifest, error) {
	raw, err := fetchJSONBytes(ctx, manifestURL, 10*time.Second)
	if err != nil {
		return EngineManifest{}, err
	}
	m, err := ParseEngineManifest(raw)
	if err != nil {
		return EngineManifest{}, err
	}
	if err := ValidateOnlineEngineManifest(m); err != nil {
		return EngineManifest{}, err
	}
	return m, nil
}

// ValidateOnlineEngineManifest 校验在线引擎清单的版本号、SHA-256、平台架构与下载地址，缺一即拒。
func ValidateOnlineEngineManifest(m EngineManifest) error {
	if !engine.IsValidVersionName(m.Version) {
		return fmt.Errorf("引擎清单版本号无效：%q（仅允许字母、数字、. _ - +，且不能以点开头）", m.Version)
	}
	if !isHexSHA256(m.SHA256) {
		return errors.New("引擎清单缺少有效的 sha256（需 64 位十六进制），已拒绝在线下载安装")
	}
	if err := validateOnlinePlatform(m.Platform, m.Arch); err != nil {
		return err
	}
	if m.Size <= 0 || m.Size > maxArchiveDownloadBytes {
		return fmt.Errorf("引擎清单 size 字段无效或超出上限：%d", m.Size)
	}
	if _, err := validateOnlineURLs(m.URLs); err != nil {
		return err
	}
	return nil
}

// FetchAppManifest retrieves an AppManifest and evaluates whether a newer version exists.
func FetchAppManifest(ctx context.Context, currentVersion, manifestURL string) AppUpdateCheck {
	res := AppUpdateCheck{
		CurrentVersion: currentVersion,
		CheckedAt:      time.Now().UnixMilli(),
	}
	trimmedURL := strings.TrimSpace(manifestURL)
	if trimmedURL == "" {
		res.OfflineOrError = "未配置更新清单地址"
		return res
	}
	if strings.HasSuffix(strings.ToLower(strings.SplitN(trimmedURL, "?", 2)[0]), "/engine-manifest.json") {
		res.OfflineOrError = "该地址是引擎清单 (engine-manifest.json)，客户端更新请使用 app-manifest.json 地址"
		return res
	}
	raw, err := fetchJSONBytes(ctx, trimmedURL, 10*time.Second)
	if err != nil {
		res.OfflineOrError = err.Error()
		return res
	}
	// 防止把引擎清单地址误填到客户端更新框导致把引擎版本号当成客户端版本号
	var probe struct {
		EngineType string `json:"engineType"`
	}
	if json.Unmarshal(raw, &probe) == nil && strings.TrimSpace(probe.EngineType) != "" {
		res.OfflineOrError = "该地址返回的是引擎清单 (engine-manifest.json)，客户端更新请使用 app-manifest.json 地址"
		return res
	}
	var m AppManifest
	if uerr := json.Unmarshal(raw, &m); uerr != nil {
		res.OfflineOrError = uerr.Error()
		return res
	}
	m.Version = strings.TrimSpace(m.Version)
	if m.Version == "" {
		res.OfflineOrError = "更新清单缺少 version"
		return res
	}
	res.Manifest = &m
	res.HasUpdate = IsNewerVersion(m.Version, currentVersion)
	return res
}

func fetchJSONBytes(ctx context.Context, rawURL string, timeout time.Duration) ([]byte, error) {
	cleanURL := strings.TrimSpace(rawURL)
	if _, err := validateRemoteURL(cleanURL); err != nil {
		return nil, err
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, cleanURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "AeroMesh-Updater")

	client := newUpdaterHTTPClient(timeout)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxManifestSize))
}

// IsNewerVersion performs a dotted numeric comparison, treating a stable release
// (e.g. 0.1.0) as newer than a same-number prerelease/dev build (e.g. 0.1.0-dev).
func IsNewerVersion(candidate, current string) bool {
	pa := parseVerParts(candidate)
	pb := parseVerParts(current)
	for i := 0; i < 3; i++ {
		if pa[i] != pb[i] {
			return pa[i] > pb[i]
		}
	}
	return !hasPrereleaseSuffix(candidate) && hasPrereleaseSuffix(current)
}

func hasPrereleaseSuffix(v string) bool {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexByte(v, '+'); idx != -1 {
		v = v[:idx]
	}
	return strings.Contains(v, "-")
}

func parseVerParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx != -1 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < len(parts) && i < 3; i++ {
		n, _ := strconv.Atoi(parts[i])
		out[i] = n
	}
	return out
}
