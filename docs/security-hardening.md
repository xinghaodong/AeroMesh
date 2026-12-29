# AeroMesh 安全审计与加固计划

> 审计基线：commit `26e8ee1`（0.1.5，2026-12-28）
> 审计范围：Go 代码、`frontend/src`、CI、打包脚本
> 文档状态：第一批、第二批 2A 已完成；2B/2C 暂缓（原因与触发条件见第五节决策记录）
> 定位：本地 Windows 桌面端威胁模型（更新链路 / 路径穿越 / 进程与任务状态机）

---

## 一、总体结论

审计认为骨架基础扎实：ODX 参数白名单、Job Object 进程树托管、回环 + 随机 token 预览服务、ZipSlip 词法防穿越、删除守卫与大量单测均已具备。风险集中在四处：

1. **更新链路信任模型**（H1–H4）：无签名、清单与 SHA 同通道、SHA 可缺失、远程 `version` 可穿越。
2. **取消 / 删除 / 切目录 / 退出时序竞态与非 ODX 子进程托管缺失**（H6–H10、M12/M13）。
3. **路径净化漏网**（H5、M2、M4、M5、M8、M10、M11、M15 等）。
4. **前端与工程项**（M24–M28、CI 供应链、版本一致性等）。

### 已确定的原则

- 默认 GitHub + HTTPS 更新场景风险低；**签名暂缓**，先把“清单可篡改 + 缺哈希 + 路径穿越”三个口子封死。
- 内网可能使用 `http://` 镜像：**不按“是否内网 IP”判断**，改为前端对 `http://` 清单地址弹明确风险确认；后端拒绝非 http(s) 协议与 https→http 降级重定向。
- 在线安装 fail-closed；离线导入 zip 无伴随清单属正常产品路径，保持可用。
- 2.5D 栅格（DOM / DSM / DTM）不响应立体盒（OBB）挖洞，属刻意语义保护，不做隐式投影降级。

---

## 二、第一批：更新链路与路径净化（已完成）

| 编号 | 问题 | 修复内容 | 主要文件 |
| :--- | :--- | :--- | :--- |
| **H1** | 清单与下载地址不限制协议，允许 https→http 降级重定向 | 新增 `validateRemoteURL` 仅放行 http(s)；`newUpdaterHTTPClient` 重定向器拒绝 https→http 与非法协议；前端对 http 清单弹风险确认 | `internal/updater/netguard.go`、`manifest.go`、`downloader.go`、`wails_provider.go`、`frontend/src/components/EngineManagerDrawer.vue` |
| **H2** | 在线清单 SHA-256 可缺失 / 任意格式，不校验 platform/arch | `FetchEngineManifest` / `FetchSplatManifest` 强制 `sha256` 为 64 位 hex、`platform/arch` 匹配当前运行环境、`size` 合法，缺一即拒；客户端更新 provider 要求 platform/arch 非空 | `internal/updater/manifest.go`、`splat_pack.go`、`wails_provider.go` |
| **H3** | 远程清单 `version` 未净化拼入下载/安装路径，可穿越 | 统一版本号白名单（字母数字与 `._-+`，不以点开头，拒绝 `active.json` 等保留名），在线清单/安装/切换/删除/指针共用 | `internal/engine/version.go`、`internal/updater/installer.go`、`app_updater.go` |
| **H4** | 下载与解压无大小上限（zip 炸弹 / 写满磁盘） | 下载按声明 `size` 严格截断（未声明时 16 GiB 硬上限，超限清理 `.part`）；解压限制 30 万条目 / 20 GiB 总解压量，实际复制累计计数防头字段造假 | `internal/updater/downloader.go`、`installer.go`、`wails_provider.go` |
| **M4** | `DeleteVersion(".")` 可删除整个 `enginesDir`；`InstallFromZip` 旧校验用 `&&` 导致 `.`、`.downloads`、`a/b` 放行 | 复用统一版本白名单；`LoadActivePointer` 过滤非法指针，`SaveActivePointer` 拒绝写入非法名；`DiscoverEngineRoot` 校验 `activeEngine` | `internal/engine/active.go`、`relocate.go`、`internal/updater/installer.go` |
| **M5** | `InstallVCRedist` 可执行任意路径程序 | 仅允许 `EnginesDir/<合法版本>/redist/vc_redist.x64.exe` 且文件存在 | `app_updater.go` |
| **M8** | `active.json` 指针可指向引擎目录外；Relocate 路径裸拼 Python 源码可注入 | 指针读写校验版本名；`RelocateODXVenv` 统一使用 `r"..."` 原始字符串并拒绝含双引号/换行的路径 | `internal/engine/active.go`、`relocate.go` |

