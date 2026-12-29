// 文件说明：引擎压缩包安全解压、校验、探针自检与多版本治理核心模块。
// 核心职责：
// 1. 校验压缩包 SHA-256 与磁盘剩余空间，防止磁盘写满或文件篡改；
// 2. ExtractZipSafe 防 ZipSlip 路径穿越解压（拦截 ../ 恶意路径），并自动剥离顶层单目录包裹；
// 3. 解压到 .staging-* 暂存目录，完成路径重定位与 nodeodx --powercycle 启动探针检查后，原子切换 active.json；
// 4. 提供 ListVersions / ActivateVersion / DeleteVersion 用于版本切换与旧版清理。

package updater

import (
	"aeromesh/internal/engine"
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
)

// InstallOptions controls ZIP verification, extraction, probing, and activation.
type InstallOptions struct {
	EnginesDir      string
	Version         string
	EngineType      string
	SHA256          string
	Notes           string
	UnpackedSize    int64
	SkipHealthProbe bool
	OnProgress      ProgressFunc
}

// InstallResult summarizes a completed engine installation and VC++ runtime check.
type InstallResult struct {
	Version        string `json:"version"`
	Path           string `json:"path"`
	SHA256         string `json:"sha256"`
	VCRedistNeeded bool   `json:"vcRedistNeeded"`
	VCRedistPath   string `json:"vcRedistPath,omitempty"`
}

// VerifySHA256 computes the lowercase hex SHA-256 of filePath and checks it against expectedHex if non-empty.
func VerifySHA256(filePath, expectedHex string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	actual := hex.EncodeToString(h.Sum(nil))
	exp := strings.ToLower(strings.TrimSpace(expectedHex))
	if exp != "" && actual != exp {
		return actual, fmt.Errorf("SHA-256 校验失败：期望 %s，实际 %s", exp, actual)
	}
	return actual, nil
}

const (
	// maxZipEntries 是单个压缩包允许的最大条目数，防止海量小文件拖死解压。
	maxZipEntries = 300000
	// maxZipUncompressedBytes 是解压后总字节上限（远高于正常引擎包，仅拦截 zip 炸弹与异常镜像）。
	maxZipUncompressedBytes int64 = 20 << 30
)

// ExtractZipSafe unpacks zipPath into destDir, rejecting ZipSlip traversal and unwrapping a single common top folder if it holds odx/nodeodx.
func ExtractZipSafe(ctx context.Context, zipPath, destDir string) error {
	return extractZipSafeLimited(ctx, zipPath, destDir, maxZipUncompressedBytes, maxZipEntries)
}

func extractZipSafeLimited(ctx context.Context, zipPath, destDir string, maxBytes int64, maxEntries int) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("打开压缩包失败: %w", err)
	}
	defer r.Close()

	if maxEntries > 0 && len(r.File) > maxEntries {
		return fmt.Errorf("压缩包条目过多（%d 个，上限 %d），已拒绝解压", len(r.File), maxEntries)
	}

	var declaredTotal uint64
	if maxBytes > 0 {
		for _, f := range r.File {
			if f.UncompressedSize64 > uint64(maxBytes) {
				return fmt.Errorf("压缩包内文件解压后过大: %s", f.Name)
			}
			declaredTotal += f.UncompressedSize64
			if declaredTotal > uint64(maxBytes) {
				return fmt.Errorf("压缩包解压后总大小超出上限（%d 字节），已拒绝解压", maxBytes)
			}
		}
	}

	destAbs, err := filepath.Abs(filepath.Clean(destDir))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(destAbs, 0o755); err != nil {
		return err
	}

	stripPrefix := detectSingleRootPrefix(r.File)
	remaining := maxBytes

	for _, f := range r.File {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		norm := filepath.ToSlash(f.Name)
		if strings.Contains(norm, "..") || strings.HasPrefix(norm, "/") {
			return fmt.Errorf("压缩包包含非法路径（拦截 ZipSlip）: %s", f.Name)
		}
		if stripPrefix != "" {
			norm = strings.TrimPrefix(norm, stripPrefix)
		}
		norm = strings.TrimPrefix(norm, "/")
		if norm == "" || norm == "." {
			continue
		}

		target := filepath.Join(destAbs, filepath.FromSlash(norm))
		rel, rerr := filepath.Rel(destAbs, target)
		if rerr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("压缩包路径越界: %s", f.Name)
		}

		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}

		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := copyZipEntry(f, target, &remaining); err != nil {
			return err
		}
	}
	return nil
}

