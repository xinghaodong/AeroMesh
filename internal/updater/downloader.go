// 文件说明：支持断点续传与 302 过期自愈的 HTTP 下载器。
// 核心职责：
// 1. 将未完成文件写入 .part 与 .part.meta，下次可发送 Range: bytes=N- 请求实现断点续传；
// 2. 支持多镜像 URL 自动顺延重试；遇到 GitHub Releases 等预签名链接过期（403/410/416）时，自动回到原 URL 重新发起请求；
// 3. 实时计算下载速度（MB/s）与百分比，通过回调函数推送给前端进度条。

package updater

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DownloadProgress reports real-time download or install phase progress to the UI.
type DownloadProgress struct {
	Phase      string  `json:"phase"` // downloading | verifying | extracting | probing | done | canceled | error
	Version    string  `json:"version,omitempty"`
	Downloaded int64   `json:"downloaded"`
	Total      int64   `json:"total"`
	Percent    float64 `json:"percent"`
	SpeedMBps  float64 `json:"speedMBps"`
	Message    string  `json:"message,omitempty"`
}

// ProgressFunc consumes DownloadProgress updates.
type ProgressFunc func(DownloadProgress)

type partMeta struct {
	OriginURL string `json:"originUrl"`
	ETag      string `json:"etag,omitempty"`
}

var errDownloadTooLarge = errors.New("下载内容超出大小上限")

// DownloadWithResume downloads from urls[] into destPath using a .part file and HTTP Range resume.
// Expired 302 redirect targets trigger a fresh request against the origin URL.
func DownloadWithResume(ctx context.Context, version string, urls []string, destPath string, expectedSize int64, onProgress ProgressFunc) error {
	cleanURLs := make([]string, 0, len(urls))
	for _, u := range urls {
		if t := strings.TrimSpace(u); t != "" {
			if _, err := validateRemoteURL(t); err != nil {
				return fmt.Errorf("下载地址无效: %w", err)
			}
			cleanURLs = append(cleanURLs, t)
		}
	}
	if len(cleanURLs) == 0 {
		return errors.New("下载链接列表为空")
	}
	if expectedSize > maxArchiveDownloadBytes {
		return fmt.Errorf("声明下载大小 (%d MB) 超出允许上限", expectedSize/(1024*1024))
	}

	destClean := filepath.Clean(destPath)
	if err := os.MkdirAll(filepath.Dir(destClean), 0o755); err != nil {
		return err
	}
	if expectedSize > 0 {
		if info, serr := os.Stat(destClean); serr == nil && !info.IsDir() && info.Size() == expectedSize {
			if onProgress != nil {
				onProgress(DownloadProgress{
					Phase:      "downloading",
					Version:    version,
					Downloaded: expectedSize,
					Total:      expectedSize,
					Percent:    100,
					Message:    "命中已缓存完整安装包，准备校验...",
				})
			}
			return nil
		}
	}

	partPath := destClean + ".part"
	metaPath := destClean + ".meta.json"

	var lastErr error
	for _, originURL := range cleanURLs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := downloadSingleOrigin(ctx, version, originURL, partPath, metaPath, expectedSize, onProgress)
		if err == nil {
			_ = os.Remove(metaPath)
			if err := os.Rename(partPath, destClean); err != nil {
				return err
			}
			return nil
		}
		if errors.Is(err, context.Canceled) {
			return err
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("所有镜像均下载失败")
	}
	return lastErr
}