### 测试与验证

- 新增回归测试：`internal/updater/hardening_test.go`、`internal/engine/engine_test.go`、`app_test.go`
- 覆盖：在线清单字段校验、URL 协议与降级重定向、下载超限清理、解压条目/大小上限、非法版本安装与删除、`active.json` 指针净化、Relocate 引号路径、VCRedist 路径约束
- 验证命令：`go vet ./...`、`go test ./...`、`frontend` 下 `npx vite build` 均通过

---

## 三、第二批：任务状态机、子进程托管与操作互斥

### 3.1 调整后的分批

| 子批次 | 内容 | 预估 |
| :--- | :--- | :--- |
| **2A（已完成）** | H10 单实例锁 + H7 任务子操作登记 + H9 切目录全局门与 Reload 清理 + **H6 低成本防线（Remove 查 `cancels`）** | ~300–400 行，1 天 |
| **2B1（暂缓）** | 抽 `internal/proc` 统一子进程托管（Job Object / 进程组 + 正确 Wait + 长行日志读加固 M17），替换 8 个调用点；并入 M12（Start/Stop 复活竞态） | ~350–450 行，1.5 天 |
| **2B2（暂缓）** | `CREATE_SUSPENDED` 先绑 Job 再恢复、M13（Wait 后不再 taskkill 防 PID 复用），实机验证残留进程 | ~100–200 行，1–1.5 天（实机验证为准） |
| **2C（暂缓）** | H6 完整取消中间态与真实退出等待、merge/cleanup 的 `ctx` 检查 | ~150–200 行，0.5–1 天 |

### 3.2 2A 设计要点（已完成）

- 单实例：`singleinstance_windows.go`（`Local\AeroMesh-SingleInstance` 命名互斥体 + 原生 MessageBox 提示）/ `singleinstance_other.go`（flock），在 `main()` 最早获取。
- 子操作登记：`app_ops.go` 的 `taskOps` 登记地形 / 高斯 / 裁剪，`RemoveTask` 与各入口统一校验，删除期以 `removingTasks` 标记拦截新操作。
- 切目录门：长操作（入队、地形、高斯、裁剪导出、引擎/高斯安装、自更新、切换/删除引擎版本）持有 `opGate` 共享读锁；`SaveSettings` 改目录时先检查 `blockingWorkReason()` 再独占写锁并复查。
- Reload：`Manager.Reload` 在 `directRunning > 0` 或 `cancels` 非空时拒绝，成功后清空 `directQueue`、`logPending`、`cancels`；`direct.go` 改为锁内快照 `dataDir`。
- H6 防线：`Manager.Remove` 在活跃状态之外检查 `m.cancels[taskID]`，进程退出中拒绝删除。
- 测试：`singleinstance_windows_test.go`、`internal/tasks/manager_test.go`、`app_test.go` 新增用例；`go vet ./...`、`go test ./...` 通过。

**单实例锁（H10）**

- 当前配置统一保存在 `%APPDATA%\AeroMesh\config.json`，同一 Windows 用户下两个实例读同一份配置、WorkDir 必然相同；因此 2A 采用**当前用户会话级全局单实例锁**即可，不会误伤正常用法。
- 实现建议：Windows 命名互斥体（`CreateMutex`，`GetLastError() == ERROR_ALREADY_EXISTS`）或独占打开锁文件（进程退出自动释放）；启动早期检测，冲突时弹提示“AeroMesh 已在运行，请查看系统托盘”后退出。
- 后续可选体验优化：第二实例通过命名管道 / 窗口消息唤起已有实例并显示窗口（本批不做）。
- 若未来支持便携配置 / 多配置目录，再演进为 WorkDir 级锁 + `EnginesDir` 操作锁 + 切目录换锁。

**任务子操作登记表（H7）**

- 在 `App` 维护 `activeTaskOps map[taskID]string`（terrain / splat / crop / install 等），所有长耗时任务级操作启动时登记、结束或取消时注销。
- `RemoveTask` 前查询登记表，命中则拒绝并提示正在运行的具体操作名。

**Remove 低成本防线（H6 前半）**