func detectSingleRootPrefix(files []*zip.File) string {
	var top string
	hasNestedRuntime := false
	for _, f := range files {
		p := strings.TrimPrefix(filepath.ToSlash(f.Name), "/")
		if p == "" || p == "." {
			continue
		}
		parts := strings.Split(p, "/")
		if len(parts) < 2 {
			// A top-level file exists -> do not strip.
			return ""
		}
		if top == "" {
			top = parts[0]
		} else if parts[0] != top {
			return ""
		}
		if parts[1] == "odx" || parts[1] == "nodeodx" {
			hasNestedRuntime = true
		}
	}
	if hasNestedRuntime && top != "" {
		return top + "/"
	}
	return ""
}

func copyZipEntry(f *zip.File, target string, remaining *int64) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()

	mode := f.Mode()
	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	var src io.Reader = rc
	if remaining != nil && *remaining >= 0 {
		// 多读 1 字节用于检测实际解压量是否超过上限（防止 zip 头声明大小造假）。
		src = io.LimitReader(rc, *remaining+1)
	}
	written, copyErr := io.Copy(out, src)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	if remaining != nil && *remaining >= 0 {
		if written > *remaining {
			return fmt.Errorf("压缩包实际解压大小超出上限，已中止: %s", f.Name)
		}
		*remaining -= written
	}
	return closeErr
}

