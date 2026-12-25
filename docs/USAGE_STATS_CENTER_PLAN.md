# Windows 使用统计中心化 — 重构与第一版计划

> 状态：阶段 0–6 完成 — 更名 DeskTide 后完成真实 DOM 交互验证、全量 `-race`、安装包安装/卸载实测
> 基线：`cb6f9e1`（master，v0.8.0）
> 目标定位：**本地优先的 Windows 使用统计工具**；久坐提醒降级为提醒能力，不再主导数据模型与界面。
> 本文件作为后续跟进的唯一计划入口；每完成一项回填勾选，并在文末「变更记录」追加一行。

## 0. 目标与非目标

### 目标（第一版）

- 知道**今天、本周、近 30 天**各应用/总的电脑使用时长，以及交互 / 被动 / 空闲的拆分。
- 统计默认就是控制中心的主视图；提醒状态、暂停、休息降为次级信息。
- 仅本机采集、仅本机存储（SQLite）、无任何云上传，默认不记录窗口标题。
- 统计口径有单测固定，升级数据库不丢旧数据。

### 非目标（第一版不做）

- 云同步、账号登录、多机合并。
- 系统级驱动/服务常驻、进程黑名单、内容识别（页面标题、URL、文档内容）。
- 替换 Go 托盘 / Tauri 2 桌面壳技术栈。
- 重写 2048 游戏；保留现有资源，但不再作为导航主线。

## 1. 审查结论（重构依据）

基于 `internal/app`、`internal/stats`、`internal/tracker`、`internal/web`、`desktop/` 的只读审查，列出对本计划有决定作用的现状：

1. **两套数据模型并存、口径不一**：`activity_sessions`（work/break/idle/paused，reminder 区间）与 `applications/application_sessions/application_daily_summary`（应用时长）是两套表；`/api/stats` 只服务提醒仪表盘，`/api/app-usage`、`/api/app-timeline` 只服务「应用」页，两套查询互不关联。
2. **查询只能取当天**：`App.AppUsage()` / `App.AppTimeline()` 固定 `time.Now()`；`AppStore.Usage(day)` 只支持单日；没有日期范围、周/月趋势、按小时分布、单应用会话列表。
3. **写入链与提醒循环强耦合**：`App.Run()` 单循环同时处理提醒计时、通知、`appStore.Flush()`、每日 `Prune()`、30 秒心跳；暂停/休息分支会 `time.Sleep` 并跳过全部统计读取逻辑；`tracker.OnTick` 只在非暂停分支执行。
4. **`Record / Flush` 边界存在丢数风险**：`AppStore.Record` 仅 append 到内存队列；`Flush` 失败时 `a.pending` 被取空并只在 begin/commit 失败时回补，循环内某条 INSERT 出错会直接返回丢失整批。
5. **跨日汇总按起始日归账**：`bumpDailySummaryTx` 用 `p.start` 的日期；`tracker.SplitAcrossDays` 虽切了午夜，但 `flush` 仍按同一个 `p.start` 写 summary，且 `application_sessions.started_at` 夹在当天的 `WHERE started_at >= day AND started_at < nextDay` 里，跨日段需要单独的日期参数。
6. **锁屏/登出事件标记问题**：`app.go:201-205` 的 `case activity.KindLock, activity.KindLogoff` 执行 `a.sysLocked = ev.Kind == activity.KindLock`，收到 `KindLogoff` 会把锁屏标记误清为 false；需在重构时修正并补事件测试。
7. **配置零值合并**：`mergeConfigDefaults` 无法区分「旧客户端省略」与「显式 0/false」；统计第一版新增设置时需避免再次踩入。
8. **UI 是「提醒仪表盘」**：`index.html` 的 overview 以剩余时间/状态 chip/暂停-休息按钮为主，应用页只是第二屏；`charts.js` 同时画排行与时间轴，状态不可拆分，刷新函数 `refreshAppUsage` 与 `desktop.js` 的全局函数交织。
9. **UI 静态检查已固化**：`scripts/check-ui.mjs` 校验 60 个 id、81 个 key、5 个脚本与 i18n 完整（当前通过）；第一版改 UI 必须让它继续通过并扩展。
10. **文档失真**：`README.md` 与 `docs/ACTIVITY_TRACKING_DESIGN.md` 仍写「Tauri 壳加载本地 HTTP 服务」；实际已改为本地命名管道直连、无 HTTP 监听。
11. **构建依赖本地缺**：本机没有 Go 工具链，`desktop/node_modules` 与 `src-tauri/_target` 不存在——第一版的验证门槛需要写清楚并在 CI/本地补齐。
12. **隐私与规则**：本地 SQLite、排除应用列表、保留天数（默认 90 天）、`record_window_titles` 默认 false，应作为第一版非功能基线保留并有验收测试。
13. **托盘壳仍有自己的消费面**：`internal/tray` 弹态菜单与状态读取仅依赖 `app.Snapshot` 等少量接口，拆 app 时保持这些薄接口可降低回归风险。

## 2. 目标架构（重构后）

### 2.1 关注点分层