func downloadSingleOrigin(ctx context.Context, version, originURL, partPath, metaPath string, expectedSize int64, onProgress ProgressFunc) error {
	maxBytes := expectedSize
	if maxBytes <= 0 {
		maxBytes = maxArchiveDownloadBytes
	}
	var offset int64
	if info, err := os.Stat(partPath); err == nil {
		offset = info.Size()
		if offset > maxBytes {
			_ = os.Remove(partPath)
			offset = 0
		}
		if expectedSize > 0 && offset == expectedSize {
			return nil
		}
	}

	meta := readPartMeta(metaPath)
	if meta.OriginURL != "" && meta.OriginURL != originURL && offset > 0 {
		// Still valid to resume across mirrors if bytes match; clear stale ETag.
		meta.ETag = ""
	}

	client := newUpdaterHTTPClient(0)
	client.Transport = &http.Transport{
		ResponseHeaderTimeout: 20 * time.Second,
		IdleConnTimeout:       60 * time.Second,
	}

	// Retry once from origin if a resumed Range hits an expired signed redirect / invalid range (403/410/416).
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, originURL, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "AeroMesh-Downloader")
		if offset > 0 {
			req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
			if meta.ETag != "" {
				req.Header.Set("If-Range", meta.ETag)
			}
		}

		resp, err := client.Do(req)
		if err != nil {
			return err
		}

		// Handle expired signed redirect URL or invalid range cleanly.
		if offset > 0 && (resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusGone || resp.StatusCode == http.StatusRequestedRangeNotSatisfiable) {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
				_ = os.Remove(partPath)
				offset = 0
			}
			meta.ETag = ""
			continue
		}

		if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}

		appendMode := resp.StatusCode == http.StatusPartialContent && offset > 0
		if !appendMode {
			offset = 0
			if resp.ContentLength > maxBytes {
				_ = resp.Body.Close()
				return fmt.Errorf("%w：服务器返回大小 %d 字节超过上限 %d 字节", errDownloadTooLarge, resp.ContentLength, maxBytes)
			}
		}

		total := expectedSize
		if resp.ContentLength > 0 {
			if appendMode {
				total = offset + resp.ContentLength
			} else {
				total = resp.ContentLength
			}
		}

		writePartMeta(metaPath, partMeta{
			OriginURL: originURL,
			ETag:      resp.Header.Get("ETag"),
		})

		flags := os.O_CREATE | os.O_WRONLY
		if appendMode {
			flags |= os.O_APPEND
		} else {
			flags |= os.O_TRUNC
		}
		f, err := os.OpenFile(partPath, flags, 0o644)
		if err != nil {
			_ = resp.Body.Close()
			return err
		}

		copyErr := streamToFile(ctx, resp.Body, f, version, offset, total, maxBytes, onProgress)
		_ = f.Close()
		_ = resp.Body.Close()
		if copyErr != nil && errors.Is(copyErr, errDownloadTooLarge) {
			// 超出上限的 .part 已不可信，清理后避免下次续传继续拼接。
			_ = os.Remove(partPath)
		}
		return copyErr
	}
	return errors.New("断点续传重试失败")
}

func streamToFile(ctx context.Context, src io.Reader, dst *os.File, version string, startOffset, total, maxBytes int64, onProgress ProgressFunc) error {
	buf := make([]byte, 128*1024)
	cur := startOffset
	lastTick := time.Now()
	lastBytes := cur

	emit := func(force bool) {
		if onProgress == nil {
			return
		}
		now := time.Now()
		elapsed := now.Sub(lastTick).Seconds()
		if !force && elapsed < 0.25 {
			return
		}
		var speed float64
		if elapsed > 0 {
			speed = float64(cur-lastBytes) / (1024 * 1024) / elapsed
		}
		var pct float64
		if total > 0 {
			pct = float64(cur) * 100.0 / float64(total)
			if pct > 100 {
				pct = 100
			}
		}
		lastTick = now
		lastBytes = cur
		onProgress(DownloadProgress{
			Phase:      "downloading",
			Version:    version,
			Downloaded: cur,
			Total:      total,
			Percent:    pct,
			SpeedMBps:  speed,
		})
	}

	emit(true)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if maxBytes > 0 && cur+int64(n) > maxBytes {
				return fmt.Errorf("%w：已下载 %d 字节，超过上限 %d 字节", errDownloadTooLarge, cur+int64(n), maxBytes)
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return werr
			}
			cur += int64(n)
			emit(false)
		}
		if rerr == io.EOF {
			emit(true)
			return nil
		}
		if rerr != nil {
			return rerr
		}
	}
}

func readPartMeta(path string) partMeta {
	raw, err := os.ReadFile(path)
	if err != nil {
		return partMeta{}
	}
	var m partMeta
	_ = json.Unmarshal(raw, &m)
	return m
}

func writePartMeta(path string, m partMeta) {
	raw, err := json.Marshal(m)
	if err == nil {
		_ = os.WriteFile(path, raw, 0o644)
	}
}