- `Manager.Remove` 除 `isActiveState` 外，在 `m.mu` 内检查 `m.cancels[taskID]` 是否存在；存在则拒绝删除（进程仍在退出中）。
- 未启动的排队任务：`Cancel` 已将其移出 `directQueue` 且无 cancel 记录，允许删除，安全。
- 完整“取消中”中间态与等待进程退出信号仍留给 2C。

**切目录全局操作门与 Reload 清理（H9）**

- 引入应用级操作门（`sync.RWMutex` 或引用计数）：入队、地形切片、高斯生成、裁剪导出、在线安装等长操作持共享锁并登记；`SaveSettings` 切换目录时独占锁 + 校验建模任务、子操作登记表、三类 cancel map、安装任务全部为空，期间新请求返回“正在切换存储目录，请稍后重试”。
- `Manager.Reload` 前停止并等待 direct 队列清空（`directRunning == 0`），清空 `cancels`、`directQueue`、`logPending`、`logs`。
- 顺手修复 `a.paths` 与 `m.dataDir` 的无锁读竞态（M22），统一加锁快照 getter。

### 3.3 2B 设计要点（暂缓）

**M12（并入 2B1）**

- `DirectODXBackend.Start` 解锁后做耗时校验，期间 `Stop` 后仍可能写回 `Running`；`RunTask` 先查 running 后注册 `activeProcs`，窗口期内 `Stop` 漏杀新进程。
- 方案：引入 generation / 状态机在锁内完成状态转换与进程注册，`Start` 完成时比对 generation，被 Stop 则回滚。

**`internal/proc` 统一进程托管（H8 + M13）**

- 现状：仅 Direct ODX 与 Portable 走 `startSupervised`（Job Object）；terrain、meshcrop、pccrop、crop_gdal、brush、gotiler 全为裸 `exec.CommandContext`，取消/退出只杀直接子进程，孙进程易成孤儿并继续写 stage 目录；孙进程继承 stdout/stderr 时 `wg.Wait()` 可能卡到孙进程结束。
- 方案：抽出独立包 `internal/proc`（避免 `splat` 反向依赖 `engine`），统一封装进程启动、进程树终止、Wait 与输出读取：
  - Windows：Job Object（`KILL_ON_JOB_CLOSE`）；2B2 视实机验证结果再上 `CREATE_SUSPENDED` 先绑 Job 再恢复（`os/exec` 不暴露主线程句柄，需要 `CreateProcessW` 或 `OpenThread` + `ResumeThread`，是本批最容易踩坑的一段，工期按实机验证为准）；
  - Unix：`Setpgid` + 进程组 kill；
  - `Stop` 语义：关 Job 句柄 + 等待退出，不在 `Wait` 之后再次 `taskkill`（防 PID 复用误杀）；
  - 输出读取改用 `bufio.Reader` 分段截断超长行并检查错误，修复 M17（Scanner 超长行停读导致子进程写管道阻塞），pending 设上限。
- 替换调用点：`internal/terrain/terrain.go`、`internal/meshcrop/meshcrop.go`、`internal/pccrop/pccrop.go`、`crop_gdal.go`、`internal/splat/brush.go`、`internal/splat/gotiler.go`、`internal/engine/supervisor_windows.go`、`supervisor_unix.go`、`direct_odx.go`、`portable.go`。

### 3.4 2C 设计要点（暂缓）

- 取消状态：对正在执行进程的任务，`Cancel` 不再立即写 `StateCanceled`，改为记录取消请求（中间态或字段），待执行 goroutine 收到进程退出确认后由 `finishDirectFailure` 写终态；
- `Remove` 等待任务真实退出（或依赖 2A 的 `cancels` 门与 2C 的退出确认）；
- `MergeSubmodelTilesetsIfNeeded` 与 `CleanupIntermediateArtifacts` 前检查 `ctx.Err()`，取消后跳过。

### 3.5 验收与收益

- **收益**：取消任务能真正停掉全部子进程，不再残留孤儿偷跑 CPU/磁盘；取消后删除不会删到正在写的目录；切目录不丢任务；双开不互相覆盖 `tasks.json` 或抢 UDP 6367；后续新增长任务只需登记一次即可自动受取消/清理/退出/切目录保护。
- **回归测试**：单实例锁冲突、删除运行中/取消中任务被拒、切目录时入队/删除被拒、Reload 清理队列、Job Object 取消后无残留进程（Windows 实机）、超长日志行不阻塞。