```
 cmd/desktopprobe/           开发诊断，保持不动
 internal/activity/          采集源：输入空闲、前台窗口、系统事件、音频（保留）
 internal/tracker/           纯会话机：把事件/采样折叠为应用会话 + 提醒所需 presence（保留并收紧接口）
 internal/stats/             使用统计领域：schema、迁移、写入、查询（扩展）
 internal/reminder/          提醒引擎：久坐计时与通知触发（保留，独立于统计）
 internal/app/               编排：组合根 + 启动顺序 + 各服务接线（重构点）
 internal/ipc/ + internal/web/ 传输 + 路由（重构点：RPC 契约、查询参数）
 internal/tray/             托盘壳（仅状态展示，弱化）
 desktop/                    Tauri 壳：内嵌 internal/web（保留）
```

### 2.2 建议的包级边界

| 新/改模块 | 职责 | 明确不做 |
|---|---|---|
| `internal/app`（组合根） | 启动顺序：打开 DB → 迁移 → 恢复孤儿会话 → 启动 pump → 启动 stats collector → 启动 reminder loop → 启动 IPC；关闭顺序相反 | 不直接写 SQL、不拼统计查询 |
| `internal/stats/query.go` | 统计读模型：`UsageRange`、`DailySeries`、`HourlyBreakdown`、`AppSessions`，输入日期范围/时区 | 不触发采集、不关心提醒 |
| `internal/stats/collector.go` | 持久化编排：批写、失败重试、心跳、每日清理；对外暴露 `Record`/`Flush`/健康状态 | 不阻塞 IPC 读请求、不依赖提醒循环 |
| `internal/reminder` 接口 | 引擎只吃「有效 idle + elapsed」；由 app 喂时 | 不读 SQLite、不碰应用统计表 |
| `internal/web` / `internal/ipc` | 纯 JSON RPC：路径 + 方法 + 查询参数；统一错误体 `{error}`；每个请求独立可测 | 不依赖全局单例 |
| `desktop/src-tauri` | 只有私有管道客户端与窗口控制 | 不加载外部 URL、不开 HTTP 端口 |

**原则**：采集与持久化继续用 `activity → tracker → stats.AppStore` 单写方向；提醒读取同一份 `ActivitySnapshot` 但不写入应用统计表；两套数据保持**明细事实（时长区间）为真相源**，日报表用查询时聚合或幂等增量维护，禁止再出现两套互相说不清的「使用时长」。

### 2.3 统计术语统一（Data Contract）

先把口径写死，后续所有 API/UI 只认这份定义：

| 术语 | 定义 | 来源 |
|---|---|---|
| 使用时长（foreground_seconds） | 应用处于前台且用户在场（交互或被动）的秒数 | `application_sessions.activity_type IN ('foreground_interactive','foreground_passive')` |
| 交互时长（interactive_seconds） | 前台且输入未超过空闲阈值 | `activity_type = 'foreground_interactive'` |
| 被动时长（passive_seconds） | 前台且输入静止，但有媒体/音频证据覆盖 | `activity_type = 'foreground_passive'` |
| 空闲（idle） | 无前台活动或超过 idle 阈值 | `foreground_idle` + 提醒引擎的 idle 区间 |
| 时段 | 本地时间、按自然日切分（00:00 为界） | `SplitAcrossDays` + 迁移时区口径 |
| 应用标识 | 小写 exe 名（`app_key`）；显示名取 FileDescription，缺失回退 `app_key` | `applications` 表 |

第一版必须写清并单测：跨日会话如何切、汇总按哪个自然日、`ExcludedApps` 是否完全不计数、暂停/休息时是否继续采集使用时长（计划：**继续采集应用使用，提醒逻辑暂时停用**）。

## 3. 分阶段实施清单

每阶段完成后勾选并在「变更记录」写日期、提交/文件范围。阶段之间可插入小修，但代码评审前不进入下一阶段。

### 阶段 0 — 基线与守卫（先做，不改变行为）

- [x] 修复已知正确性缺陷并加回归测：
  - `KindLogoff` 结束会话并清零 `sysLocked`：`internal/app/app.go` 拆出 `applyEvent`；`KindLock` 置真、`KindUnlock` 清零、`KindLogoff` 清零并通知 tracker 结束会话。回归测：`TestApplyEventLogoffDoesNotMarkLocked`、`TestApplyEventLockSetsAndUnlockClears`、`TestApplyEventLogoffAfterLockClearsLocked`（`internal/app/app_test.go`）。
  - `AppStore.Flush` 事务中途失败（`ensureAppTx` / `INSERT` / `INSERT summary` / `Commit` 任一失败）都把整批 `requeue` 回 `pending`，不再丢待写会话；禁外键并非依赖，失败事务本身回滚。回归测：`TestFlushFailureRequeuesBatch`（`internal/stats/application_test.go`），用非法 `activity_type` 触发第二行 CHECK 失败，断言 pending 仍为 2、失败事务未落行。
  - IPC 单连接收到非法 JSON 时回 `{"error":"invalid json"}` + 400 并继续读后续请求，不再拆管道（`internal/ipc/ipc.go`）。回归测已加在 `TestDesktopPipeRequestsAndActions`（`internal/ipc/ipc_windows_test.go`）。
