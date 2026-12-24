# AeroMesh 高斯泼溅可行性审核与实测报告（2026-12-24）

> **定位声明**：高斯泼溅定位为**可视化展示层，不可量测、非测绘成果**。如立项集成，界面与文档必须显式标注。

## 1. 测试环境与基线

- **仓库基线**：`AeroMesh` `b0e4101`（现行引擎 `3.8.7-aeromesh.5`，根目录 `LICENSE` 为 `AGPL-3.0`）
- **GPU / 驱动**：`NVIDIA GeForce RTX 3060` / 12,288 MiB / `compute_cap 8.6` / Driver `595.97`（`32.0.15.9597`）
- **内存 / 系统**：31.8 GB RAM / Windows（PowerShell 5.1）
- **磁盘剩余**：`C:` 40.7 GB、`D:` 89.3 GB、`E:` 112.5 GB
- **本机编译链状态**：Windows 侧未安装 `cmake` / `nvcc` / `cl` / `msbuild` / `ninja` / `winget` / CUDA Toolkit / Visual Studio；存在 WSL2（`Ubuntu-22.04`）与 `docker.cmd`
- **前端 Cesium 版本**：`frontend/package.json` 声明 `^1.127.0`，本地 `node_modules` 实际安装 **`1.148.1`**
- **实测工具**：`ArthurBrussee/brush` **`v0.3.0`**（2025-09-14，`Apache-2.0`，Windows 单文件 `brush_app.exe` 151.40 MB，零外部 DLL，Rust + WebGPU + Burn）

---

## 2. 现有航拍数据倾角核查

| 数据集 | 航拍张数 | 实测倾角 | 结论 |
| :--- | :---: | :--- | :--- |
| `b5d48088`（演示集） | 18 | 偏离垂直 `0.3° ~ 1.8°`（中位数 `1.4°`，`>20°` 占比 `0.0%`） | 纯俯视 |
| `d68a7a77`（航线 1） | 463 | 偏离垂直 `0.3° ~ 0.7°`；EXIF `GimbalPitchDegree = -90.0°` | 纯俯视 |
| `平遥上行建模航线2` | 511 | EXIF 抽样 `GimbalPitchDegree = -90.0°` | 纯俯视 |

> 当前本地三批数据均为纯正射俯视航线，**没有倾斜/环绕航拍样本**；因此补充了公开 360° 环绕数据集 `tandt/truck` 做对照实验。

---

## 3. 实验一：18 张纯俯视演示集（`b5d48088` 无畸变）

- **数据准备**：直接读取 `opensfm/undistorted/reconstruction.json` 与 `undistorted/images/*.tif`（`4000×2250`，去畸变后为纯 `perspective`），转存为 COLMAP `sparse/0/{cameras,images,points3D}.txt` 与 JPEG（`quality=95`）。
  - 校验：`fx = fy = 2222.9`, `cx = 2000.0`, `cy = 1125.0`；`3,285` 个稀疏点全部位于相机前方，前 3 帧落入画面内点数分别为 `591` / `672` / `665`。
- **运行参数**：无界面运行 `brush_app.exe --total-steps 7000 --export-every 2000`（默认 `--max-resolution 1920`、`--sh-degree 3`）
- **总耗时**：**278.6 秒（4 分 39 秒）**
- **资源占用**：峰值显存 **2,713 MiB / 12,288 MiB**；CPU 内存约 `692.8 MB`；GPU `99%` / `157 W` / `67°C`
- **进度日志现象**：无界面模式下 `stdout.log` 与 `stderr.log` 均为 **0 字节**（正式集成需验证 `RUST_LOG` 或新版日志输出）。

| 步数 | 高斯数量 | `.ply` 体积 | 中位不透明度 | 不透明度 `>0.5` 占比 |
| :---: | :---: | :---: | :---: | :---: |
| 2,000 | 7,633 | 1.72 MB | 0.24 | 14.2% |
| 4,000 | 19,322 | 4.35 MB | 0.17 | 12.2% |
| 6,000 | 47,688 | 10.73 MB | 0.13 | 9.5% |
| **7,000** | **74,555** | **16.78 MB** | **0.11** | **8.3%** |

### 几何与观感诊断（`splat_7000.ply`）

- **坐标原样保留**：未发生居中/缩放漂移。
  - OpenSfM 稀疏点：`p05 = [-28.4, -46.3, 158.6]`，`p95 = [43.4, 27.9, 162.7]`
  - `splat_7000.ply`：中位数 `[3.14, -4.3, 161.94]`，`p05 = [-46.1, -46.9, 155.2]`，`p95 = [52.4, 39.5, 172.8]`
