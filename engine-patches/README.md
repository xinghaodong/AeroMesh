# AeroMesh 引擎补丁目录 (`engine-patches`)

本目录用于通过 Git 管理 AeroMesh 对 **ODX / OpenDroneMap v3.8.7** 所做的轻量 Python 自定义补丁（总计约 143 KB），避免把近 1 GB 的第三方二进制与 Python `venv` 提交进 Git 仓库，同时保证在任意电脑 `git pull` 后都能修改补丁并重新打包引擎。

## 补丁文件清单

所有文件按底包相对路径存放，打包脚本 `scripts/package_engine.ps1` 会在自检前自动将其同步覆盖到底包目录：

| 补丁路径 | 主要作用 |
| --- | --- |
| `odx/modules/ogctiles.py` | 3D Tiles 切片参数与 KTX2 / 8 层八叉树相关适配 |
| `odx/modules/config.py` | ODX CLI 参数与默认值适配 |
| `odx/modules/mesh.py` | 网格重建相关补丁 |
| `odx/stages/splitmerge.py` | 大场景分块合并，向 `euclidean_merge_dems` 传递 `max_workers=args.max_concurrency` |
| `odx/modules/tiles/tiler.py` | 跳过 2D DEM 静态切片，并开启正射瓦片并行切片 |
| `odx/modules/dem/merge.py` | 支持 `max_workers` 并行 DEM 合并 |
| `odx/stages/openmvs.py` | 主 `DensifyPointCloud` 使用 `-v 1` 输出进度/报错日志 |

## 换电脑 / 修改补丁并重新打包

1. **拉取仓库代码**
   ```powershell
   git pull
   ```
2. **准备引擎底包（二选一）**
   - 直接下载最新 GitHub Release 的 `aeromesh-engine-windows-amd64-*.zip`（推荐，不用提前解压）；
   - 或者将其解压到任意本地目录（如 `D:\AeroMesh\engine-base`）长期复用。
3. **直接修改本目录 `engine-patches/odx/...` 下的 `.py` 文件**，并提交 Git。
4. **运行打包脚本**（需本机安装 7-Zip 用于压包）
   - 方式 A：直接基于下载的底包 zip 打包（自动解压到临时目录并清理，不污染本机运行引擎）
     ```powershell
     powershell -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1 `
       -BaseZip "D:\Downloads\aeromesh-engine-windows-amd64-3.8.7-aeromesh.5.zip" `
       -Version "3.8.7-aeromesh.6"
     ```
   - 方式 B：基于已解压的底包目录打包（若省略 `-SourceRoot`，默认兼容本地 `D:\xuexi\go\stage05-verify\engine-portable`）
     ```powershell
     powershell -ExecutionPolicy Bypass -File .\scripts\package_engine.ps1 `
       -SourceRoot "D:\AeroMesh\engine-base" `
       -Version "3.8.7-aeromesh.6"
     ```
   - 仅校验补丁同步与自检（不压 zip）：追加 `-SelfCheckOnly`。
5. 产物输出在仓库 `dist-engine/` 目录（已被 `.gitignore` 忽略）。上传至新的 GitHub Release `engine-<Version>` 并设为 `Latest` 即可。

## 原生组件与 `venv` 依赖说明

本目录仅覆盖 Python 层补丁；以下组件不随 Git 仓库分发，必要时可在任意具备对应环境的电脑上复现：

- **`Obj2Tiles.exe` + `ktx.dll`**：基于 `OpenDroneMap/Obj2Tiles` 标签 `v1.12.0`（commit `27aa57021942d0175937711ceb05d85611204daa`），在 `Obj2Tiles/Obj2Tiles.csproj` 中增加 `<CETCompat>false</CETCompat>`（补丁见同目录 [`Obj2Tiles-cetcompat.patch`](Obj2Tiles-cetcompat.patch)）后使用 .NET 10 SDK 按 `win-x64.pubxml` 重新发布。
- **`PoissonRecon.exe`**：直接提取自官方 `ODM_Setup_3.6.2.exe`（上游 `mkazhdan/PoissonRecon`）。
- **OpenMVS 等管线可执行文件**：直接来自官方 `ODX_Setup_3.8.7.exe`。
- **`odx/venv` 地形依赖**：`pymartini==0.6.0` 与 `quantized-mesh-encoder==0.5.0`。如需在底包 `venv` 中重装，务必先执行 `--dry-run` 确认不会升级 `numpy`（以免破坏 `rasterio`/`osgeo`）：
  ```powershell
  .\odx\venv\Scripts\python.exe -m pip install --dry-run --only-binary=:all: pymartini==0.6.0 quantized-mesh-encoder==0.5.0
  .\odx\venv\Scripts\python.exe -m pip install --only-binary=:all: pymartini==0.6.0 quantized-mesh-encoder==0.5.0
  ```