- [x] `README.md` 新增「校验与计划」小节；`docs/ACTIVITY_TRACKING_DESIGN.md` 阶段 6 说明改为命名管道直连、无 HTTP 监听（并沿用原表格分隔行修复）。
- [x] `scripts/check-ui.mjs` 固定进 CI：`.github/workflows/build.yml` 在 `go test` 前新增 `Setup Node` + `Check embedded UI`。本地基线：`UI CHECK OK — 60 ids, 81 keys, 5 scripts`。
- [x] 在本机安装 Go（`C:\Program Files\Go`，go1.27.5 windows/amd64，MSI 校验 SHA-256 通过）后补跑验证：`go build ./...` 通过；`go test -count=1 ./...` 通过（`internal/activity`、`app`、`config`、`deeplink`、`ipc`、`pipe`、`protocol`、`reminder`、`stats`、`tracker` 全 ok）；阶段 0 新增回归测逐条 PASS；`gofmt` 仅对 `internal/stats/application.go` 原有对齐做了基线整理，不改语义，并保留原 CRLF 行尾。
- [x] 剩余工具链现状：`go vet` 仍有 3 条原有 `unsafe.Pointer` 提示（`internal/activity/audio_windows.go:82,84`、`winproc_windows.go:307`，非阶段 0 引入，暂未改）；`-race` 因本机缺 cgo 工具链未运行；`desktop/node_modules`、`desktop/src-tauri/_target`、MSVC/Inno Setup 仍未安装，桌面壳打包仍待后续。
- **验收**：改动保持现有行为兼容；`check-ui` 本地通过；Go 单测已在本机跑通。

### 阶段 1 — 数据模型与查询层（先统计，后界面）

- [x] 迁移到 schema v3（additive、幂等、保留旧数据）：`application_sessions` 新增 `local_date`（记录该切片归属的本地自然日）与索引 `idx_app_sessions_date`，旧行留空字符串、查询按时间重叠窗口回退；`currentSchemaVersion = 3`，第 2→3 步只做 `ALTER TABLE` + `CREATE INDEX`。迁移测试夹具同步删除 v3 新增列以模拟真实 v2 库（`internal/stats/migrations_test.go`）。
- [x] 新增读模型：`internal/stats/query.go`
  - `StatsRange{From,To}` + `ParseStatsRange/ValidateStatsRange`（闭区间；单日即 From==To；非法/倒置日期报错）。
  - `AppStore.UsageRange(r)`：区间按应用聚合 `foreground/interactive/passive/background/sessions`，按真实时间重叠裁剪；`AppStore.Usage(day)` 是单日退化封装；`AppUsageRow` 兼容旧 `AppUsage` 字段名与 JSON。
  - `AppStore.DailySeries(r)`：每个自然日一行、升序、无数据补零，供周/月柱状图。
  - `AppStore.HourlyBreakdown(day)`：24 个本地小时桶，长会话按小时边界切分（支持 23h DST 日）。
  - `AppStore.AppSessions(appKey, r, limit)`：单应用区间会话明细（最新在前，`limit` 默认 50 / 上限 500，按区间裁剪秒数），空 `app_key` 报错。
  - `AppStore.RebuildApplicationSummaries(from,to)`：从明细重建日报表（可用于修复历史归账）。
- [x] 重写跨日归账：`AppStore.Record` 可带显式 `day`（切片归属日，缺省取区间最后覆盖日）；`Flush` 不再按 `p.start` 写 summary，而是插入明细后对每批触碰到的自然日从明细行**重建 `application_daily_summary`**（幂等，覆盖 `ensureAppTx`/insert/commit 任一失败的整批 requeue 语义保持不变）。`SplitSessionAcrossDays(startEnd, loc)` 按本地午夜切分（DST 安全）；`SplitAcrossDays` 仍保留给 tracker 调用。
- [x] `Timeline(day, maxGap)` 查询窗口改为真实本地日 `[start,end)` 的重叠查询并裁剪到当天（跨日段在次日显示 00:00 起、前一日到 24:00 止）；`Prune` 不再整行删除跨截止线的会话，而是裁剪其起点并把截止日 from-detail 重建，旧日期被清理。
- [x] RPC 扩展（`internal/web/server.go`）：`/api/app-usage` 支持 `from`/`to`/`date` 参数（非法/倒置返回 400，“今日”沿用本机时钟）；新增 `GET /api/app-usage/daily?from&to`（无参默认近 7 天，仅 from 则到今天）、`GET /api/app-usage/hourly?date`、`GET /api/app-sessions?app_key&from&to&limit`；`/api/app-timeline` 支持 `?date=`。旧无参调用保持今天/兼容结构。
- [x] 单测：`internal/stats/query_test.go` 9 个用例覆盖 23:50→00:20 跨日切分（summary 600/1200s、Usage、DailySeries、Hourly、Timeline）、旧 v2 行（空 `local_date`）、零填充与空区间、倒置/非法日期、部分重叠裁剪与排行、`ParseStatsRange` 默认值、DST 23 小时日、Prune 截止日保留跨日会话剩余部分、flush 从明细重建破损摘要；`internal/web/server_test.go` 覆盖 21 个 RPC 路径/状态码与空库 JSON 形状。
- **验收**：`go test -count=1 ./...` 全通过（含 `internal/stats`、`internal/web`、`internal/app`、`internal/ipc`）；迁移幂等、旧库升级不丢数据已由单测验证；排班/UI 尚未接入新参数（阶段 3–4 做）。
- **说明**：`application_sessions` 的 v3 新增列是 `local_date`（归账日）；API 层暂未加最大区间长度限制（默认允许 from/to 任意闭区间，展示端在阶段 4 有效控制）。
### 阶段 2 — 拆分采集与提醒循环（重构核心）

