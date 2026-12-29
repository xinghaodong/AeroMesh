// 文件说明：App 结构体的更新与引擎管理方法扩展文件（与 app.go 同属 main 包，按职责拆文件组织）。
// 核心职责：给前端「引擎管理抽屉」提供文件选择器、在线清单拉取、HTTP 断点下载、
// 离线 .zip 导入、版本列表与切换删除、VC++ 运行库安装引导及客户端自更新检查等 Wails 绑定方法。

package main

import (
	"aeromesh/internal/config"
	"aeromesh/internal/engine"
	"aeromesh/internal/updater"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// BrowseArchiveFile opens an OS file dialog filtered for local engine archives (.zip).
func (a *App) BrowseArchiveFile(title, defaultDir string) (string, error) {
	if a.wailsApp == nil {
		return "", errors.New("app context not ready")
	}
	dlg := a.wailsApp.Dialog.OpenFile().
		CanChooseFiles(true).
		CanChooseDirectories(false).
		AddFilter("引擎压缩包 (*.zip)", "*.zip")
	if title != "" {
		dlg.SetTitle(title)
	}
	if defaultDir != "" {
		dlg.SetDirectory(defaultDir)
	}
	if a.mainWindow != nil {
		dlg.AttachToWindow(a.mainWindow)
	}
	return dlg.PromptForSingleSelection()
}

// GetEngineVersions lists all installed portable engine versions inside EnginesDir.
func (a *App) GetEngineVersions() []engine.InstalledVersion {
	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	a.mu.Unlock()
	return updater.ListVersions(enginesDir)
}

// FetchEngineManifest retrieves and validates a remote engine-manifest.json.
func (a *App) FetchEngineManifest(manifestURL string) (updater.EngineManifest, error) {
	return updater.FetchEngineManifest(context.Background(), manifestURL)
}

// StartEngineOnlineInstall downloads an engine archive with Range resume, checks SHA-256, unpacks, probes, and activates it.
func (a *App) StartEngineOnlineInstall(manifestURL string) error {
	release := a.beginSharedOp()
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	manifest, err := updater.FetchEngineManifest(context.Background(), manifestURL)
	if err != nil {
		return fmt.Errorf("读取引擎清单失败: %w", err)
	}
	if len(manifest.URLs) == 0 {
		return errors.New("引擎清单未提供任何下载地址")
	}
	if !engine.IsValidVersionName(manifest.Version) {
		return errors.New("引擎清单版本号非法")
	}

	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	if a.installCancel != nil {
		a.mu.Unlock()
		return errors.New("已有引擎下载或安装任务正在进行中")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.installCancel = cancel
	a.mu.Unlock()

	handedOff = true
	go func() {
		defer release()
		defer func() {
			cancel()
			a.mu.Lock()
			a.installCancel = nil
			a.mu.Unlock()
		}()

		reqSpace := manifest.Size + int64(float64(maxInt64(manifest.UnpackedSize, 1200*1024*1024))*1.8)
		if serr := updater.CheckDiskSpace(enginesDir, reqSpace); serr != nil {
			a.emitEvent("updater:error", serr.Error())
			return
		}

		dlPath := filepath.Join(enginesDir, ".downloads", fmt.Sprintf("engine-%s.zip", manifest.Version))
		derr := updater.DownloadWithResume(ctx, manifest.Version, manifest.URLs, dlPath, manifest.Size, func(p updater.DownloadProgress) {
			a.emitEvent("updater:progress", p)
		})
		if derr != nil {
			if errors.Is(derr, context.Canceled) {
				a.emitEvent("updater:progress", updater.DownloadProgress{Phase: "canceled", Version: manifest.Version, Message: "已暂停下载，下次可断点续传"})
				return
			}
			a.emitEvent("updater:error", derr.Error())
			return
		}

		res, ierr := updater.InstallFromZip(ctx, dlPath, updater.InstallOptions{
			EnginesDir:   enginesDir,
			Version:      manifest.Version,
			EngineType:   manifest.EngineType,
			SHA256:       manifest.SHA256,
			Notes:        manifest.Notes,
			UnpackedSize: manifest.UnpackedSize,
			OnProgress: func(p updater.DownloadProgress) {
				a.emitEvent("updater:progress", p)
			},
		})
		if ierr != nil {
			// 若 cached zip 校验失败，清理损坏的缓存文件避免下次继续命中
			if strings.Contains(ierr.Error(), "SHA-256") {
				_ = os.Remove(dlPath)
			}
			a.emitEvent("updater:error", ierr.Error())
			return
		}
		_ = os.Remove(dlPath)
		a.emitEvent("updater:done", res)
	}()

	return nil
}

// CancelEngineInstall aborts the active online download while keeping .part for future resume.
func (a *App) CancelEngineInstall() {
	a.mu.Lock()
	cancel := a.installCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ImportLocalEngineZip installs an offline .zip engine bundle, verifying adjacent manifest SHA-256 when available.
func (a *App) ImportLocalEngineZip(zipPath string) (updater.InstallResult, error) {
	release := a.beginSharedOp()
	defer release()
	cleanZip := filepath.Clean(strings.TrimSpace(zipPath))
	if cleanZip == "" || !filepath.IsAbs(cleanZip) {
		return updater.InstallResult{}, errors.New("请选择有效的本地引擎 .zip 文件")
	}
	info, err := os.Stat(cleanZip)
	if err != nil || info.IsDir() {
		return updater.InstallResult{}, errors.New("所选本地引擎压缩包不存在")
	}

	version, expectedSHA, notes, engType, unpackedSize := resolveOfflineZipManifest(cleanZip)

	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	a.mu.Unlock()

	res, err := updater.InstallFromZip(context.Background(), cleanZip, updater.InstallOptions{
		EnginesDir:   enginesDir,
		Version:      version,
		EngineType:   engType,
		SHA256:       expectedSHA,
		Notes:        notes,
		UnpackedSize: unpackedSize,
		OnProgress: func(p updater.DownloadProgress) {
			a.emitEvent("updater:progress", p)
		},
	})
	if err != nil {
		a.emitEvent("updater:error", err.Error())
		return res, err
	}
	if !a.hasActiveModelingTasks() {
		_ = a.backend.Stop()
		a.ensureEngineReady()
	}
	a.emitEvent("updater:done", res)
	return res, nil
}

// SwitchEngineVersion switches active.json to another installed version and refreshes the direct engine state.
func (a *App) SwitchEngineVersion(version string) (AppOverview, error) {
	release := a.beginSharedOp()
	defer release()
	if a.hasActiveModelingTasks() {
		return a.GetOverview(), errors.New("当前有建模任务正在运行，请等待完成后再切换版本")
	}
	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	a.mu.Unlock()

	if err := updater.ActivateVersion(enginesDir, version); err != nil {
		return a.GetOverview(), err
	}
	_ = config.EnsureWorkspaceDirs(a.paths)
	_ = a.backend.Stop()
	a.ensureEngineReady()
	return a.GetOverview(), nil
}

// DeleteEngineVersion removes an inactive installed engine version to reclaim disk space.
func (a *App) DeleteEngineVersion(version string) ([]engine.InstalledVersion, error) {
	release := a.beginSharedOp()
	defer release()
	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	a.mu.Unlock()

	if err := updater.DeleteVersion(enginesDir, version); err != nil {
		return updater.ListVersions(enginesDir), err
	}
	return updater.ListVersions(enginesDir), nil
}

// CheckAppUpdate performs a non-blocking read-only check against app-manifest.json.
func (a *App) CheckAppUpdate(manifestURL string) updater.AppUpdateCheck {
	targetURL := strings.TrimSpace(manifestURL)
	if targetURL == "" {
		targetURL = updater.DefaultAppManifestURL
	}
	if targetURL == "" {
		return updater.AppUpdateCheck{
			CurrentVersion: AppVersion,
			OfflineOrError: "当前为离线发行版，已禁用在线更新检查",
		}
	}
	a.mu.Lock()
	provider := a.appUpdaterProvider
	a.mu.Unlock()
	if provider != nil {
		provider.SetManifestURL(targetURL)
	}
	return updater.FetchAppManifest(context.Background(), AppVersion, targetURL)
}

// StartAppSelfUpdate downloads, verifies (SHA-256), stages the update via Wails v3
// built-in app.Updater, and restarts the app using helper-mode atomic swap.
func (a *App) StartAppSelfUpdate(manifestURL string) error {
	release := a.beginSharedOp()
	handedOff := false
	defer func() {
		if !handedOff {
			release()
		}
	}()
	taskCount, terrainCount, installing := a.activeWorkSummary()
	if taskCount > 0 || terrainCount > 0 || installing {
		return errors.New("当前仍有运行中的任务或引擎安装，请等待完成后再更新客户端")
	}

	a.mu.Lock()
	wailsApp := a.wailsApp
	provider := a.appUpdaterProvider
	if a.appUpdateCancel != nil {
		a.mu.Unlock()
		return errors.New("客户端更新正在进行中")
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.appUpdateCancel = cancel
	a.mu.Unlock()

	if wailsApp == nil || provider == nil {
		cancel()
		a.clearAppUpdateCancel()
		return errors.New("客户端自动更新器尚未初始化")
	}

	provider.SetManifestURL(manifestURL)

	handedOff = true
	go func() {
		defer release()
		defer a.clearAppUpdateCancel()
		defer cancel()

		rel, err := wailsApp.Updater.Check(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				a.emitEvent("app-update:canceled", "已取消客户端更新")
				return
			}
			a.emitEvent("app-update:error", err.Error())
			return
		}
		if rel == nil {
			a.emitEvent("app-update:error", "当前已是最新版本")
			return
		}
		if err := wailsApp.Updater.DownloadAndInstall(ctx); err != nil {
			if errors.Is(err, context.Canceled) {
				a.emitEvent("app-update:canceled", "已取消下载更新")
				return
			}
			a.emitEvent("app-update:error", err.Error())
			return
		}
		if err := wailsApp.Updater.Restart(ctx); err != nil {
			a.emitEvent("app-update:error", fmt.Sprintf("自动重启替换失败：%v", err))
			return
		}
	}()

	return nil
}

// CancelAppSelfUpdate cancels an active in-app update download.
func (a *App) CancelAppSelfUpdate() {
	a.mu.Lock()
	cancel := a.appUpdateCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (a *App) clearAppUpdateCancel() {
	a.mu.Lock()
	a.appUpdateCancel = nil
	a.mu.Unlock()
}

// InstallVCRedist runs bundled vc_redist.x64.exe passively when System32 lacks required VC++/OpenMP DLLs.
func (a *App) InstallVCRedist(installerPath string) error {
	raw := strings.TrimSpace(installerPath)
	if raw == "" {
		return errors.New("未找到 vc_redist 安装程序")
	}
	a.mu.Lock()
	enginesDir := a.cfg.EnginesDir
	a.mu.Unlock()
	if strings.TrimSpace(enginesDir) == "" {
		return errors.New("引擎目录尚未配置")
	}
	enginesAbs, err := filepath.Abs(filepath.Clean(enginesDir))
	if err != nil {
		return fmt.Errorf("无法解析引擎目录: %w", err)
	}
	cleanAbs, err := filepath.Abs(filepath.Clean(raw))
	if err != nil {
		return fmt.Errorf("无法解析 VC++ 运行库路径: %w", err)
	}
	rel, err := filepath.Rel(enginesAbs, cleanAbs)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return errors.New("仅允许运行引擎目录内打包的 redist/vc_redist.x64.exe")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || !engine.IsValidVersionName(parts[0]) || !strings.EqualFold(parts[1], "redist") || !strings.EqualFold(parts[2], "vc_redist.x64.exe") {
		return errors.New("仅允许运行引擎目录内打包的 redist/vc_redist.x64.exe")
	}
	info, serr := os.Stat(cleanAbs)
	if serr != nil || info.IsDir() {
		return errors.New("未找到 vc_redist 安装程序")
	}
	cmd := exec.Command(cleanAbs, "/install", "/passive", "/norestart")
	return cmd.Run()
}

func resolveOfflineZipManifest(cleanZip string) (version, expectedSHA, notes, engType string, unpackedSize int64) {
	zipBase := filepath.Base(cleanZip)
	version = inferVersionFromZipName(zipBase)

	// Per-archive companion manifests always belong to this specific zip.
	for _, cand := range []string{
		cleanZip + ".manifest.json",
		strings.TrimSuffix(cleanZip, filepath.Ext(cleanZip)) + ".manifest.json",
	} {
		if m, merr := updater.ReadEngineManifestFile(cand); merr == nil {
			if m.Version != "" {
				version = m.Version
			}
			return version, m.SHA256, m.Notes, m.EngineType, m.UnpackedSize
		}
	}

	// Directory-level engine-manifest.json may point to a different build when multiple zips coexist.
	dirManifest := filepath.Join(filepath.Dir(cleanZip), "engine-manifest.json")
	if m, merr := updater.ReadEngineManifestFile(dirManifest); merr == nil && manifestMatchesZip(m, zipBase) {
		if m.Version != "" {
			version = m.Version
		}
		return version, m.SHA256, m.Notes, m.EngineType, m.UnpackedSize
	}
	return version, "", "", "", 0
}

func manifestMatchesZip(m updater.EngineManifest, zipBase string) bool {
	cleanBase := strings.ToLower(strings.TrimSpace(zipBase))
	if cleanBase == "" {
		return false
	}
	for _, rawURL := range m.URLs {
		u := strings.TrimSpace(rawURL)
		if idx := strings.IndexAny(u, "?#"); idx >= 0 {
			u = u[:idx]
		}
		if strings.EqualFold(path.Base(u), cleanBase) {
			return true
		}
	}
	ver := strings.ToLower(strings.TrimSpace(m.Version))
	if ver == "" {
		return false
	}
	stem := strings.TrimSuffix(cleanBase, strings.ToLower(filepath.Ext(cleanBase)))
	return stem == ver || strings.HasSuffix(stem, "-"+ver) || strings.HasSuffix(stem, "_"+ver)
}

func inferVersionFromZipName(zipBase string) string {
	stem := strings.TrimSuffix(zipBase, filepath.Ext(zipBase))
	for _, prefix := range []string{
		"aeromesh-engine-windows-amd64-",
		"aeromesh-engine-windows-arm64-",
		"aeromesh-engine-linux-amd64-",
		"aeromesh-engine-darwin-arm64-",
		"aeromesh-engine-darwin-amd64-",
	} {
		if len(stem) > len(prefix) && strings.EqualFold(stem[:len(prefix)], prefix) {
			return stem[len(prefix):]
		}
	}
	return stem
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
