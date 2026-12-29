// 文件说明：AeroMesh 桌面端程序的入口文件（main 包）。
// 核心职责：通过 //go:embed 把前端打包产物（frontend/dist）嵌入可执行文件，
// 并初始化 Wails 窗口配置、生命周期回调（startup / shutdown）以及绑定给前端 JS 调用的 App 实例。

package main

import (
	"aeromesh/internal/updater"
	"embed"
	"log"
	"sync/atomic"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
	wailsupdater "github.com/wailsapp/wails/v3/pkg/updater"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var appIcon []byte

func main() {
	instanceLock, ok := acquireSingleInstanceLock()
	if !ok {
		showAlreadyRunningNotice()
		return
	}
	defer instanceLock.Release()

	notifier := notifications.New()
	appService := NewApp(assets)

	var quitting atomic.Bool
	wailsApp := application.New(application.Options{
		Name:        "AeroMesh",
		Description: "AeroMesh - 实景三维重建工作台",
		Icon:        appIcon,
		Services: []application.Service{
			application.NewService(notifier),
			application.NewService(appService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
		ShouldQuit: func() bool {
			quitting.Store(true)
			return true
		},
	})

	mainWindow := wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "AeroMesh - 实景三维重建工作台",
		Width:            1280,
		Height:           820,
		MinWidth:         980,
		MinHeight:        660,
		BackgroundColour: application.NewRGB(28, 28, 30),
		EnableFileDrop:   true,
		URL:              "/",
		 Windows: application.WindowsWindow{
         DisableIcon: true, // 去掉标题栏左上角图标
    	},
	})

	mainWindow.OnWindowEvent(events.Common.WindowFilesDropped, func(e *application.WindowEvent) {
		appService.handleFilesDropped(e.Context().DroppedFiles())
	})

	var trayHintShown atomic.Bool
	mainWindow.RegisterHook(events.Common.WindowClosing, func(e *application.WindowEvent) {
		if quitting.Load() {
			return
		}
		e.Cancel()
		mainWindow.Hide()
		if trayHintShown.CompareAndSwap(false, true) {
			appService.notifyHiddenToTray()
		}
	})

	tray := wailsApp.SystemTray.New()
	tray.SetIcon(appIcon)
	tray.SetTooltip("AeroMesh - 实景三维重建工作台")
	tray.OnClick(func() {
		restoreMainWindow(mainWindow)
	})
	tray.OnDoubleClick(func() {
		restoreMainWindow(mainWindow)
	})

	trayMenu := application.NewMenu()
	trayMenu.Add("显示主窗口").OnClick(func(_ *application.Context) {
		restoreMainWindow(mainWindow)
	})
	trayMenu.AddSeparator()
	trayMenu.Add("退出 AeroMesh").OnClick(func(_ *application.Context) {
		taskCount, terrainCount, installing := appService.activeWorkSummary()
		if taskCount == 0 && terrainCount == 0 && !installing {
			wailsApp.Quit()
			return
		}
		dlg := wailsApp.Dialog.Question().
			SetTitle("确认退出 AeroMesh").
			SetMessage(buildQuitConfirmMessage(taskCount, terrainCount, installing))
		cancelBtn := dlg.AddButton("继续运行").SetAsCancel()
		dlg.AddButton("停止并退出").OnClick(func() {
			wailsApp.Quit()
		})
		dlg.SetDefaultButton(cancelBtn)
		dlg.SetCancelButton(cancelBtn)
		dlg.Show()
	})
	tray.SetMenu(trayMenu)

	appService.attachRuntime(wailsApp, mainWindow, notifier)
	if !updater.OfflineBuild {
		manifestProvider := updater.NewManifestProvider(updater.DefaultAppManifestURL)
		if err := wailsApp.Updater.Init(wailsupdater.Config{
			CurrentVersion: AppVersion,
			Providers:      []wailsupdater.Provider{manifestProvider},
			Window:         wailsupdater.WindowNone,
		}); err != nil {
			log.Printf("warn: updater init failed: %v", err)
		}
		appService.attachAppUpdater(manifestProvider)
	}

	if err := wailsApp.Run(); err != nil {
		log.Fatal(err)
	}
}