- [x] 把 `App.Run()` 拆成独立、可停止的组件：
  - **stats collector**（`internal/app/stats_collector.go`）：独立 goroutine，按 `CheckIntervalSeconds` 采样融合快照（空闲输入 + 前台/屏幕/锁屏/休眠状态 + 可选 WASAPI 音频证据），喂给 tracker，每 20s 批量 flush、30s 心跳、每日 Prune；记录 `last_tick / last_flush / last_error` 健康字段；tick 失败（空闲读取、flush、心跳、prune）只记录错误并继续，flush 失败保留批次下一 tick 重试且不推进 flush 窗口。
  - **reminder loop**（`internal/app/reminder_loop.go`）：只推进 `reminder.Engine`、发送通知、记录提醒仪表盘时段（work/break/idle/paused）；`paused`/`breakUntil` 分支只影响提醒侧，不再调用 `time.Sleep` 跳过采集。`Pause()`/`StartBreak()`/`Snooze()` 不触碰 tracker。
  - **组合根**（`App`）：`Run()` 启动 stats goroutine + reminder loop；`Quit()` 关闭 quit 通道让提醒循环退出；`Shutdown()` 先停 pump 再停 collector、flush 残留会话、清理孤儿记录并关闭 store。`initActivityTracking` 把 tracker 切片及显式 day 传给 `AppStore.Record`（跨日归账正确）。
- [x] 幂等与错误恢复：collector 的 flush 失败会由下一 tick 重试（`*lastFlush` 仅在成功后推进）；底层 `AppStore.Flush` 失败整批 requeue 保持；`Shutdown` 对未启动的 collector 不再死锁（`Stop` 用 `started` 判断），并处理 Start 与 Stop 的启动竞态。
- [x] 统计语义修正：暂停/休息期间继续记录应用使用时长（collector 独立于 reminder 状态）；`/api/status` 在保留原有 Snapshot 全部字段的前提下新增 `tracking` 对象（`enabled/running/check_interval_seconds/last_tick/last_flush/last_error`），供 UI 区分“暂停提醒”与“采集异常”。
- [x] 新测试 `internal/app/stats_collector_test.go`：暂停提醒时 collector 仍记录并落库、break 窗口期间仍记录、health 字段与空闲读取失败后可恢复、未启动 collector 的 Stop 不阻塞、flush 失败保留批次并重试、`Run`/`Quit` 双向停止（collector 退出、Run 返回）、并发的 foreground 事件 + collector tick 冒烟（`-race` 可用时覆盖）。
- **验收**：`go test -count=1 -timeout 150s ./...` 全通过；`go vet ./internal/app ./internal/web ./internal/stats` 通过；`node scripts/check-ui.mjs` 通过；暂停/休息回调不再阻断统计已由单测覆盖。
- **限制**：本机仍无 C 编译器，`go test -race` 无法运行；并发冒烟测试已就位，待具备 cgo 环境/CI 补跑。`reminderTick` 与 collector 各自做了一次可选 WASAPI 查询（仅空闲且开启音频检测时），若后续发现重复 COM 开销可在阶段 3 合并。
- **顺带修正**：孤儿会话恢复（`recoverOrphanedSession`）也按本地午夜切分后逐片 `Record(..., day)`，避免跨日恢复只记到起始日。

### 阶段 3 — RPC 与前端接口（控制中心中心化）

