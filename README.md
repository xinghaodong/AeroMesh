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
[![CesiumJS](https://img.shields.io/badge/CesiumJS-1.148-6CADDF?logo=cesium&logoColor=white)](https://cesium.com/platform/cesiumjs/)
[![Platform](https://img.shields.io/badge/Platform-Windows%20x64-0078D4)](README.md)
[![License](https://img.shields.io/badge/License-AGPL--3.0-blue)](LICENSE)

</div>

**AeroMesh** 面向**纯内网及本地工作站**测绘场景（**Windows x64 现行可用，Linux / Docker 规划中**）。

主程序与建模引擎（**ODX + Obj2Tiles + PoissonRecon**，直连 ODX 无需 NodeODX）解耦分发，开箱提供多任务队列、硬件算力自适应调度、离线地形切片、本地 Cesium 三维预览、真裁剪导出副本与后台托盘驻留能力。

---

## 主要功能

- **航拍三维重建**
  - 导入航拍照片即可开始重建，内置极速 / 标准 / 精细等方案，支持大场景分块、导入建模范围、仅跑空三及高级引擎参数。
  - 自动估算耗时、内存和硬盘占用；根据本机 CPU / 内存 / 显卡自动分配并发，内存吃紧时会提示开启分块。
- **任务管理**
  - 多任务排队运行，关闭窗口后可在系统托盘继续执行；任务完成或失败发送系统通知；支持实时日志与关键字筛选。
  - 自动识别 3D Tiles、正射影像、DSM / DTM、地形切片、点云和高斯泼溅成果，一键预览或打开目录。
- **三维查看与裁剪**
  - 内置离线三维查看器，可查看倾斜模型、点云、高斯泼溅、正射影像与地形。
  - 支持画框裁剪并导出裁剪后的独立副本（原任务目录保持不变），可裁剪倾斜模型、点云、高斯泼溅以及正射 / 高程数据；支持管理历史裁剪版本。
- **高斯泼溅**
  - 基于空三结果生成高斯泼溅三维瓦片，可在「仅跑空三」完成后自动衔接；支持在线下载或离线导入高斯扩展包。
- **离线与内网部署**
  - 建模引擎与主程序分离，支持清单在线更新或本地压缩包离线导入、多版本切换；可打包无外网的离线版本。
  - 离线地形切片和三维预览无需 Docker，也无需连接外网。
- **桌面体验**
  - 支持关闭到系统托盘、系统通知和单实例运行；更新与安装会校验文件完整性，使用内网 `http://` 清单地址时会提醒确认。

### 开发路线图

- [x] **阶段 1**：便携引擎托管、算力调度、多任务队列与离线三维预览
- [x] **阶段 2**：引擎在线下载、离线导入、版本回滚与精简打包
- [x] **阶段 3**：离线地形切片与正射影像叠加
- [x] **体验升级**：系统托盘、原生通知、界面与交互优化
- [x] **阶段 4**：高级建模参数、大场景分块、资源预估与建模范围导入
- [x] **扩展能力**：三维裁剪、真裁剪导出副本、高斯泼溅与扩展包管理
- [x] **安全加固**：更新校验、单实例运行与任务并发保护
- [ ] **阶段 5**：Linux / Docker 引擎适配与多平台自动构建发布

---

## 工程目录结构

```text
aeromesh/
├── main.go                     # Wails v3 入口、系统托盘与 //go:embed 前端资源
├── singleinstance_*.go         # 单实例互斥锁（Windows 命名互斥体 / 非 Windows flock）
├── app.go                      # 前后端桥接控制器（引擎、队列、预览、地形切片）
├── app_ops.go                  # 应用级操作门与任务子操作登记表
├── app_crop_export.go          # 真裁剪导出副本编排（含 crop_gdal / crop_geometry / crop_history / crop_splat）
├── app_splat.go                # 高斯泼溅生成、扩展包安装与状态管理
├── app_updater.go              # 引擎管理与客户端自检绑定方法
├── openfolder_*.go             # 跨平台打开本地目录（//go:build 条件编译）
├── go.mod / go.sum             # Go 模块依赖声明
├── Taskfile.yml                # Wails v3 构建与任务编排
├── engine-patches/             # 受 Git 管理的 ODX Python 补丁与 Obj2Tiles 差异补丁
├── scripts/
│   ├── package_app.ps1         # 客户端打包与 app-manifest.json 生成脚本
│   ├── package_engine.ps1      # 自动合入补丁、自检、打包引擎与生成 engine-manifest.json
│   └── package_splat_pack.ps1  # 高斯扩展包（Brush + gotiler）打包与 splat-manifest.json 生成
├── docs/                       # 设计文档与安全加固计划（GCP 方案、高斯实验、security-hardening）
├── internal/                   # Go 业务核心包
│   ├── config/                 # 目录布局、config.json 持久化与硬件算力规划
│   ├── engine/                 # 引擎生命周期、环境重定位与进程树托管
│   ├── estimator/              # 耗时、进程峰值内存（含系统提交上限）与磁盘空间预估器
│   ├── meshcrop/               # 倾斜模型真裁剪（源 OBJ 三角面裁剪 + Obj2Tiles 重切）
│   ├── pccrop/                 # 点云真裁剪（LAZ 逐点过滤 + PDAL/Entwine 重建）
│   ├── splat/                  # 高斯泼溅链路（OpenSfM→COLMAP、Brush、gotiler、飞点过滤）
│   ├── nodeodx/                # ODX 参数选项类型与旧接口兼容层
│   ├── tasks/                  # 任务队列持久化、直连 ODX 执行、日志节流、清理与成果扫描
│   ├── updater/                # 清单解析、下载校验与离线解压安装
│   ├── viewer/                 # 本地离线 Cesium、3D Tiles、DOM 与地形服务
│   └── terrain/                # 离线 Quantized-Mesh 地形切片（含内嵌 Python 脚本）
├── frontend/                   # Vue 3 + Vite 8 + Naive UI（多页应用）
│   ├── index.html / viewer.html
│   ├── jsconfig.json           # JS 模块解析配置
│   ├── vite.config.js          # Vite 8 MPA 与 Cesium 静态资源拷贝
│   ├── package.json            # 前端依赖
│   ├── bindings/               # Wails v3 自动生成的 Go <-> JS 绑定（勿手改）
│   └── src/
│       ├── components/         # 顶栏、任务队列、详情面板、抽屉与日志控制台
│       ├── stores/appStore.js  # Pinia 状态与 Wails 事件监听
│       ├── theme/              # 内嵌开源字体配置
│       ├── viewer/             # 独立离线 Cesium 三维预览页
│       └── types/wails.d.ts    # 类型补充声明
├── bin/                        # 构建产物目录
└── build/                      # Wails v3 平台 Taskfile、图标与 Windows 打包配置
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
go vet ./...
go test -count=1 ./...

# 4. 修改/新增 Go 导出方法后，重新生成 frontend/bindings 绑定
wails3 generate bindings -clean=true

# 5. 编译可执行程序（输出至 bin/aeromesh.exe）与打包安装程序（需 NSIS）
wails3 build
wails3 package
```

### 打包便携引擎（维护者使用）

正式版地形切片依赖 `pymartini` 与 `quantized-mesh-encoder`（均提供 `cp312 win_amd64` 预编译 wheel），请在引擎打包源目录提前装入 `venv`：

```powershell
& "<引擎源目录>\odx\venv\Scripts\python.exe" -m pip install --only-binary=:all: pymartini==0.6.0 quantized-mesh-encoder==0.5.0
powershell -NoProfile -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1
```

脚本会排除临时数据与缓存目录，生成精简 `.zip` 及带 SHA-256 的 `dist-engine/engine-manifest.json`。

---

## 开源协议与第三方声明

Copyright (C) 2026 xinghaodong

AeroMesh 采用 **GNU Affero General Public License v3.0（AGPL-3.0）** 开源协议（详见 [LICENSE](LICENSE)），与所调用的 ODX / ODM / NodeODX / Obj2Tiles 建模引擎保持一致。

- 第三方组件与运行库许可证声明详见 [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md)（涵盖 ODX/NodeODX、Obj2Tiles + libktx、PoissonRecon、pymartini、quantized-mesh-encoder、CesiumJS 及 VC++ 运行库）。
- **引擎 AGPL-3.0 对应源码公开方式**：便携引擎包涉及的 ODX Python 修改补丁与关闭 `CETCompat` 重编的 `Obj2Tiles v1.12.0` 差异补丁已随仓库 [`engine-patches/`](engine-patches/) 公开提供。
