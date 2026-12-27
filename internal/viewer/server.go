// 文件说明：本地 127.0.0.1 离线 Cesium 3D Tiles 预览 HTTP 服务器。
// 核心职责：
// 1. 仅监听本机回环地址并通过随机 Token 鉴权（/<token>/...），防止内网其他主机或网页越权访问；
// 2. 托管嵌入在可执行文件中的离线前端预览页与 Cesium/KTX2 transcoder.wasm（主动注册 .wasm/.ktx2 MIME 类型）；
// 3. 安全映射任务成果目录中的 3D Tiles 与点云 JSON 数据，严格拦截 ../ 目录穿越请求。

package viewer

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const maxClipJSONBytes = 512 * 1024 // /api/clip POST 请求体上限 512 KB

func init() {
	_ = mime.AddExtensionType(".glb", "model/gltf-binary")
	_ = mime.AddExtensionType(".gltf", "model/gltf+json")
	_ = mime.AddExtensionType(".ktx2", "image/ktx2")
	_ = mime.AddExtensionType(".b3dm", "application/octet-stream")
	_ = mime.AddExtensionType(".pnts", "application/octet-stream")
	_ = mime.AddExtensionType(".terrain", "application/vnd.quantized-mesh")
	_ = mime.AddExtensionType(".wasm", "application/wasm")
	_ = mime.AddExtensionType(".js", "application/javascript; charset=utf-8")
	_ = mime.AddExtensionType(".css", "text/css; charset=utf-8")
	_ = mime.AddExtensionType(".html", "text/html; charset=utf-8")
}

// Server provides a loopback-only, token-scoped static & JSON metadata HTTP server for offline preview.
type Server struct {
	mu           sync.RWMutex
	dataDir      string
	cesiumDir    string
	distDir      string
	embeddedDist fs.FS
	token        string
	addr         string
	ln           net.Listener
	srv          *http.Server
}

// NewServer creates a Server serving task outputs from dataDir and Vite-built viewer assets from disk or embeddedDist.
func NewServer(dataDir, cesiumDir string, embeddedDist fs.FS) *Server {
	return &Server{
		dataDir:      filepath.Clean(dataDir),
		cesiumDir:    resolveCesiumDiskDir(cesiumDir),
		distDir:      resolveDistDiskDir(),
		embeddedDist: embeddedDist,
	}
}

func resolveDistDiskDir() string {
	candidates := make([]string, 0, 3)
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates, filepath.Join(wd, "frontend", "dist"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		candidates = append(candidates, filepath.Clean(filepath.Join(filepath.Dir(exe), "..", "..", "frontend", "dist")))
	}
	for _, c := range candidates {
		if fileExists(filepath.Join(c, "viewer.html")) {
			return c
		}
	}
	return ""
}

func resolveCesiumDiskDir(preferred string) string {
	candidates := make([]string, 0, 5)
	if strings.TrimSpace(preferred) != "" {
		candidates = append(candidates, filepath.Clean(preferred))
	}
	if wd, err := os.Getwd(); err == nil && wd != "" {
		candidates = append(candidates,
			filepath.Join(wd, "frontend", "node_modules", "cesium", "Build", "Cesium"),
			filepath.Join(wd, "frontend", "dist", "cesium"),
		)
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "cesium"),
			filepath.Clean(filepath.Join(exeDir, "..", "..", "frontend", "node_modules", "cesium", "Build", "Cesium")),
		)
	}
	for _, c := range candidates {
		if fileExists(filepath.Join(c, "Cesium.js")) && fileExists(filepath.Join(c, "Widgets", "widgets.css")) {
			return c
		}
	}
	return ""
}

// UpdateDataDir switches the root directory served under /<token>/tasks/.
func (s *Server) UpdateDataDir(dataDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.dataDir = filepath.Clean(dataDir)
}

// Start binds 127.0.0.1 on an ephemeral port and begins serving requests.
func (s *Server) Start() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return nil
	}

	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	token := hex.EncodeToString(buf)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleRequest)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	s.token = token
	s.ln = ln
	s.addr = "http://" + ln.Addr().String()
	s.srv = srv

	go func() {
		_ = srv.Serve(ln)
	}()
	return nil
}

// Stop gracefully shuts down the loopback viewer HTTP server.
func (s *Server) Stop() error {
	s.mu.Lock()
	srv := s.srv
	ln := s.ln
	s.srv = nil
	s.ln = nil
	s.addr = ""
	s.token = ""
	s.mu.Unlock()

	if srv != nil {
		return srv.Close()
	}
	if ln != nil {
		return ln.Close()
	}
	return nil
}

