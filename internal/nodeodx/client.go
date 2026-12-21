// 文件说明：NodeODX REST API 轻量级 HTTP 客户端。
// 核心职责：封装 NodeODX 全部 8 个核心接口（/info、/options、/task/new/init、流式分批上传 /task/new/upload、
// /task/new/commit、/task/{uuid}/info、/task/{uuid}/output、/task/cancel、/task/remove），负责与本地建模引擎对话。

package nodeodx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// OptionSpec mirrors NodeODX GET /options schema.
// Domain may be a string (e.g. "integer: 1 <= x <= 14") or a JSON string array for enums.
type OptionSpec struct {
	Name   string `json:"name"`
	Domain any    `json:"domain"`
	Type   string `json:"type"`
	Value  any    `json:"value"`
	Help   string `json:"help"`
}

// TaskOption represents a single parameter passed to /task/new/init.
type TaskOption struct {
	Name  string `json:"name"`
	Value any    `json:"value"`
}

// TaskStatus mirrors NodeODX task.status payload.
type TaskStatus struct {
	Code         int    `json:"code"`
	ErrorMessage string `json:"errorMessage,omitempty"`
}

// TaskInfo mirrors NodeODX GET /task/{uuid}/info response.
type TaskInfo struct {
	UUID           string       `json:"uuid"`
	Name           string       `json:"name"`
	DateCreated    int64        `json:"dateCreated"`
	ProcessingTime int64        `json:"processingTime"`
	Status         TaskStatus   `json:"status"`
	Options        []TaskOption `json:"options"`
	ImagesCount    int          `json:"imagesCount"`
	Progress       float64      `json:"progress"`
}

// UploadProgressFunc reports streaming upload batch progress.
type UploadProgressFunc func(uploaded, total int)

// Client wraps NodeODX's 8 HTTP endpoints with token authentication.
type Client struct {
	baseURL      string
	token        string
	metaClient   *http.Client
	uploadClient *http.Client
}

// NewClient constructs a NodeODX HTTP client bound to baseURL and optional token.
func NewClient(baseURL, token string) *Client {
	return &Client{
		baseURL:      strings.TrimRight(baseURL, "/"),
		token:        token,
		metaClient:   &http.Client{Timeout: 20 * time.Second},
		uploadClient: &http.Client{Timeout: 0},
	}
}

func (c *Client) endpoint(path string, query url.Values) string {
	q := url.Values{}
	for k, vals := range query {
		for _, v := range vals {
			q.Add(k, v)
		}
	}
	if c.token != "" {
		q.Set("token", c.token)
	}
	encoded := q.Encode()
	if encoded == "" {
		return c.baseURL + path
	}
	return c.baseURL + path + "?" + encoded
}

// GetOptions retrieves available ODX CLI options (GET /options).
func (c *Client) GetOptions(ctx context.Context) ([]OptionSpec, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/options", nil), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.metaClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, readHTTPError(resp)
	}
	var out []OptionSpec
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

