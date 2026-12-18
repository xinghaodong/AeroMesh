// 文件说明：AeroMesh 桌面端程序的入口文件（main 包）。
// 核心职责：通过 //go:embed 把前端打包产物（frontend/dist）嵌入可执行文件，
// 并初始化 Wails 窗口配置、生命周期回调（startup / shutdown）以及绑定给前端 JS 调用的 App 实例。

package main

import (
	"embed"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

func main() {
	app := NewApp(assets)

	err := wails.Run(&options.App{
		Title:     "AeroMesh - 实景三维重建工作台",
		Width:     1280,
		Height:    820,
		MinWidth:  980,
		MinHeight: 660,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 28, G: 28, B: 30, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []interface{}{
			app,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}
