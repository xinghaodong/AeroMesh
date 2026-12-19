<div align="center">

# AeroMesh（实景三维重建桌面工作台）

**基于 Go + Wails v3 + Vue 3 + Vite 8 + Naive UI + CesiumJS 构建的无人机实景三维重建桌面端**

[简体中文](README.md) | [English](README_EN.md)

[![Go](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Wails](https://img.shields.io/badge/Wails-v3.1-DF0000?logo=wails&logoColor=white)](https://v3.wails.io/)
[![Vue](https://img.shields.io/badge/Vue-3.5-4FC08D?logo=vuedotjs&logoColor=white)](https://vuejs.org/)
[![Vite](https://img.shields.io/badge/Vite-8-646CFF?logo=vite&logoColor=white)](https://vite.dev/)
[![Pinia](https://img.shields.io/badge/Pinia-3.x-FFD859?logo=pinia&logoColor=black)](https://pinia.vuejs.org/)
[![Naive UI](https://img.shields.io/badge/Naive%20UI-2.x-18A058)](https://www.naiveui.com/)
[![CesiumJS](https://img.shields.io/badge/CesiumJS-1.127-6CADDF?logo=cesium&logoColor=white)](https://cesium.com/platform/cesiumjs/)
[![Platform](https://img.shields.io/badge/Platform-Windows%20x64-0078D4)](README.md)
[![License](https://img.shields.io/badge/License-AGPL--3.0-blue)](LICENSE)

</div>

**AeroMesh** 面向**纯内网、无公网环境及本地高性能工作站**测绘作业场景（**Windows x64 现行可用，Linux / Docker 规划中**）。

客户端主程序与重型建模引擎运行时（**ODX / NodeODX + Obj2Tiles + PoissonRecon**）完全解耦：支持硬件算力自适应调度、多任务持久化排队、离线 Cesium 3D Tiles（KTX2）预览、HTTP `Range` 断点续传下载引擎与内网 `.zip` 离线导入。

---

## 核心特性

- **引擎解耦治理与内网离线支持**
  - **目录严格隔离**：`AppDir`（主程序）、`ConfigDir`（`config.json`）、`EnginesDir`（便携引擎目录）、`WorkDir`（`data` 与 `tmp`，Windows 下通过 NTFS Junction 自动挂载）。
  - **在线断点下载与安全核验**：支持 HTTP `Range` 断点续传（含 GitHub Releases `302` 预签名链接过期自动重连）、SHA-256 校验、防 ZipSlip 路径穿越解压与 `nodeodx --powercycle` 启动探针。
  - **多版本切换与自动回滚**：通过 `active.json` 维护 `Current` / `Previous` 版本指针，当前版本启动异常时自动回滚至上一可用版本；同时支持本地 `.zip` 一键离线导入。
- **算力自适应调度与持久化队列**
  - **硬件自动规划**（`internal/config/planner.go`）：自动探测宿主机 CPU 逻辑线程数与物理内存，动态计算安全并发数（`-q`）、单任务线程上限（默认封顶 24 核防爆内存）与 KTX2 压制线程。
  - **多任务排队与防休眠**：持久化保存 `tasks.json`，采用后台串行上传工人防止并发传图打满磁盘 I/O；运行期间自动调用系统接口防止休眠中断，自动识别 `3D Tiles (KTX2)`、`DSM`、`DTM`、`正射 DOM` 成品。
  - **进程树级联清理**：Windows 使用 Win32 Job Object、Linux 使用进程组托管，停止引擎或退出软件时绝不残留孤儿后台计算进程。
- **本地离线 Cesium 三维预览**
  - 仅监听 `127.0.0.1` 回环地址，采用会话随机 Token 鉴权与目录穿越拦截（`internal/viewer`），完全离线加载内置 CesiumJS、`basis_transcoder.wasm` 与本地倾斜模型。

### 开发路线图

- [x] **阶段 1**：便携引擎解耦托管、硬件算力调度、多任务排队与本地离线 Cesium 3D Tiles 预览
- [x] **阶段 2**：清单校验（`engine-manifest.json`）、`Range` 断点下载、SHA-256 核验、版本回滚、内网 `.zip` 离线导入与精简打包脚本
- [ ] **阶段 3**：原生 `ctb-tile` 地形切片管线（`internal/terrain`）
- [ ] **阶段 4**：高级 ODX 建模参数抽屉
- [ ] **阶段 5**：Linux / Docker 引擎适配与 CI/CD 多平台自动化构建发布

---

## 标准工程目录架构

```text
aeromesh/
├── main.go                     # Wails 窗口入口与 //go:embed 前端资源打包
├── app.go                      # 前后端桥接主控制器（引擎启停、队列、预览）
├── app_updater.go              # 引擎管理抽屉 Wails 绑定方法（下载/导入/回滚/自检）
├── openfolder_*.go             # 跨平台打开本地文件夹实现（//go:build 条件编译）
├── go.mod / go.sum             # Go 模块依赖声明与加密校验锁文件
├── Taskfile.yml                # Wails v3 构建与任务编排配置
├── scripts/
│   └── package_engine.ps1      # 精简引擎打包与 engine-manifest.json 清单生成脚本
├── internal/                   # Go 私有业务包（核心业务逻辑全部下沉于此）
│   ├── config/                 # 目录三分离、config.json 持久化与硬件算力规划
│   ├── engine/                 # 引擎生命周期、Python 环境重定位、Job Object 托管
│   ├── nodeodx/                # NodeODX 全部 8 个 HTTP 生命周期接口客户端
│   ├── tasks/                  # tasks.json 队列、串行上传工人、日志与成品自动扫描
│   ├── updater/                # 清单解析、断点下载、SHA-256 核验与防 ZipSlip 安装器
│   ├── viewer/                 # 127.0.0.1 Token 鉴权离线 Cesium 与 3D Tiles 静态服
│   └── terrain/                # 阶段 3 预留：DEM 与 ctb-tile 地形切片管线
├── frontend/                   # 纯 JS + Vue 3 + Vite 8 + Naive UI（多页应用）
│   ├── index.html / viewer.html
│   ├── jsconfig.json           # JS 模块解析与 Wails 类型检查配置
│   ├── vite.config.js          # Vite 8 MPA + NaiveUI 按需引入 + Cesium 资源拷贝
│   ├── package.json            # vue 3 / vite 8 / naive-ui / pinia / cesium
│   ├── bindings/               # Wails v3 自动生成的 Go <-> JS 绑定代码（禁止手改）
│   └── src/
│       ├── components/         # TopBar、队列侧栏、任务详情、各功能抽屉与可拖拽终端
│       ├── stores/appStore.js  # Pinia 全局状态与 Wails 运行时事件监听
│       ├── viewer/             # 独立离线 CesiumJS 三维预览页
│       └── types/wails.d.ts    # window.go / window.runtime 全局类型补充
├── bin/                        # 编译生成的生产可执行文件与安装包
└── build/                      # Wails v3 平台 Taskfile、应用图标与 Windows 打包清单
```

---

## 本地开发与构建

### 环境要求

- **平台现状**：**Windows x64 现行可用**（引擎打包与 Python 环境重定位目前仅实现 Windows）；**Linux / Docker 规划中**，暂未提供对应便携引擎包。
- **Go** `1.26+`（开发验证环境为 `1.27.5`）
- **Node.js** `20+` 与 npm
- **Wails CLI** `v3`（`go install github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0`）
- Windows 需自带 WebView2；Linux（规划中）需安装 `webkit2gtk`

### 常用命令

```bash
# 1. 检查本地 Wails v3 环境与依赖
wails3 doctor

# 2. 热更新调试（同时启动 Go 后端与 Vite 8 前端）
wails3 dev

# 3. 运行 Go 静态检查与单元测试
go vet ./internal/...
go test -v -count=1 ./internal/...

# 4. 修改/新增了 Go 导出方法后，重新生成 frontend/bindings 绑定
wails3 generate bindings -clean=true

# 5. 编译生产可执行程序（输出到 bin/aeromesh.exe）与打包安装程序
wails3 build
wails3 package
```

### 打出精简引擎离线包（维护者使用）

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1
```

脚本会自动排除 `nodeodx/data`、`nodeodx/tmp`、`nodeodx/tests` 与 `__pycache__`，打成干净的 `.zip` 并写出带 SHA-256 的 `dist-engine/engine-manifest.json`。

---

## 开源协议

Copyright (C) 2026 xinghaodong

AeroMesh 采用 **GNU Affero General Public License v3.0（AGPL-3.0）** 开源协议（详见 [LICENSE](LICENSE)），与所调用的 ODX / ODM 建模引擎保持一致。