- [x] RPC 参数化（已在阶段 1 完成并在本阶段接上前端）：`/api/app-usage` 接受 `from`/`to`/`date`；新增 `/api/app-usage/daily`（无参默认近 7 天，仅 from 到今天）、`/api/app-usage/hourly`、`/api/app-sessions`；`/api/app-timeline` 接受 `date`；非法日期/倒置区间/缺 `app_key`/非法 limit 返回 400 + `{"error": "..."}`；空库返回 `[]` 或零填充序列；旧无参调用保持兼容（`internal/web/server.go`）。
- [x] `/api/status` 新增 `tracking` 对象（`enabled/running/check_interval_seconds/last_tick/last_flush/last_error`），保留原 Snapshot 全部字段；`internal/web/server_test.go` 增加 legacy 字段与 tracking 字段断言。
- [x] `internal/web/charts.js`：新增 `dateRangeFor/dateOffset/queryFor/rangeQuery`（today=单日、7d=近 7 天、30d=近 30 天，均为闭区间），`refreshAppUsage` 改为显式带 `from/to` 请求 `/api/app-usage` 与 `date` 请求 `/api/app-timeline`；新增主统计页渲染函数 `refreshUsageView / renderUsageSummary / renderUsageDaily / renderUsageRanking`（总览指标、每日趋势柱状条、应用排行）。
- [x] `internal/web/desktop.js`：`route()` 默认视图改为 `stats`；新增统计页数据加载与 range 切换（`today/7d/30d`，更新 `aria-pressed` 并重新请求 usage+daily）；`renderStatus` 新增 `renderTracking`（trackingHint：off/stopped/error/ok）；`/api/stats` 对 `30d` 映射为后端已知的 `7d` 窗口（提醒仪表盘后端只支持 today/7d/20d），统计页隐藏时不再向隐藏的 overview 图表渲染；定时刷新按页面分流。
- [x] `internal/web/index.html`：侧栏顺序改为 统计(stats，默认) → 应用(apps) → 总览(overview) → 设置(settings)；新增主统计页（`#usageTotalValue/#usageInteractiveValue/#usagePassiveValue/#usageAppsValue/#usageDailyChart/#usageRankingList/#trackingHint` 与 range 分组按钮）；保留原 overview/apps/settings 结构与全部既有 id。
- [x] `internal/web/app.css`：补充 tracking 徽标、每日趋势条形图、应用排行行样式。
- [x] `internal/web/locales/zh.json` / `en.json`：新增 22 个键（stats 页面名、指标标签、range30d、tracking 状态等），各 155 键且对称；`applyLanguage` 支持 `data-range-i18n`。
- [x] `scripts/check-ui.mjs`：扩展阶段 3 契约——统计页在默认路由、四个 range 按钮/新指标/新容器 id 存在、无旧无参 usage 调用、tracking 渲染与 range i18n 存在；本地通过 `UI CHECK OK — 68 ids, 96 keys, 5 scripts`。
- **验收**：`go build ./...` 与 `go test -count=1 -timeout 150s ./...` 全通过；`node scripts/check-ui.mjs` 通过；`internal/web` 仍是私有命名管道，无 HTTP 端口。
- **说明**：阶段 3 未改 Go 路由（阶段 1 已实现），本阶段为前端接入；`desktop/prepare-ui.mjs` 会在构建桌面壳前重新拷贝 `internal/web`，本次改动需在下次桌面构建时同步。

### 阶段 4 — 控制中心第一版（统计为主）

- [x] 信息架构与主统计页：
  - **统计（默认首页 `#stats`）**：今日 / 7 天 / 30 天切换（三段按钮且有 `aria-pressed`）；使用指标卡（总使用时长、交互时长、被动时长、应用数）；每日使用趋势条图；应用使用排行（可点击选中查看明细）。
  - **应用明细**：在统计页选中排行中的一行后展示 `#appDetailCard`，通过 `/api/app-sessions?app_key&from&to&limit` 加载该应用的会话记录（开始–结束、时长、类型），可关闭/取消选中；切换 range 时自动刷新并在应用消失时清除选中。
  - **总览 `#overview`**：保留原久坐提醒仪表盘（倒计时、状态、暂停/恢复/休息、提醒统计图），侧栏顺序调整为统计 → 应用 → 总览 → 设置；提醒状态已由 `trackingHint` 与说明文案区分「暂停提醒」与「采集异常」。
  - **应用 `#apps`**：保留原应用排行 + 24 小时时间轴视图；已改为显式带 `from/to/date` 请求（阶段 3 完成），切换 range 会联动刷新。
  - **设置 `#settings`**：字段组顺序调整为「本地数据与统计(App tracking、保留天数、排除应用)」→「活动检测」→「久坐提醒(原提醒字段)」→「通知」→「外观」→ 语言、保存；未改字段的 name/id 与保存 payload，提醒测试/通知测试保留。
- [x] 空状态与错误态：统计主视图在无数据时展示 `usageDailyEmpty` / `appUsageEmpty`；加载失败显示 `chartsLoadFailed` / `appSessionsLoadFailed`；trackingHint 区分 off(关闭统计)/stopped(采集循环未运行)/error(显示 last_error tooltip)/ok。
- [x] 可访问性与 i18n：新增 stats 页面、应用明细、tracking 与 range 的 zh/en 键（各 157 键，对称）；每日趋势/会话明细使用 ARIA role/label；应用排行行改为 `<button>` 可键盘聚焦；`data-range-i18n` 在 `applyLanguage` 中同步翻译；保留 Bootstrap 5 与原有 id。
- [x] 修复上阶段遗留缺陷：`charts.js` 的主统计视图代码此前误置于 IIFE 之外（`node --check` 只查语法，未查出运行时缺失导出）；已移回 IIFE 内并在 `scripts/check-ui.mjs` 增加 VM 运行时冒烟断言（`refreshUsageView`、`refreshAppSessions`、`dateRangeFor` 必须被导出），本地验证通过。
- [x] `scripts/check-ui.mjs` 扩展阶段 4 契约：`#appDetailCard/#appSessionList/#appDetailClose` 存在；设置组顺序 localData → activity → settings → notifications → appearance；`charts.js` 含 `/api/app-sessions?` 与 `refreshAppSessions`。本地基线：`UI CHECK OK — 72 ids, 100 keys, 5 scripts`。
- [x] 实际桌面构建与运行冒烟：`desktop/node_modules` 已 `npm ci` 安装；VS 2022 Build Tools (VCTools, MSVC 14.44) 与 Windows SDK 10.0.26100 已安装；`desktop/build-tauri.cmd` 已泛化为用 vswhere 自动发现 VS 安装路径（含 BuildTools）。Tauri release 构建成功（4m36s），产物 `desktop/src-tauri/_target/release/desktide-desktop.exe`（3.70MB）并复制到仓库根 `desktide-desktop.exe`；Go 托盘 `desktide.exe`（11.8MB，含嵌入图标）构建成功；隔离环境（temp DB + 命名管道）同时启动两个 exe，检测到可见窗口标题 `DeskTide`，进程保持运行；便携包 `dist/desktide-v0.8.0-windows.zip`（7.08MB）已生成。
- **验收**：`node scripts/check-ui.mjs` 通过；Go 侧 `go test` 保持通过；桌面壳实际构建结果与产物路径记录在阶段 5/变更记录中；本机无 WebView2 自动化交互 API，视觉验收依赖构建产物与后续人工打开。

