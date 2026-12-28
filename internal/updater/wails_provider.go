// 文件说明：将 AeroMesh 现有的 app-manifest.json 更新清单适配为 Wails v3 updater.Provider。
// 核心职责：
// 1. 复用 FetchAppManifest 拉取并校验 app-manifest.json（含防误填 engine-manifest.json 保护与多镜像支持）；
// 2. 将清单映射为 Wails v3 官方 updater.Release（含 SHA-256 摘要校验），交由 app.Updater 完成原子替换与重启；
// 3. 流式下载安装包并上报实时进度给前端。

package updater

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
)

const (
	metaKeyURLs             = "aeromesh.urls"
	metaKeyMinEngineVersion = "aeromesh.minEngineVersion"
)

// ManifestProvider adapts AeroMesh's app-manifest.json format to Wails v3's updater.Provider.
type ManifestProvider struct {
	mu          sync.RWMutex
	manifestURL string
	client      *http.Client
}

// NewManifestProvider creates a ManifestProvider targeting manifestURL.
func NewManifestProvider(manifestURL string) *ManifestProvider {
	trimmed := strings.TrimSpace(manifestURL)
	if trimmed == "" {
		trimmed = DefaultAppManifestURL
	}
	return &ManifestProvider{
		manifestURL: trimmed,
		client:      newUpdaterHTTPClient(30 * time.Minute),
	}
}

// Name implements updater.Provider.
func (p *ManifestProvider) Name() string { return "aeromesh-manifest" }

// SetManifestURL updates the manifest endpoint used by subsequent Check calls.
func (p *ManifestProvider) SetManifestURL(rawURL string) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		trimmed = DefaultAppManifestURL
	}
	p.mu.Lock()
	p.manifestURL = trimmed
	p.mu.Unlock()
}

// ManifestURL returns the currently configured manifest URL.
func (p *ManifestProvider) ManifestURL() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.manifestURL
}

// Check implements updater.Provider by fetching app-manifest.json and validating digest/platform.
func (p *ManifestProvider) Check(ctx context.Context, req wailsupdater.CheckRequest) (*wailsupdater.Release, error) {
	check := FetchAppManifest(ctx, req.CurrentVersion, p.ManifestURL())
	if check.OfflineOrError != "" {
		return nil, errors.New(check.OfflineOrError)
	}
	if !check.HasUpdate || check.Manifest == nil {
		return nil, nil
	}

	m := check.Manifest
	if strings.TrimSpace(m.Platform) == "" || strings.TrimSpace(m.Arch) == "" {
		return nil, errors.New("更新清单缺少 platform/arch 字段，已拒绝自动更新")
	}
	if req.Platform != "" && !strings.EqualFold(m.Platform, req.Platform) {
		return nil, fmt.Errorf("更新包平台不匹配：清单为 %s，当前为 %s", m.Platform, req.Platform)
	}
	if req.Arch != "" && !strings.EqualFold(m.Arch, req.Arch) {
		return nil, fmt.Errorf("更新包架构不匹配：清单为 %s，当前为 %s", m.Arch, req.Arch)
	}

	urls := cleanDownloadURLs(m.URLs)
	if len(urls) == 0 {
		return nil, errors.New("更新清单缺少下载地址 (urls)")
	}

	shaHex := strings.ToLower(strings.TrimSpace(m.SHA256))
	if shaHex == "" {
		return nil, errors.New("更新清单缺少 sha256 校验值，已拒绝自动更新（请使用手动下载）")
	}
	digest, err := hex.DecodeString(shaHex)
	if err != nil || len(digest) != 32 {
		return nil, fmt.Errorf("更新清单 sha256 格式无效: %q", m.SHA256)
	}

	filename := artifactFilenameFromURL(urls[0], m.Version, req.Platform, req.Arch)
	return &wailsupdater.Release{
		Version: m.Version,
		Name:    "AeroMesh " + m.Version,
		Notes:   m.Notes,
		Artifact: wailsupdater.Artifact{
			Filename: filename,
			Filetype: artifactFiletype(filename),
			Size:     m.Size,
			Platform: req.Platform,
			Arch:     req.Arch,
		},
		Verification: &wailsupdater.Verification{
			DigestAlgo: "sha256",
			Digest:     digest,
		},
		Metadata: map[string]any{
			metaKeyURLs:             urls,
			metaKeyMinEngineVersion: m.MinEngineVersion,
		},
	}, nil
}