- **正俯视几何正确**：直路、大椭圆草坪、两个小花坛岛与岔路位置完全对齐，证明 `OpenSfM → COLMAP → Brush` 转换链路无误。
- **侧视出现严重“针刺/炸草”伪影**，定量统计如下：
  - 长短轴比（`max_scale / min_scale`）：中位数 **`42.1×`**，`p90 = 613.4×`；`>20×` 占 **`67.4%`**，`>100×` 占 **`30.8%`**
  - 单轴长度：`p50 = 1.28 m`，`p90 = 4.03 m`，`p99 = 13.33 m`，最大 **`202.80 m`**（`>5 m` 有 `4,951` 个 / `6.6%`；`>10 m` 有 `1,320` 个 / `1.8%`）
  - 低透明度占比：`opacity < 0.2` 占 **`71.1%`**
- **原因**：① 纯 `-90°` 俯视缺乏侧向视差约束（主因）；② 7,000 步仅达默认 `30,000` 步的早期阶段，高斯仍在快速分裂增密（6k→7k 从 47.7k 涨到 74.6k）；③ 起始稀疏点仅 `3,285` 个且默认 `--scale-loss-weight 1e-8` 偏小。

---

## 4. 实验二：360° 环拍公开数据集（`tandt/truck`）

- **数据集**：`D:\aeromesh\tandt_db\tandt\truck`（INRIA 官方 3DGS 基准包 `tandt_db.zip`）
  - `251` 张，图像体积 `104.5 MB`，图像分辨率 **`979×546`**（相机标定 `1957×1091`），`PINHOLE`（`model_id=1`，零畸变），初始稀疏点 **`136,029`**
- **运行参数**：`brush_app.exe --with-viewer --total-steps 15000 --export-every 5000`（带实时预览窗口，刚好跑完默认 `growth-stop-iter = 15000`）
- **总耗时**：`22:44:15 → 22:54:17`，共 **10 分 02 秒**（含实时 UI 与 3 次 `.ply` 导出）
- **资源占用**：
  - 峰值显存：**5,182 MiB / 12,288 MiB**（约 **5.06 GB**，含桌面与查看器渲染开销）
  - 训练态 GPU：`99%` 核心满载，`1,942 MHz`（`P0`），`148–154 W`，`64–68°C`，显存带宽占用 `45%–51%`
  - 完成后空闲：`8%` / `24 W` / `51°C`
  - CPU 内存：约 `1.15–1.22 GB`
- **观感结论**：跑到 10,000 步（约 5 分半）时画面已明显清晰成型，15,000 步达到 **165 万高斯**，与纯俯视 18 张形成鲜明对比——**证明工具链路没问题，航拍视角（是否有倾斜/环绕视差）才是效果决定因素**。

| 检查点 | 累计耗时 | 高斯数量 | `.ply` 体积 |
| :---: | :---: | :---: | :---: |
| 5,000 步 | 2 分 20 秒 | 389,118 | 87.58 MB |
| 10,000 步 | 5 分 37 秒 | 960,810 | 216.25 MB |
| **15,000 步** | **10 分 02 秒** | **1,653,533** | **372.16 MB** |

> **监控踩坑记录**：Windows 任务管理器 GPU 页默认显示 `3D` / `Copy` / `Video Encode` / `Video Decode` 队列，不反映 WebGPU 计算管线真实负载（截图时任务管理器显示 `30%`，同一秒 `nvidia-smi` 为 `99%` / `154 W`）。调试与排查应以 `nvidia-smi` 为准。

---

## 5. 实验产物磁盘占用明细

### `E:\AeroMesh\experiments\brush`（合计 **1,050.83 MB / 约 1.03 GB**）

| 路径 | 占用大小 | 说明 |
| :--- | :---: | :--- |
| `bin/` | 151.43 MB | `brush_app.exe`（151.40 MB）及 README/LICENSE/CHANGELOG |
| `brush-v0.3.0.zip` | 151.44 MB | 下载压缩包（可删） |
| `data_18/` | 21.61 MB | 18 张转换后的 JPEG + `sparse/0/*.txt` |
| `out_18/` | 50.37 MB | `splat_2000/4000/6000/7000.ply` + `splat_7000_centered.ply`（16.78 MB） |
| `out_truck/` | **675.98 MB** | `splat_05000.ply`（87.58 MB）+ `splat_10000.ply`（216.25 MB）+ `splat_15000.ply`（372.16 MB） |

### `D:\aeromesh`（外部测试数据集）

| 路径 | 占用大小 | 说明 |
| :--- | :---: | :--- |
| `tandt_db/` | 735.45 MB | 含 `truck`、`train`、`drjohnson`、`playroom` 4 个场景 |
| `tandt_db.zip` | 651.01 MB | 原始压缩包（可删） |

> **结论**：仅保留 Brush 运行程序（`151.40 MB`）+ 最终 `truck` 产物（`372.16 MB`）共约 **524 MB**；但 **165 万高斯未压缩 `.ply` 单文件即达 372 MB**，正式产品化必须引入 `.compressed.ply` 或 `.spz` 压缩格式。

---