---

## 四、其余待办（后续批次）

以下条目来自审计报告，尚未纳入 2A–2C，按优先级记录：

> 第三批（已完成，2026-12-29）：M16 清理改为显式中间产物黑名单（未知文件一律保留）；M19 `tasks.json` 解析失败先备份 `.corrupt-*` 再重建并记录保存错误日志；M18 `clip.json` 畸形坐标过滤（防 panic）与 GeoJSON 生成失败改为报错终止；H5 高斯照片暂存只取 `filepath.Base` 且拒绝覆盖已存在目标；M6 同版本安装探活/重定位失败回滚恢复旧版本目录。

| 编号 | 摘要 | 建议批次 |
| :--- | :--- | :--- |
| H5 | `reconstruction.json` 的 shot 名路径穿越（`filepath.Base` + 拒绝已存在目标） | 第三批（小而独立） |
| M1 | Viewer 优先加载 cwd / exe 上两级磁盘前端资源，覆盖内嵌资源（正式构建仅用内嵌） | 第三批 |
| M2 | Viewer 符号链接 / Junction 穿越（root 与 target 均 `EvalSymlinks` 后校验） | 第三批 |
| M3 | Viewer token 位于 URL / 外部浏览器打开 / 无 Origin 校验（短时 token 换 cookie、no-referrer、Host/Origin 校验） | 第三批 |
| M6 | 同版本重装探活失败时旧版本已被删（backup 保留到探活成功后） | 第三批 |
| M7/M9/M10/M14/M15/M16 | legacy 路径清理、断点续传校验、`cmd /c` 路径注入、清理白名单、临时目录/备份恢复 | 第三批 |
| M11/M17–M23 | `tasks.json` NodeUUID 校验、日志长行、`clip.json` 越界、`tasks.json` 损坏覆盖、List 持锁 IO、半成品复用、数据竞态等 | 部分随 2B/2C 收口，其余第三批 |
| M24/M25 | Cesium Ion Token 入口收紧（去 query 与 `VITE_CESIUM_ION_TOKEN`）、`.gitignore` 补 `.env` / 证书 | 第三批 |
| M26/M27/M28 | CI pin SHA + `persist-credentials:false`、离线版隐藏在线底图/地形开关、外链协议白名单 | 第三批 |
| 低危 L1–L22 | 命名细节、CSP、依赖治理、PowerShell 脚本脚本健壮性、README 版本对齐等 | 视情况合并处理 |

审计中标记“待确认”的项目（Wails updater 内部行为、NodeODX 监听地址、Windows `RemoveAll` 对 junction 行为等）在对应批次动手前单独验证。

---

## 五、决策记录

| 日期 | 决策 | 理由 |
| :--- | :--- | :--- |
| 2026-12-28 | 清单签名（ed25519/minisign）暂缓 | 发版基建与密钥管理成本高；先封堵无签名场景下暴露的缺哈希、路径穿越与无协议校验漏洞 |
| 2026-12-28 | 内网 http 镜像不硬禁，改为前端二次确认 + 后端禁降级 | 内网离线部署是明确产品场景；按 IP 判断“是否内网”不可靠 |
| 2026-12-28 | 2A 单实例采用当前用户全局锁，而非 WorkDir 级锁 | 配置统一存于 `%APPDATA%\AeroMesh\config.json`，同用户双开必然同 WorkDir；全局锁最简单且不误伤 |
| 2026-12-28 | M12 并入 2B1，不混入 2A | 属引擎生命周期状态机，与目录/单实例保护验收边界不同 |
| 2026-12-28 | H6 的 Remove 查 `cancels` 防线提前到 2A | 几行代码即可阻止“取消后立即删除正在写目录”的最伤数据路径，无需等完整中间态 |
| 2026-12-29 | 2B/2C 整体暂缓 | 2A 已封闭主要数据丢失路径；H8/M12 更多表现为取消后残留孤儿进程或引擎启停竞态，属可恢复问题，但改造涉及 6+ 子进程调用点与 Windows 实机反复验证，当前投入产出比不高。已在 terrain / meshcrop / pccrop / crop_gdal / brush / gotiler 六处 `exec.CommandContext` 调用点加注释标记已知限制；若后续出现“取消后仍有 python/Obj2Tiles/pdal 残留”等实际反馈，再按 2B1 最小范围推进 |
