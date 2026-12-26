# AeroMesh 像控点 / 检查点（GCP）刺点方案说明

> 核对基线：`E:\nest\go\AeroMesh`（本地工作区）与本机引擎 `E:\AeroMesh\engines\3.8.7-aeromesh.5\odx`
> 状态：设计讨论文档（暂未修改业务代码）

---

## 一、核心概念（通俗版）

- **问题**：普通无人机（尤其非 RTK 机型）拍照自带的 GPS 误差通常在米级甚至数十米级（本机实测西班牙开心果园数据集非 RTK EXIF 高程偏差约 `61.7 m`）。
- **像控点（GCP）**：航飞前在地面布设清晰标靶（黑白棋盘格/十字），用 RTK 测得靶心的厘米级精确坐标。
- **刺点**：在多张航拍原图上精准点选标靶中心像素，建立「像素坐标 `(px, py)` ↔ 真实坐标 `(X, Y, Z)`」的对应关系。
- **控制点 vs 检查点**：
  - **控制点**：参与空三平差计算，将模型精准约束到真实坐标并矫正变形；
  - **检查点**：**不参与平差**，仅用于独立检验模型精度并输出误差报告。

---

## 二、本机 ODX 引擎核实结论（逐行核对源码）

| 核查项 | 已核实行为 | 源码位置 |
| :--- | :--- | :--- |
| **`--gcp` 第一行坐标系定义** | 支持 3 种：`EPSG:****`、`WGS84 UTM **(N\|S)`、`+proj=...` 字符串（由 `pyproj.CRS` 解析） | `odx/modules/location.py:116-159` |
| **GCP 数据行格式** | `geo_x geo_y geo_z im_x im_y image_name [extras]`（文件名空格编码为 `%20`） | `odx/modules/gcp.py:77-83, 290-293` |
| **像素坐标原点** | **`im_x` / `im_y` 为像素坐标，原点在左上角**；引擎内通过 `(entry.px + 0.5 - w/2) / max(w,h)` 转换为 OpenSfM 中心归一化坐标 | `odx/modules/gcp.py:257-263` |
| **检查点标记方式** | **`extras` 字段必须以 `CHK-` 开头**（不区分大小写，如 `CHK-CP1`）；OpenSfM 对齐时会跳过 `CHECKPOINT` 不参与平差 | `odx/modules/gcp.py:286-287`、`opensfm/align.py:541` |
| **`use-exif=true` 冲突坑** | 仅当 `tree.odm_georeferencing_gcp and not args.use_exif` 时才使用 GCP。**AeroMesh 现行 4 个预设（`fast`/`standard`/`fine`/`split`）默认全部为 `use-exif: true`**，若直接传 `--gcp` 而不把本次任务的 `use-exif` 设为 `false`，引擎会直接忽略 GCP | `odx/stages/dataset.py:300`、`internal/tasks/manager.go:820-907` |
| **数量建议与警告** | 单个 GCP `<3` 张观测图或总 GCP `<3` 个时引擎会打 WARNING（推荐 ≥5 个、每点 ≥3 张图） | `odx/modules/gcp.py:54-71` |
| **局部重跑 (`--rerun-from`)** | 引擎支持 `--rerun-from`，但 AeroMesh 的 `cleanup.go` 在任务成功后会清理 `images/`、`features/`、`matches/`、`undistorted/` 等中间目录，因此已清理任务刺点后需从头重跑 | `odx/modules/config.py:215`、`internal/tasks/cleanup.go` |
| **查看器监听与缓存** | `internal/viewer/server.go:133` 当前使用 `127.0.0.1:0`（随机端口）+ 随机 Token 路径；若未来将 Cesium 内嵌进 Wails 窗口且需持久化缓存/SW，需改为固定端口 + 固定 WebView2 userDataDir | `internal/viewer/server.go:119-135` |

### 尚未实测 / 待动手前验证项
1. 国内常用 `CGCS2000` 3°/6° 带全部 `EPSG` 代码（如 `EPSG:4547`）是否均被本机 ODX `pyproj` 数据库完整内置；
2. `odm_report` 中控制点与检查点误差表的具体 JSON/HTML 输出结构；
3. 刺点后的实际精度提升幅度（需一套带实测 RTK 靶标的数据集验证）。