## 6. AeroMesh 代码与工具链审核出的坑（集成前必改）

1. **分块任务（`split`）无根 `opensfm/reconstruction.json`**
   - 实测 `1571ec91`（`split=10`）与 `2f4e62ec`（`split=250`，`submodels/` 占 24.79 GB）根 `opensfm/` 下没有 `reconstruction.json`。一期必须明确**仅支持未分块任务**（界面对 `isSplit` 任务置灰提示），或单独设计子模型拼接。
2. **只改 `cleanup.go` 白名单不够，且不要保留整个 `opensfm/`**
   - `internal/tasks/manager.go` 的 `PresetOptions` 四个预设全默认开启 `optimize-disk-space: true`，ODX 中途已删除 `opensfm/undistorted/images`、`undistorted/reconstruction.json`、`undistorted/depthmaps`、`features/matches/reports` 和 `tracks.csv`（见 `mvstex.py:176`、`openmvs.py:248-252`、`run_opensfm.py:43-54,249-254`）。
   - 463 张任务 `d68a7a77` 的 `opensfm/` 共 **12.05 GB**，其中 `undistorted/` 就占 **11.66 GB**，而根 `reconstruction.json` 仅 **55.12 MB**。
   - **推荐做法**：白名单仅保留 `opensfm/reconstruction.json`、`reference_lla.json`、`reconstruction.topocentric.json`；运行泼溅时读取 `tasks.json` 已持久化的 `photoDir`（原始照片目录，AeroMesh 从不删除）临时生成列表/索引。
3. **不要调用引擎自带的 `export_colmap.py`**
   - 该脚本强依赖 `features/`、`matches/` 并写死读取 `taskDir/images/`，在 `optimize-disk-space: true` 下必报错。应直接写轻量转换器把 `reconstruction.json` 转成 COLMAP 文本 `sparse/0/*.txt`（无需 `colmap_database.db`）。
4. **`Brush v0.3.0` 预编译包不支持相机畸变**
   - `v0.3.0` 的 `colmap.rs` 仅读取焦距与主点，忽略畸变系数；而 `Brush main` 分支已支持 `FULL_OPENCV`（1:1 对应 OpenSfM `brown`）和多种鱼眼模型。正式集成**不能直接捆 `v0.3.0`**，应从 `main` 自编（Rust 1.88+）或等官方新版发布。
5. **独立查看器必须自动居中 / 框选包围盒**
   - OpenSfM ENU 输出的 Z 值可达数百米（如 `161.94 m`），`Brush` 查看器默认看向 `[0, 0, 0]`，直接打开原始 `.ply` 会误判为“黑屏看不到东西”。
6. **清单结构与下载机制**
   - `internal/updater/manifest.go` 目前是单引擎模型（`EngineManifest` + `active.json`），需新增独立扩展包清单与安装目录，复用下载器底层（Range 续传、SHA-256、防 ZipSlip）即可。
7. **二期 Cesium 集成前置项**
   - 需把 `frontend/package.json` 的 `cesium` 下限从 `^1.127.0` 抬升至 `>=1.139.0`（以稳定支持 `KHR_gaussian_splatting` + `KHR_gaussian_splatting_compression_spz_2`；旧草案 `KHR_spz_gaussian_splats_compression` 已在 1.135 移除）。
   - `reference_lla.json` 的 `altitude` 为 `0.0`，Z 值本身已是原始高程，使用 `eastNorthUpToFixedFrame` 锚定时注意不要重复叠加平均海拔。
8. **若对比/改用 OpenSplat 的额外注意事项**
   - 其 `CMakeLists.txt` 默认 `CMAKE_CUDA_ARCHITECTURES 75;80`（不含 RTX 3060 `86`、40xx `89`、50xx `120`），自编译分发需显式覆盖；`opensfm.cpp` 仅支持 `perspective`/`brown` 且使用 `std::ifstream`（Windows 中文路径风险）；CUDA DLL 再分发须核对 NVIDIA EULA；同时无 `undistorted` 依赖、原生支持 `.spz` 输出。
9. **已现成的能力**
   - `internal/config/hardware_windows.go` 已有 `detectNvidiaGPU()`，可直接复用做显卡与显存门槛判断。

---

## 7. 待办与后续验证建议

- [ ] 用 `Brush` `main` 分支（或新版 Release）自编验证 `FULL_OPENCV` 畸变支持与无界面进度日志输出
- [ ] 在真实**倾斜/环绕航拍数据集**上补测一轮，确认实际业务观感
- [ ] 补测 `463` 张规模（`d68a7a77`）的耗时、显存与高斯上限控制
- [ ] （可选）在同一数据集上用 `OpenSplat`（WSL2/CUDA）做一次 A/B 对比，最终拍板训练后端
- [ ] 选型 `.compressed.ply` / `.spz` 压缩与独立查看页方案（二期再评估转 Cesium 泼溅 3D Tiles 工具）