### 阶段 5 — 质量门槛与发布第一版

- [x] 文档更新：`README.md` 首段定位改为「本地优先 Windows 使用统计工具」并补充默认统计首页、30 天范围、tracking 健康状态与本地构建步骤（`npm ci --prefix desktop`、Go/Tauri 构建、图标嵌入、可选 Inno Setup/便携包）；`docs/ACTIVITY_TRACKING_DESIGN.md` 补充当前统计中心实现说明；本文件为计划入口，文首状态与文末变更记录已更新。
- [x] 打包验证：Go 构建 `go build -ldflags="-H windowsgui -s -w" -o desktide.exe .` 成功（11.8MB）并执行 `scripts/embed-icon.ps1`；Tauri `desktop/build-tauri.cmd`（vswhere 自动发现 VS BuildTools）release 构建成功（4m36s），复制 `desktide-desktop.exe`（3.70MB）；**Inno Setup 6.7.3** 安装后运行 `ISCC.exe /DMyAppVersion=0.8.0 setup.iss` 成功生成 `dist/DeskTide-0.8.0-Setup.exe`（7.37MB，含两 exe + 图标 + 快捷方式/自启项）；便携包 `dist/desktide-v0.8.0-windows.zip`（7.08MB）。Inno 两条非致命警告（UninstallRun 缺 RunOnceId、HKCU 用于 admin 权限安装）为既有 `setup.iss` 历史写法，未在本轮改动脚本。
- [x] 验证清单：`go test -count=1 -timeout 150s ./...` 全通过（含迁移旧库/幂等、跨日切分、保留期 Prune 截断保留、崩溃恢复孤儿会话、Flush 失败重试、collector/提醒拆分、RPC 参数/错误码、/api/status tracking 字段）；`node scripts/check-ui.mjs` 通过（72 ids、100 keys、5 scripts，含 VM 运行时冒烟）；`go vet ./internal/app ./internal/web ./internal/stats` 通过；数据隐私：`internal/web` 无 `http.ListenAndServe`/`net.Listen`，全部经本地命名管道，无外网数据上传，默认不记录窗口标题。
- [x] 构建产物冒烟（本机）：
  - 隔离环境（temp DB + 自定义 `DESKTIDE_PIPE`）启动编译后的 `desktide.exe`，用 Go 命名管道客户端依次调用 `/api/status`、`/api/app-usage?from&to`、`/api/app-usage/daily?from&to`、`/api/app-usage/hourly?date`、`/api/app-timeline?date`、`/api/app-usage?date=bad`、`/api/app-sessions?date`：返回依次为 200、200、200、200、200、400、400，错误体为 `{"error":...}`。
  - 同时启动编译后的 `desktide-desktop.exe`：WebView2 子进程创建，可见窗口标题 `DeskTide`，进程保持运行。
- **验收**：本机从源码到可运行产物的完整链路（Go 构建 + 图标嵌入 + Tauri release + 便携包 + Inno 安装包）已通过；第一版功能点（统计首页、7/30 天、每日趋势、应用排行、应用会话明细、tracking 健康、提醒总览、设置页）已实现并验证。
- **限制**：未执行 WebView2 页面级自动化交互（点击/截图）；`-race` 仍因本机无 C 编译器的 cgo 环境未运行；Inno 安装包未在本机静默安装执行（只生成 Setup.exe 并核对元数据/打包内容）。

### 阶段 6 — 验证强化与发布收尾（更名后）

- [x] 真实 DOM 级 UI 验证（替代人工 WebView2 点击）：`scripts/ui-smoke.mjs` 用无头 Edge + Tauri IPC mock 校验默认统计页（使用/交互/被动/应用数、每日趋势条、应用排行、可选中按钮、tracking 健康、导航高亮）、`#overview` 提醒仪表盘（状态 chip、倒计时、今日 ribbon、统计摘要）、`#apps`（排行/时间轴/其他页隐藏）、`#settings`（表单/保存态/语言/主题），并新增「点击排行行→应用明细卡片显示会话记录」交互断言；dark/light 两种主题的系统跟随均通过。
- [x] 页面错误捕获：`scripts/ui-errors.mjs` 为 Tauri-only 前端注入 IPC mock（旧的 HTTP 假设已失效），遍历 `'' / #stats / #overview / #apps / #settings` 五条路由断言控制台/页面无错误。
- [x] CI 门禁扩展：`.github/workflows/build.yml` 在 `check-ui` 之后新增 `UI smoke (headless Edge)` 与 `UI error capture (headless Edge)` 两步。
- [x] 竞态检测：安装 WinLibs mingw-w64 gcc 后 `CGO_ENABLED=1 go test -race -count=1 ./...` **全量通过**（此前因缺 C 编译器长期未覆盖）。
- [x] 安装包实测与告警清理：`setup.iss` 改为 `PrivilegesRequired=lowest`（本机用户安装，适配 HKCU 自启）并为 `[UninstallRun]` 增加 `RunOnceId`；重新编译无警告；`/VERYSILENT` 安装到临时目录验证文件与开始菜单快捷方式，再静默卸载确认清理干净。
- **验收**：`node scripts/check-ui.mjs`、`scripts/ui-smoke.mjs`、`scripts/ui-errors.mjs` 全通过；`go test -race ./...` 全通过；Inno 编译无警告且安装/卸载实测通过。