// InstallFromZip verifies, unpacks into <EnginesDir>/<version>, relocates Python venv paths, probes health, and switches active.json.
func InstallFromZip(ctx context.Context, zipPath string, opts InstallOptions) (InstallResult, error) {
	enginesDir := filepath.Clean(strings.TrimSpace(opts.EnginesDir))
	ver, verr := validVersionName(opts.Version)
	if enginesDir == "" {
		return InstallResult{}, errors.New("引擎目录与版本号不能为空")
	}
	if verr != nil {
		return InstallResult{}, verr
	}
	if opts.EngineType == "" {
		opts.EngineType = "odx"
	}

	emit := func(phase, msg string, pct float64) {
		if opts.OnProgress != nil {
			opts.OnProgress(DownloadProgress{
				Phase:   phase,
				Version: ver,
				Percent: pct,
				Message: msg,
			})
		}
	}

	reqSpace := opts.UnpackedSize
	if reqSpace <= 0 {
		reqSpace = 2 * 1024 * 1024 * 1024
	} else {
		reqSpace = int64(float64(reqSpace) * 1.5)
	}
	if err := CheckDiskSpace(enginesDir, reqSpace); err != nil {
		return InstallResult{}, err
	}

	emit("verifying", "正在校验 SHA-256...", 100)
	actualSHA, err := VerifySHA256(zipPath, opts.SHA256)
	if err != nil {
		return InstallResult{}, err
	}

	if err := os.MkdirAll(enginesDir, 0o755); err != nil {
		return InstallResult{}, err
	}

	stagingDir := filepath.Join(enginesDir, fmt.Sprintf(".staging-%s-%d", ver, time.Now().UnixNano()))
	defer os.RemoveAll(stagingDir)

	emit("extracting", "正在安全解压便携引擎包...", 100)
	if err := ExtractZipSafe(ctx, zipPath, stagingDir); err != nil {
		return InstallResult{}, err
	}

	odxDir, nodeodxDir, err := engine.ValidatePortableEngineRoot(stagingDir)
	if err != nil {
		return InstallResult{}, fmt.Errorf("引擎包结构校验失败: %w", err)
	}

	finalDir := filepath.Join(enginesDir, ver)
	backupDir := ""
	if _, statErr := os.Stat(finalDir); statErr == nil {
		backupDir = finalDir + fmt.Sprintf(".bak-%d", time.Now().UnixNano())
		if rerr := os.Rename(finalDir, backupDir); rerr != nil {
			return InstallResult{}, fmt.Errorf("备份旧目录失败: %w", rerr)
		}
	}

	rollback := func() {
		engine.DetachWorkspaceJunctions(filepath.Join(finalDir, "nodeodx"))
		_ = os.RemoveAll(finalDir)
		if backupDir != "" {
			_ = os.Rename(backupDir, finalDir)
		}
	}

	if err := os.Rename(stagingDir, finalDir); err != nil {
		rollback()
		return InstallResult{}, fmt.Errorf("写入版本目录失败: %w", err)
	}

	odxDir = filepath.Join(finalDir, "odx")
	nodeodxDir = filepath.Join(finalDir, "nodeodx")
	if err := engine.RelocateODXVenv(odxDir); err != nil {
		rollback()
		return InstallResult{}, fmt.Errorf("路径重定位失败: %w", err)
	}
	// Legacy packages that still include nodeodx/ expect data/ and tmp/ directories to exist.
	if info, serr := os.Stat(nodeodxDir); serr == nil && info.IsDir() {
		for _, sub := range []string{"data", "tmp"} {
			if merr := os.MkdirAll(filepath.Join(nodeodxDir, sub), 0o755); merr != nil {
				rollback()
				return InstallResult{}, fmt.Errorf("初始化运行时目录失败: %w", merr)
			}
		}
	}

	meta := engine.InstalledVersion{
		Version:     ver,
		EngineType:  opts.EngineType,
		SHA256:      actualSHA,
		Notes:       opts.Notes,
		InstalledAt: time.Now().UnixMilli(),
		Path:        finalDir,
	}
	if rawMeta, merr := json.MarshalIndent(meta, "", "  "); merr == nil {
		_ = os.WriteFile(filepath.Join(finalDir, "engine.json"), rawMeta, 0o644)
	}

	if !opts.SkipHealthProbe {
		emit("probing", "正在进行引擎健康探活...", 100)
		if perr := probeODXRuntime(ctx, odxDir, finalDir); perr != nil {
			rollback()
			return InstallResult{}, fmt.Errorf("引擎启动探活失败，已回滚并保留原版本: %w", perr)
		}
	}

	ptr, _ := engine.LoadActivePointer(enginesDir)
	cleanVer := ver
	if ptr.Current != "" && ptr.Current != cleanVer {
		if _, _, verr := engine.ValidatePortableEngineRoot(filepath.Join(enginesDir, ptr.Current)); verr == nil {
			ptr.Previous = ptr.Current
		}
	}
	ptr.Current = cleanVer
	if err := engine.SaveActivePointer(enginesDir, ptr); err != nil {
		rollback()
		return InstallResult{}, fmt.Errorf("切换 active.json 失败: %w", err)
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}

	vcMissing, vcPath := CheckVCRedistMissing(finalDir)
	emit("done", "引擎安装并切换成功", 100)
	return InstallResult{
		Version:        cleanVer,
		Path:           finalDir,
		SHA256:         actualSHA,
		VCRedistNeeded: vcMissing,
		VCRedistPath:   vcPath,
	}, nil
}

