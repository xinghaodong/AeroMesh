// 文件说明：AeroMesh 桌面端程序的入口文件（main 包）。
// 核心职责：通过 //go:embed 把前端打包产物（frontend/dist）嵌入可执行文件，
// 并初始化 Wails 窗口配置、生命周期回调（startup / shutdown）以及绑定给前端 JS 调用的 App 实例。

package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/services/notifications"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var appIcon []byte

func main() {
	notifier := notifications.New()
	appService := NewApp(assets)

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
	})

	mainWindow := wailsApp.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:            "AeroMesh - 实景三维重建工作台",
		Width:            1280,
		Height:           820,
		MinWidth:         980,
		MinHeight:        660,
		BackgroundColour: application.NewRGB(28, 28, 30),
		URL:              "/",
	})

	appService.attachRuntime(wailsApp, mainWindow, notifier)

	if err := wailsApp.Run(); err != nil {
		log.Fatal(err)
	}
}