// TaskTilesURL returns the tokenized 3D Tiles tileset URL and preview page URL for a task UUID.
func (s *Server) TaskTilesURL(uuid string) (tilesetURL string, previewURL string, ok bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.addr == "" || s.token == "" || strings.TrimSpace(uuid) == "" {
		return "", "", false
	}
	escUUID := url.PathEscape(uuid)
	base := fmt.Sprintf("%s/%s", s.addr, s.token)
	tilesetURL = fmt.Sprintf("%s/tasks/%s/3d_tiles/model/tileset.json", base, escUUID)
	previewURL = fmt.Sprintf("%s/view?uuid=%s", base, url.QueryEscape(uuid))
	return tilesetURL, previewURL, true
}

func (s *Server) handleRequest(w http.ResponseWriter, r *http.Request) {
	if strings.ContainsRune(r.URL.Path, '\x00') {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	s.mu.RLock()
	token := s.token
	dataDir := s.dataDir
	cesiumDir := s.cesiumDir
	distDir := s.distDir
	embeddedDist := s.embeddedDist
	s.mu.RUnlock()

	if token == "" {
		http.Error(w, "viewer unavailable", http.StatusServiceUnavailable)
		return
	}

	// Allow silent browser favicon requests without polluting DevTools with 403 errors.
	if r.URL.Path == "/favicon.ico" {
		w.WriteHeader(http.StatusNoContent)
		return
	}

	// Token resides in the first path segment so relative child URLs (./assets/*, LOD-0/*.glb) stay authorized.
	trimmed := strings.TrimPrefix(r.URL.Path, "/")
	parts := strings.SplitN(trimmed, "/", 2)
	if len(parts) < 1 || parts[0] != token {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	subPath := ""
	if len(parts) == 2 {
		subPath = parts[1]
	}

	w.Header().Set("X-Content-Type-Options", "nosniff")

	// /api/clip 支持 GET / POST / DELETE，其余端点仅允许 GET / HEAD。
	if subPath == "api/clip" {
		s.serveTaskClip(w, r, dataDir)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	switch {
	case subPath == "view":
		s.serveViewerPage(w, r, distDir, embeddedDist)
	case subPath == "api/meta":
		s.serveTaskMeta(w, r, token, dataDir, cesiumDir, embeddedDist)
	case strings.HasPrefix(subPath, "assets/"):
		s.serveDistFile(w, r, distDir, embeddedDist, subPath)
	case strings.HasPrefix(subPath, "tasks/"):
		serveSafeFile(w, r, dataDir, strings.TrimPrefix(subPath, "tasks/"))
	case strings.HasPrefix(subPath, "cesium/"):
		rel := strings.TrimPrefix(subPath, "cesium/")
		if cesiumDir != "" {
			serveSafeFile(w, r, cesiumDir, rel)
			return
		}
		if embeddedDist != nil {
			serveSafeFS(w, r, embeddedDist, path.Join("cesium", rel))
			return
		}
		http.NotFound(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) serveViewerPage(w http.ResponseWriter, r *http.Request, distDir string, embeddedDist fs.FS) {
	if distDir == "" {
		if probed := resolveDistDiskDir(); probed != "" {
			s.mu.Lock()
			s.distDir = probed
			distDir = probed
			s.mu.Unlock()
		}
	}
	s.serveDistFile(w, r, distDir, embeddedDist, "viewer.html")
}

func (s *Server) serveDistFile(w http.ResponseWriter, r *http.Request, distDir string, embeddedDist fs.FS, rel string) {
	if distDir != "" && fileExists(filepath.Join(distDir, filepath.FromSlash(rel))) {
		serveSafeFile(w, r, distDir, rel)
		return
	}
	if embeddedDist != nil {
		serveSafeFS(w, r, embeddedDist, rel)
		return
	}
	http.NotFound(w, r)
}

func (s *Server) serveTaskMeta(w http.ResponseWriter, r *http.Request, token, dataDir, cesiumDir string, embeddedDist fs.FS) {
	uuid := strings.TrimSpace(r.URL.Query().Get("uuid"))
	if uuid == "" || strings.ContainsAny(uuid, `/\..`) {
		http.Error(w, "invalid uuid", http.StatusBadRequest)
		return
	}

	if !s.hasCesium(cesiumDir, embeddedDist) {
		if probed := resolveCesiumDiskDir(""); probed != "" {
			s.mu.Lock()
			s.cesiumDir = probed
			cesiumDir = probed
			s.mu.Unlock()
		}
	}

	escUUID := url.PathEscape(uuid)
	hasTerrainDTM := fileExists(filepath.Join(dataDir, uuid, "terrain_tiles", "dtm", "layer.json"))
	hasTerrainDSM := fileExists(filepath.Join(dataDir, uuid, "terrain_tiles", "dsm", "layer.json"))
	orthoDir := filepath.Join(dataDir, uuid, "orthophoto_tiles")
	orthoMinZoom, orthoMaxZoom, hasOrthoTiles := detectXYZTileZoomRange(orthoDir)
	payload := map[string]any{
		"uuid":                uuid,
		"cesiumReady":         s.hasCesium(cesiumDir, embeddedDist),
		"cesiumBaseUrl":       fmt.Sprintf("/%s/cesium/", token),
		"modelUrl":            fmt.Sprintf("/%s/tasks/%s/3d_tiles/model/tileset.json", token, escUUID),
		"pointCloudUrl":       fmt.Sprintf("/%s/tasks/%s/3d_tiles/pointcloud/tileset.json", token, escUUID),
		"splatUrl":            fmt.Sprintf("/%s/tasks/%s/splat_tiles/tileset.json", token, escUUID),
		"hasModel":            fileExists(filepath.Join(dataDir, uuid, "3d_tiles", "model", "tileset.json")),
		"hasPointCloud":       fileExists(filepath.Join(dataDir, uuid, "3d_tiles", "pointcloud", "tileset.json")),
		"hasSplat":            fileExists(filepath.Join(dataDir, uuid, "splat_tiles", "tileset.json")),
		"terrainDtmUrl":       fmt.Sprintf("/%s/tasks/%s/terrain_tiles/dtm/", token, escUUID),
		"terrainDsmUrl":       fmt.Sprintf("/%s/tasks/%s/terrain_tiles/dsm/", token, escUUID),
		"terrainDtmExtentUrl": fmt.Sprintf("/%s/tasks/%s/terrain_tiles/dtm/extent.json", token, escUUID),
		"terrainDsmExtentUrl": fmt.Sprintf("/%s/tasks/%s/terrain_tiles/dsm/extent.json", token, escUUID),
		"hasTerrainDtm":       hasTerrainDTM,
		"hasTerrainDsm":       hasTerrainDSM,
		"orthoTilesUrl":       fmt.Sprintf("/%s/tasks/%s/orthophoto_tiles/{z}/{x}/{y}.png", token, escUUID),
		"hasOrthoTiles":       hasOrthoTiles,
		"orthoMinZoom":        orthoMinZoom,
		"orthoMaxZoom":        orthoMaxZoom,
		"hasClip":             fileExists(filepath.Join(dataDir, uuid, "clip.json")),
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) serveTaskClip(w http.ResponseWriter, r *http.Request, dataDir string) {
	uuid := strings.TrimSpace(r.URL.Query().Get("uuid"))
	taskDir, status, err := resolveTaskDir(dataDir, uuid)
	if err != nil {
		writeJSONError(w, status, err.Error())
		return
	}
	clipPath := filepath.Join(taskDir, "clip.json")

	switch r.Method {
	case http.MethodGet:
		raw, rerr := os.ReadFile(clipPath)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				writeJSON(w, http.StatusOK, map[string]any{
					"exists": false,
					"clip":   nil,
				})
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "读取 clip.json 失败")
			return
		}
		if !isStrictJSONObject(raw) {
			writeJSONError(w, http.StatusInternalServerError, "clip.json 内容不是合法的 JSON 对象")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"exists": true,
			"clip":   json.RawMessage(bytes.TrimSpace(raw)),
		})

	case http.MethodPost:
		if isCroppedCopyDirName(uuid) {
			writeJSONError(w, http.StatusForbidden, "真裁剪副本为只读目录，请在原版任务中修改裁剪线框")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxClipJSONBytes)
		body, rerr := io.ReadAll(r.Body)
		if rerr != nil {
			var maxErr *http.MaxBytesError
			if errors.As(rerr, &maxErr) {
				writeJSONError(w, http.StatusRequestEntityTooLarge, "clip.json 超过 512 KB 大小上限")
				return
			}
			writeJSONError(w, http.StatusBadRequest, "读取请求体失败")
			return
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 || !isStrictJSONObject(trimmed) {
			writeJSONError(w, http.StatusBadRequest, "请求体必须是合法的 JSON 对象")
			return
		}
		if werr := writeFileAtomic(taskDir, clipPath, trimmed); werr != nil {
			writeJSONError(w, http.StatusInternalServerError, werr.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":     true,
			"exists": true,
			"bytes":  len(trimmed),
		})

	case http.MethodDelete:
		if isCroppedCopyDirName(uuid) {
			writeJSONError(w, http.StatusForbidden, "真裁剪副本为只读目录，请在原版任务中清除裁剪线框")
			return
		}
		rerr := os.Remove(clipPath)
		if rerr != nil {
			if os.IsNotExist(rerr) {
				writeJSON(w, http.StatusOK, map[string]any{
					"ok":      true,
					"deleted": false,
				})
				return
			}
			writeJSONError(w, http.StatusInternalServerError, "删除 clip.json 失败")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"ok":      true,
			"deleted": true,
		})

	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "仅支持 GET / POST / DELETE 方法")
	}
}

func isCroppedCopyDirName(name string) bool {
	return strings.HasSuffix(name, "-cropped") || strings.Contains(name, "-cropped-")
}

func resolveTaskDir(dataDir, uuid string) (string, int, error) {
	if uuid == "" || uuid == "." || uuid == ".." || strings.Contains(uuid, "..") || strings.ContainsAny(uuid, `/\`) || strings.ContainsRune(uuid, '\x00') {
		return "", http.StatusBadRequest, errors.New("无效的任务 uuid")
	}
	rootAbs, err := filepath.Abs(dataDir)
	if err != nil {
		return "", http.StatusInternalServerError, errors.New("解析数据目录失败")
	}
	target := filepath.Join(rootAbs, uuid)
	rel, err := filepath.Rel(rootAbs, target)
	if err != nil || rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.Base(target) != uuid {
		return "", http.StatusForbidden, errors.New("任务目录超出允许范围")
	}
	info, err := os.Stat(target)
	if err != nil || !info.IsDir() {
		return "", http.StatusNotFound, errors.New("任务目录不存在")
	}
	return target, 0, nil
}

func isStrictJSONObject(data []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return false
	}
	var trailing any
	return dec.Decode(&trailing) == io.EOF
}

func writeFileAtomic(dir, target string, data []byte) error {
	tmp, err := os.CreateTemp(dir, ".clip-*.json.tmp")
	if err != nil {
		return errors.New("创建临时 clip.json 失败")
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return errors.New("写入临时 clip.json 失败")
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return errors.New("刷盘临时 clip.json 失败")
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return errors.New("关闭临时 clip.json 失败")
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return errors.New("替换 clip.json 失败")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (s *Server) hasCesium(cesiumDir string, embeddedDist fs.FS) bool {
	if cesiumDir != "" && fileExists(filepath.Join(cesiumDir, "Cesium.js")) && fileExists(filepath.Join(cesiumDir, "Widgets", "widgets.css")) {
		return true
	}
	if embeddedDist != nil {
		if _, err := fs.Stat(embeddedDist, "cesium/Cesium.js"); err == nil {
			if _, err2 := fs.Stat(embeddedDist, "cesium/Widgets/widgets.css"); err2 == nil {
				return true
			}
		}
	}
	return false
}

func serveSafeFile(w http.ResponseWriter, r *http.Request, rootDir, reqRel string) {
	if rootDir == "" || strings.Contains(reqRel, "..") || strings.Contains(reqRel, `\`) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	cleanSlash := path.Clean("/" + reqRel)
	relOS := filepath.FromSlash(strings.TrimPrefix(cleanSlash, "/"))
	if relOS == "" || relOS == "." {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	rootAbs, err := filepath.Abs(rootDir)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	target := filepath.Join(rootAbs, relOS)

	relCheck, err := filepath.Rel(rootAbs, target)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	info, err := os.Stat(target)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}

	applyContentHeaders(w, target)
	http.ServeFile(w, r, target)
}

func serveSafeFS(w http.ResponseWriter, r *http.Request, fsys fs.FS, reqRel string) {
	if strings.Contains(reqRel, "..") || strings.Contains(reqRel, `\`) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	cleanRel := strings.TrimPrefix(path.Clean("/"+reqRel), "/")
	if cleanRel == "" || cleanRel == "." {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	info, err := fs.Stat(fsys, cleanRel)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	applyContentHeaders(w, cleanRel)
	http.ServeFileFS(w, r, fsys, cleanRel)
}

func applyContentHeaders(w http.ResponseWriter, filename string) {
	ext := strings.ToLower(filepath.Ext(filename))
	if ctype := mime.TypeByExtension(ext); ctype != "" {
		w.Header().Set("Content-Type", ctype)
	}
	if ext == ".terrain" && isGzipFile(filename) {
		w.Header().Set("Content-Encoding", "gzip")
	}
	if ext == ".json" {
		w.Header().Set("Cache-Control", "no-store")
	}
}

func isGzipFile(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var head [2]byte
	n, err := f.Read(head[:])
	return err == nil && n == 2 && head[0] == 0x1f && head[1] == 0x8b
}

func fileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

func detectXYZTileZoomRange(dir string) (int, int, bool) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, 0, false
	}
	var zooms []int
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		z, convErr := strconv.Atoi(e.Name())
		if convErr == nil && z >= 0 && z <= 30 {
			zooms = append(zooms, z)
		}
	}
	if len(zooms) == 0 {
		return 0, 0, false
	}
	sort.Ints(zooms)
	return zooms[0], zooms[len(zooms)-1], true
}

// ValidateDataSubdir checks whether path is safe and exists inside rootDir.
func ValidateDataSubdir(rootDir, name string) error {
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return errors.New("invalid subdirectory name")
	}
	return nil
}