## 3.9 参考调研（macOS 开源）

- 调研文档：[DESIGN_REFERENCE_MACOS.md](DESIGN_REFERENCE_MACOS.md)
- 主参考 **Dayflow**（JerryZLiu/Dayflow，7.6k★，MIT，macOS 专属自动工作日志）：Timeline / Daily / Weekly / Chat / Flow / Agents / Settings 的页面结构；Weekly 的 focus heatmap、treemap、sankey、donut、context shift/distraction、周环比、highlights、suggestions、application interactions；分类 chip 筛选；Markdown 导出。
- 辅助参考 **ActivityWatch**（20.2k★，MPL-2.0，跨平台）：Activity/Timeline/Trends/Report/Category builder/Stopwatch/Search 的看板结构。
- 下一版候选（见文档 §6）：P0 今日时间线 + 日期导航 + 应用分类筛选；P1 周回顾页（focus heatmap/treemap/donut/context shift/周环比/highlights/导出）；P2 搜索、对比。
- 明确不做：屏幕录制与 AI 语义摘要（Dayflow 的截屏/AI 路径不引入）。

## 4. 第一版 API 草案（供实现时定稿）

```text
GET  /api/status                     系统/提醒状态（兼容现有字段）
GET  /api/app-usage?date=YYYY-MM-DD  当日应用排行（兼容；无 date = 今天）
GET  /api/app-usage?from=..&to=..    区间应用排行
GET  /api/app-usage/daily?from=..&to=..      按日汇总序列（周/月柱状图）
GET  /api/app-usage/hourly?date=YYYY-MM-DD   当日 24 小时分布
GET  /api/app-timeline?date=YYYY-MM-DD      当日时间轴（兼容；无 date = 今天）
GET  /api/app-sessions?app_key=..&date=..    单应用会话明细（可选实现）
POST /api/action                      pause / resume / break / snooze（保留）
POST /api/config                     统计与提醒设置（保留）
```

错误格式统一为 `{"error": "..."}` + 合理 HTTP 状态码；非法日期/区间返回 400。

## 5. 验收标准（Definition of Done）

**功能**

- [ ] 默认首页可见今日使用总时长、交互/被动/空闲拆分、应用排行与时间轴。
- [ ] 可切换今日/本周/近 30 天并看到日维度序列；数据来自本地 SQLite。
- [ ] 暂停/休息不造成统计采集或落库空窗；恢复后数据连续。
- [ ] 提醒功能与之前行为兼容（通知、延迟、开始休息、空暂停）。
- [ ] 升级旧库不丢数据；首次启动生成合理默认设置；默认不记录窗口标题。

**非功能**

- [ ] 采集轮询/事件驱动不引入明显 CPU 或内存回归（对比基线手测/采样）。
- [ ] `go test -race ./...`（具备环境时）通过；新增跨日/失败重试/区间查询单测。
- [ ] `node scripts/check-ui.mjs` 通过；中英文 key 完整。
- [ ] 无 HTTP 端口；无外网数据上传；文档与实现一致。

## 6. 风险与约束

| 风险 | 影响 | 应对 |
|---|---|---|
| 跨日汇总口径历史不一致 | 旧数据与刷新报表差异 | 迁移只增列/不重算历史；文档写清口径，必要时提供重建脚本而非静默改旧表 |
| 拆分循环引入竞态 | 统计丢数/重复 | 明确单写者，收集器独占 tracker；`-race` + 失败注入测试 |
| flush 失败丢批 | 统计缺口 | 批次只在 commit 成功后出队；失败保留重试，记录错误状态 |
| UI 改版破坏 check-ui / i18n | 页面白屏或漏翻译 | 先改测试清单再改 DOM；逐项跑 check-ui |
| Tauri 构建链缺件（本机无 Go、无 node_modules） | 无法本地验收打包 | 早补工具链或依赖 CI 构建验证；计划中标注环境前提 |
| 隐私误收（标题） | 用户信任 | 默认关闭窗口标题，排除应用完全排除，UI 说明数据仅本地 |
| 范围膨胀（做「中心」变重） | 第一版延期 | 严格按阶段门禁；非目标清单不进入 v1 |

## 7. 待决问题（需在对应阶段前定）