// Download implements updater.Provider, trying each configured mirror URL in order.
func (p *ManifestProvider) Download(ctx context.Context, rel *wailsupdater.Release, dst io.Writer, onProgress func(written, total int64)) error {
	if rel == nil || rel.Metadata == nil {
		return errors.New("更新信息缺失，无法下载")
	}
	urls := extractURLs(rel.Metadata[metaKeyURLs])
	if len(urls) == 0 {
		return errors.New("更新下载地址为空")
	}

	var lastErr error
	for _, rawURL := range urls {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Multi-URL fallback only runs before any bytes are written to dst so streams never mix.
		written, err := p.downloadOnce(ctx, rawURL, rel.Artifact.Size, dst, onProgress)
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%s: %w", rawURL, err)
		if errors.Is(err, context.Canceled) || written > 0 {
			return lastErr
		}
	}
	return fmt.Errorf("所有下载地址均失败: %w", lastErr)
}

func (p *ManifestProvider) downloadOnce(ctx context.Context, rawURL string, expectedSize int64, dst io.Writer, onProgress func(written, total int64)) (int64, error) {
	if _, err := validateRemoteURL(rawURL); err != nil {
		return 0, err
	}
	maxBytes := expectedSize
	if maxBytes <= 0 || maxBytes > maxArchiveDownloadBytes {
		maxBytes = maxArchiveDownloadBytes
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("User-Agent", "AeroMesh-Updater")

	resp, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxBytes {
		return 0, fmt.Errorf("%w：服务器返回大小 %d 字节超过上限 %d 字节", errDownloadTooLarge, resp.ContentLength, maxBytes)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = expectedSize
	}

	buf := make([]byte, 64*1024)
	var written int64
	var lastReport time.Time
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if written+int64(n) > maxBytes {
				return written, fmt.Errorf("%w：已下载 %d 字节，超过上限 %d 字节", errDownloadTooLarge, written+int64(n), maxBytes)
			}
			wn, werr := dst.Write(buf[:n])
			written += int64(wn)
			if werr != nil {
				return written, werr
			}
			now := time.Now()
			if onProgress != nil && (lastReport.IsZero() || now.Sub(lastReport) >= 100*time.Millisecond) {
				onProgress(written, total)
				lastReport = now
			}
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				if onProgress != nil {
					onProgress(written, total)
				}
				return written, nil
			}
			return written, rerr
		}
	}
}

func cleanDownloadURLs(raw []string) []string {
	out := make([]string, 0, len(raw))
	for _, u := range raw {
		t := strings.TrimSpace(u)
		if t == "" {
			continue
		}
		if _, err := validateRemoteURL(t); err != nil {
			continue
		}
		out = append(out, t)
	}
	return out
}

func extractURLs(val any) []string {
	switch v := val.(type) {
	case []string:
		return cleanDownloadURLs(v)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func artifactFilenameFromURL(rawURL, version, platform, arch string) string {
	if u, err := url.Parse(rawURL); err == nil {
		base := path.Base(strings.TrimSpace(u.Path))
		if base != "" && base != "/" && base != "." && base != ".." {
			return base
		}
	}
	ext := ""
	if strings.EqualFold(platform, "windows") {
		ext = ".exe"
	}
	return fmt.Sprintf("aeromesh-%s-%s-%s%s", platform, arch, version, ext)
}

func artifactFiletype(filename string) string {
	lower := strings.ToLower(filename)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return "zip"
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return "tar.gz"
	case strings.HasSuffix(lower, ".exe"):
		return "exe"
	default:
		return ""
	}
}
