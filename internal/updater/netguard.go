// 文件说明：更新链路网络地址与清单校验工具。
// 核心职责：限制清单/下载地址仅允许 http(s)、拦截 https→http 降级重定向；
// 校验 SHA-256 格式、平台/架构匹配与清单大小上限，避免被篡改的清单引导任意下载执行。

package updater

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"time"
)

const (
	// maxArchiveDownloadBytes 是没有声明大小时允许的下载/离线包硬上限（防磁盘被写满）。
	maxArchiveDownloadBytes int64 = 16 << 30
	// maxManifestSize 是允许的在线清单体积上限。
	maxManifestSize int64 = 4 << 20
)

// validateRemoteURL 校验远程更新地址协议与主机，仅允许 http/https。
func validateRemoteURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("无效的更新地址: %q", raw)
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http":
		return u, nil
	default:
		return nil, fmt.Errorf("不支持的更新地址协议 %q（仅允许 http/https）", u.Scheme)
	}
}

// newUpdaterHTTPClient 构造带跳转防护的 HTTP 客户端：拒绝 https→http 降级及其他协议。
func newUpdaterHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("更新地址重定向次数过多")
			}
			prev := via[len(via)-1].URL
			next := req.URL
			if strings.EqualFold(prev.Scheme, "https") && !strings.EqualFold(next.Scheme, "https") {
				return errors.New("拒绝更新地址从 https 降级重定向到 http")
			}
			if _, err := validateRemoteURL(next.String()); err != nil {
				return err
			}
			return nil
		},
	}
}

// isHexSHA256 判断是否为 64 位十六进制 SHA-256。
func isHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

// validateOnlinePlatform 校验清单平台/架构与当前运行环境匹配。
func validateOnlinePlatform(platform, arch string) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	a := strings.ToLower(strings.TrimSpace(arch))
	if p == "" || a == "" {
		return errors.New("清单缺少 platform/arch 字段，已拒绝在线安装")
	}
	if p != strings.ToLower(runtime.GOOS) || a != strings.ToLower(runtime.GOARCH) {
		return fmt.Errorf("安装包平台不匹配：清单为 %s/%s，当前为 %s/%s", p, a, runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// validateOnlineURLs 校验下载地址列表非空且协议合法。
func validateOnlineURLs(urls []string) ([]string, error) {
	out := make([]string, 0, len(urls))
	for _, raw := range urls {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if _, err := validateRemoteURL(u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	if len(out) == 0 {
		return nil, errors.New("清单未提供有效的下载地址")
	}
	return out, nil
}