---

## 三、架构与界面形态建议

### 1. 刺点工作台：独立 2D Vue 页面（不要放进 Cesium）
- 刺点核心诉求是快速加载 4000~5000px 原图、放大镜十字丝、亚像素/像素微调、键盘切图、单点多观测管理；
- 用主窗口内的独立 2D Vue 组件（Canvas / 原图缩放平移）响应最快、最清晰，也无需依赖 WebGL 或网络；
- Cesium 仅用于建模前/后的空间总览（像控点分布、成果叠加）。

### 2. 离线总览示意图
- 无网/无底图时，用 2D SVG/Canvas 绘制「照片 EXIF GPS 散点 + 像控点位置 + 凸包」完全够用；
- 核心效率功能：**按 GPS 距离自动筛选并推荐可能拍到某个像控点的候选照片**，避免在数百张照片中盲翻；
- 在线底图（如天地图，需用户自备 `tk`）仅作可选增强，严禁将 `GCJ-02` / `BD-09` 与 `WGS84` / `CGCS2000` 静默混用。

### 3. RTK 坐标导入与国内测绘坑点
- 支持 `txt` / `csv` 文本导入，提供显式**列映射**（点名、X、Y、Z、角色）；
- **关键坑点**：国内测绘导出习惯常为「北坐标(N), 东坐标(E), 高程(Z)」，而 PROJ / `gcp_list.txt` 要求 **「东(E), 北(N), 高(Z)」**；界面必须显式区分并在散点图上预览相对位置（填反可一眼发现）；
- 角色切换：控制点（普通 `extras`，如 `GCP-1`）/ 检查点（强制前缀 **`CHK-`**，如 `CHK-CP1`）。

### 4. 与「Cesium 内嵌桌面端」解耦
- 刺点 2D 工作台属于主 Vue 窗口，**不需要绑定内嵌 Cesium 一起做**；
- 两者共享任务目录下的标准化文件即可：`gcp_list.txt`、`boundary.geojson`、`clip.json`（均纳入 `cleanup.go` 白名单）。

---

## 四、约束与原则
- **不修改**现有 `fast` / `standard` / `fine` / `split` 预设的默认 `use-exif: true`；
- **仅当任务包含 `gcp_list.txt` 时**，自动将该次任务的 `use-exif` 覆写为 `false`（普通无像控任务零影响）；
- 核心刺点与导出全离线可用，界面中文，不内置任何第三方地图 Token。

---

## 五、分期规划

### 第一期（MVP）
- **后端**：
  - 新增 `internal/tasks/gcp.go` + `gcp_test.go`（RTK txt/csv 解析、列映射、SRS 校验、生成标准 `gcp_list.txt`、`CHK-` 检查点前缀处理）；
  - `internal/tasks/cleanup.go` 白名单新增 `"gcp_list.txt"`（及可选 `"gcp_project.json"`）；
  - 任务启动传参逻辑：存在 `gcp_list.txt` 时自动追加 `--gcp` 并覆写 `use-exif=false`。
- **前端**：
  - 新增独立 2D 刺点工作台组件（左：像控点列表 + 按距离推荐候选照片；中：原图缩放平移 + 放大镜十字丝 + 键盘微调；右：当前点已刺观测列表 + 快捷跳转）；
  - 任务创建/详情衔接导入 RTK、刺点、导出 `gcp_list.txt`、带像控建模、展示 `odm_report` 误差结果。
- **验收标准**：
  - 生成的 `gcp_list.txt` 格式通过本机 ODX `GCPFile` 解析；
  - 带像控任务日志确认引擎读取了 GCP 且未被 `use-exif` 跳过；
  - 检查点带 `CHK-` 前缀且不参与平差；
  - 无像控普通任务行为与改动前完全一致。

### 第二期
- 自动识别棋盘格 / 三角形 / 十字标靶与中心亚像素吸附；
- 结合内嵌 Cesium 总览联动高亮像控点误差箭头与空间分布。