func probeODXRuntime(ctx context.Context, odxDir, tempRoot string) error {
	probeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()

	// Check Obj2Tiles --help on Windows first so CETCompat crashes fail immediately on install.
	if runtime.GOOS == "windows" {
		objExe := filepath.Join(odxDir, "SuperBuild", "install", "bin", "Obj2Tiles.exe")
		objCmd := exec.CommandContext(probeCtx, objExe, "--help")
		objCmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		if out, err := objCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("Obj2Tiles 探活失败: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	pyExe := engine.ResolveODXPython(odxDir)
	env, err := engine.BuildODXEnv(odxDir, filepath.Join(tempRoot, ".probe-tmp"), 0)
	defer os.RemoveAll(filepath.Join(tempRoot, ".probe-tmp"))
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(probeCtx, pyExe, "-X", "utf8", "-c", "import sys; sys.path.insert(0, sys.argv[1]); import modules.config; print('ok')", odxDir)
	cmd.Env = env
	if runtime.GOOS == "windows" {
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("ODX Python 运行时探活失败: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ListVersions inspects installed version subdirectories inside enginesDir.
func ListVersions(enginesDir string) []engine.InstalledVersion {
	cleanDir := filepath.Clean(enginesDir)
	ptr, _ := engine.LoadActivePointer(cleanDir)

	entries, err := os.ReadDir(cleanDir)
	if err != nil {
		return nil
	}

	out := make([]engine.InstalledVersion, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		vDir := filepath.Join(cleanDir, e.Name())
		if _, _, verr := engine.ValidatePortableEngineRoot(vDir); verr != nil {
			continue
		}
		item := engine.InstalledVersion{
			Version:    e.Name(),
			EngineType: "odx",
			Path:       vDir,
			IsActive:   e.Name() == ptr.Current,
			IsPrevious: e.Name() == ptr.Previous,
			SizeBytes:  dirSizeBytes(vDir),
		}
		if raw, rerr := os.ReadFile(filepath.Join(vDir, "engine.json")); rerr == nil {
			var saved engine.InstalledVersion
			if json.Unmarshal(raw, &saved) == nil {
				if saved.EngineType != "" {
					item.EngineType = saved.EngineType
				}
				item.SHA256 = saved.SHA256
				item.Notes = saved.Notes
				item.InstalledAt = saved.InstalledAt
			}
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsActive != out[j].IsActive {
			return out[i].IsActive
		}
		if out[i].InstalledAt != out[j].InstalledAt {
			return out[i].InstalledAt > out[j].InstalledAt
		}
		return out[i].Version > out[j].Version
	})
	return out
}

// ActivateVersion switches active.json Current to version after validating its runtime and relocating paths.
func ActivateVersion(enginesDir, version string) error {
	cleanDir := filepath.Clean(enginesDir)
	ver, err := validVersionName(version)
	if err != nil {
		return err
	}
	targetDir := filepath.Join(cleanDir, ver)

	odxDir, _, err := engine.ValidatePortableEngineRoot(targetDir)
	if err != nil {
		return err
	}
	if err := engine.RelocateODXVenv(odxDir); err != nil {
		return err
	}

	ptr, _ := engine.LoadActivePointer(cleanDir)
	if ptr.Current != "" && ptr.Current != ver {
		ptr.Previous = ptr.Current
	}
	ptr.Current = ver
	return engine.SaveActivePointer(cleanDir, ptr)
}

// DeleteVersion removes an inactive installed engine version from disk to free space.
func DeleteVersion(enginesDir, version string) error {
	cleanDir := filepath.Clean(enginesDir)
	ver, err := validVersionName(version)
	if err != nil {
		return err
	}

	ptr, _ := engine.LoadActivePointer(cleanDir)
	if ptr.Current == ver {
		return errors.New("不能删除当前正在使用的引擎版本")
	}
	targetDir := filepath.Join(cleanDir, ver)
	// Always detach workspace NTFS junctions/symlinks before removing an old engine folder.
	engine.DetachWorkspaceJunctions(filepath.Join(targetDir, "nodeodx"))
	if err := os.RemoveAll(targetDir); err != nil {
		return err
	}
	if ptr.Previous == ver {
		ptr.Previous = ""
		_ = engine.SaveActivePointer(cleanDir, ptr)
	}
	return nil
}

// validVersionName 校验版本号可作为 enginesDir 下的单级安全目录名。
func validVersionName(v string) (string, error) {
	clean := strings.TrimSpace(v)
	if !engine.IsValidVersionName(clean) {
		return "", engine.ErrInvalidVersionName
	}
	return clean, nil
}

func dirSizeBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, ierr := d.Info(); ierr == nil {
			total += info.Size()
		}
		return nil
	})
	return total
}