// InitTask creates a new task (POST /task/new/init) and returns its UUID.
func (c *Client) InitTask(ctx context.Context, name string, options []TaskOption) (string, error) {
	optsJSON, err := json.Marshal(options)
	if err != nil {
		return "", err
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if err := mw.WriteField("name", name); err != nil {
		return "", err
	}
	if err := mw.WriteField("options", string(optsJSON)); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/task/new/init", nil), &body)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())

	resp, err := c.metaClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", readHTTPError(resp)
	}
	var res struct {
		UUID  string `json:"uuid"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", err
	}
	if res.Error != "" {
		return "", errors.New(res.Error)
	}
	if res.UUID == "" {
		return "", errors.New("NodeODX /task/new/init 未返回 uuid")
	}
	return res.UUID, nil
}

// UploadImages streams image files in batches (POST /task/new/upload/{uuid}).
func (c *Client) UploadImages(ctx context.Context, uuid string, filePaths []string, onProgress UploadProgressFunc) error {
	if len(filePaths) == 0 {
		return errors.New("未选择任何待上传文件")
	}

	const batchSize = 20
	uploaded := 0
	for start := 0; start < len(filePaths); start += batchSize {
		end := start + batchSize
		if end > len(filePaths) {
			end = len(filePaths)
		}
		if err := c.uploadBatch(ctx, uuid, filePaths[start:end]); err != nil {
			return err
		}
		uploaded = end
		if onProgress != nil {
			onProgress(uploaded, len(filePaths))
		}
	}
	return nil
}

func (c *Client) uploadBatch(ctx context.Context, uuid string, batch []string) error {
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	contentType := mw.FormDataContentType()

	errCh := make(chan error, 1)
	go func() {
		defer pw.Close()
		for _, fp := range batch {
			part, err := mw.CreateFormFile("images", filepath.Base(fp))
			if err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
			f, err := os.Open(fp)
			if err != nil {
				_ = pw.CloseWithError(err)
				errCh <- err
				return
			}
			_, copyErr := io.Copy(part, f)
			_ = f.Close()
			if copyErr != nil {
				_ = pw.CloseWithError(copyErr)
				errCh <- copyErr
				return
			}
		}
		if err := mw.Close(); err != nil {
			_ = pw.CloseWithError(err)
			errCh <- err
			return
		}
		errCh <- nil
	}()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/task/new/upload/"+url.PathEscape(uuid), nil), pr)
	if err != nil {
		_ = pr.Close()
		return err
	}
	req.Header.Set("Content-Type", contentType)

	resp, doErr := c.uploadClient.Do(req)
	writeErr := <-errCh
	if doErr != nil {
		return doErr
	}
	defer resp.Body.Close()

	if writeErr != nil {
		return writeErr
	}
	if resp.StatusCode != http.StatusOK {
		return readHTTPError(resp)
	}
	return nil
}

// CommitTask starts task processing after image upload completes (POST /task/new/commit/{uuid}).
func (c *Client) CommitTask(ctx context.Context, uuid string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/task/new/commit/"+url.PathEscape(uuid), nil), nil)
	if err != nil {
		return err
	}
	resp, err := c.metaClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return readHTTPError(resp)
	}
	return nil
}

// GetTaskInfo fetches current task status and progress (GET /task/{uuid}/info).
func (c *Client) GetTaskInfo(ctx context.Context, uuid string) (TaskInfo, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/task/"+url.PathEscape(uuid)+"/info", nil), nil)
	if err != nil {
		return TaskInfo{}, err
	}
	resp, err := c.metaClient.Do(req)
	if err != nil {
		return TaskInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return TaskInfo{}, readHTTPError(resp)
	}
	var info TaskInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return TaskInfo{}, err
	}
	return info, nil
}

// GetTaskOutput fetches task console lines starting at line index (GET /task/{uuid}/output?line=...).
func (c *Client) GetTaskOutput(ctx context.Context, uuid string, line int) ([]string, error) {
	q := url.Values{}
	q.Set("line", strconv.Itoa(line))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/task/"+url.PathEscape(uuid)+"/output", q), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.metaClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, readHTTPError(resp)
	}
	var lines []string
	if err := json.NewDecoder(resp.Body).Decode(&lines); err != nil {
		return nil, err
	}
	return lines, nil
}

// CancelTask cancels a running task via POST /task/cancel with uuid in the JSON body.
func (c *Client) CancelTask(ctx context.Context, uuid string) error {
	return c.postUUIDAction(ctx, "/task/cancel", uuid)
}

// RemoveTask deletes a task via POST /task/remove with uuid in the JSON body.
func (c *Client) RemoveTask(ctx context.Context, uuid string) error {
	return c.postUUIDAction(ctx, "/task/remove", uuid)
}

func (c *Client) postUUIDAction(ctx context.Context, path, uuid string) error {
	payload, err := json.Marshal(struct {
		UUID string `json:"uuid"`
	}{UUID: uuid})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint(path, nil), bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.metaClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return readHTTPError(resp)
	}
	return nil
}

func readHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	msg := strings.TrimSpace(string(raw))
	if msg == "" {
		msg = resp.Status
	}
	return fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
}