1. **暂停/休息期间**是否继续记录应用使用时长？（建议：继续记录，只停提醒；否则「暂停」会造成统计空洞。计划默认按此，等确认后写进契约。）
2. **被动使用判定**第一版是否只依赖现有 WASAPI 音频证据（默认 `audio_detection_enabled=false`），还是打开为默认开？
3. **排除应用**是完全不计入任何统计，还是仅不计入提醒/被动判定？（建议：完全不计入统计，并在设置中写明。）
4. 统计数据的**保留天数**默认 90 天是否满足第一版？按小时分布是否直接由现有 session 明细实时聚合，还是需要新增汇总表？
5. 浏览器/多标签窗口是否仍按 exe 聚合（当前按 exe 名）——第一版建议保持不变，网页级统计列为后续增强。

## 8. 变更记录

| 日期 | 变更 |
|---|---|
| 2026-12-23 | 初版计划创建：基于 v0.8.0 审查，确定目标、重构边界、阶段 0–5、API 草案与验收标准 |
| 2026-12-23 | 阶段 0 完成：修复 `KindLogoff` 误标锁屏、`Flush` 失败丢批、IPC 非法 JSON 断管并补回归测；对齐 README/活动设计文档的命名管道描述；CI 增加 `check-ui` 门禁；工具链缺失与 Go 测试待补跑已标注 |
| 2026-12-23 | 本机安装 Go 1.27.5 并补跑验证：`go build ./...` 与 `go test -count=1 ./...` 全通过，阶段 0 回归测均 PASS；整理 `internal/stats/application.go` 的 gofmt 基线；更新本机工具链与 `-race`/桌面打包剩余项 |
| 2026-12-23 | 阶段 1 完成：schema v3（`local_date`）、`internal/stats/query.go` 读模型（UsageRange/DailySeries/HourlyBreakdown/AppSessions/Rebuild）、跨日归账与 Timeline/Prune 裁剪、RPC 参数化（from/to/date + daily/hourly/sessions）、跨日/DST/迁移/RPC 单测；`go test -count=1 ./...` 全通过 |
| 2026-12-25 | 阶段 2 完成：拆出 `statsCollector` 与 `reminderLoop`，暂停/休息仅停提醒不再阻断统计采集；collector 健康状态并入 `/api/status.tracking`；flush 失败下一 tick 重试；未启动 collector 的 Shutdown 死锁修复；孤儿会话跨日切分；新增 7 个 app 层单测并全量通过 |
| 2026-12-25 | 阶段 3 完成：前端接入参数化 usage/daily/timeline 接口，新增 stats 主视图（今日/7 天/30 天、指标、每日趋势、应用排行）并设为默认路由；tracking 健康徽标；zh/en 各新增 22 个键；check-ui 扩展契约；Go 测试与 UI 检查全通过 |
| 2026-12-25 | 阶段 4 完成：主统计页新增可点击应用排行→`/api/app-sessions` 应用明细卡片（开始/结束/时长/类型，关闭与 range 联动）；设置页重排为统计/数据→活动检测→提醒→通知→外观；修复 charts.js IIFE 作用域缺陷并加 VM 导出冒烟；check-ui 72 ids/100 keys 通过；安装 VS Build Tools+VCTools、泛化 build-tauri.cmd，实际构建 Go+Tauri release 并冒烟启动窗口；生成便携 zip |
| 2026-12-25 | 阶段 5 完成：README/设计文档对齐统计中心定位与本地构建步骤；安装 Inno Setup 6.7.3 生成 `dist/DeskTide-0.8.0-Setup.exe`；编译版托盘 exe 管道 RPC 冒烟（7 个端点含 400 校验）通过；全量 Go 测试 + check-ui（72 ids/100 keys/VM 冒烟）通过；阶段 0–5 完成 |
| 2026-12-25 | 项目整体更名为 DeskTide（sheetung/DeskTide）：Go module desktide、可执行文件 desktide.exe/desktide-desktop.exe、安装包 DeskTide-Setup.exe、数据目录 %LOCALAPPDATA%\DeskTide、协议 desktide://、AppUserModelID DeskTide.App、图标/安装脚本/CI/版本检查/文案与文档同步；无用户存量，不保留旧版兼容迁移层；全量测试与 UI 检查通过 |
| 2026-12-25 | 阶段 6 完成：更名后补齐真实 DOM 验证（ui-smoke 覆盖统计首页/应用明细交互/总览/应用/设置与双主题；ui-errors 覆盖 5 条路由零错误）、CI 增加两步 UI 门禁、安装 WinLibs gcc 后全量 `go test -race ./...` 通过、`setup.iss` 去掉告警并实测静默安装/卸载 |
| 2026-12-26 | 新增 macOS 开源参考调研 `docs/DESIGN_REFERENCE_MACOS.md`：主参考 Dayflow（7.6k★/MIT，Timeline/Daily/Weekly 页面结构与指标）、辅参考 ActivityWatch（20.2k★）；给出 DeskTide 下一版 P0 今日时间线/日期导航/应用分类，P1 周回顾（focus heatmap/treemap/donut/context shift/周环比/highlights/导出）的落地建议 |
| 2026-12-26 | 阶段 7.1/7.2 部分落地：毫秒累计舍入、MaxRangeDays=400、from/to 语义统一、30d 提醒统计；新增 usage summary/switches/hourly-by-app API 与 App 封装；`TestAccuracy*` 5 个精度不变量测试通过；全量 go test 通过 |
