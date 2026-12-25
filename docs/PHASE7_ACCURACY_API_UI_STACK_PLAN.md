# 阶段 7 计划：数据准确性 → API 完善 → 页面设计 → 技术栈选型

> 日期：2026-12-26
> 触发：先把数据统计做准、接口做全，再参考设计页面；前端框架和甚至后端语言都可以评估。
> 相关文档：[DESIGN_REFERENCE_MACOS.md](DESIGN_REFERENCE_MACOS.md)（Dayflow / ActivityWatch 参考）、
> [USAGE_STATS_CENTER_PLAN.md](USAGE_STATS_CENTER_PLAN.md)（阶段 0–6 已完成）

## 0. 决策摘要

| 问题 | 结论 |
|---|---|
| 先做什么 | **1) 数据准确性** → 2) API 完备 → 3) 页面设计 → 4) 前端/后端栈落地 |
| 后端语言 | **继续 Go**（采集 Win32/COM 与统计域逻辑已被 100+ 单测覆盖，重写无收益、风险高） |
| 前端框架 | **建议换**：React 19 + TypeScript + Vite + Tailwind CSS v4 + Radix 原语（shadcn 风格自建组件） |
| 设计语言 | **Fluent 2（Windows 原生）+ 紧凑数据密集型看板**；布局参考 Dayflow（侧栏 → 页 → 区块） |
| 本轮已做 | 新增 3 类准确性不变量测试并全过；修复 collector poll-fallback 顺序 bug；本文档 |

---

## 1. 数据准确性审计

### 1.1 新增的准确性不变量（`internal/stats/accuracy_test.go`，全过）

| 测试 | 断言 |
|---|---|
| `TestAccuracyCrossViewInvariants` | `Σ DailySeries.ForegroundSecs == Σ UsageRange.ForegroundSecs == Σ HourlyBreakdown.ForegroundSecs`（逐日 + 全区间）；交互/被动/会话数一致；种子数据总量 14640s 精确 |
| `TestAccuracyUsageRowConsistency` | 每行 `foreground_seconds == interactive_seconds + passive_seconds`；`first_seen <= last_seen`；各 app 数值精确（msedge 7200s passive-only；code interactive 7140s） |
| `TestAccuracyDSTFallBackHourly` | 25 小时 DST 回拨日：24 个桶合计 == 25×3600s，重复的 1 点不丢不重 |

原有测试（阶段 1）已覆盖：跨午夜切分（600/1200s）、DST 23h 日、旧行无 local_date、Prune 截断、Flush 后摘要重建、跨日恢复、范围参数校验等。

### 1.2 发现的问题 / 风险（按严重度）

| # | 级别 | 问题 | 证据 | 处置 |
|---|---|---|---|---|
| A1 | **P0，已修** | collector tick 里 `tracker.OnTick(state,…)` 排在 poll fallback 的 `OnForeground` **之前**（注释还写着 "must happen before OnTick"）。无 pump 降级路径下：本 tick 新前台窗口先用旧 state 判定，差一个 tick 的分类。 | `internal/app/stats_collector.go` | **本轮已改为 poll-fallback 先于 OnTick**（重排代码块），`go build`+全测通过 |
| A2 | P1 | `overlapSeconds` 用 `int64(d/time.Second)` 截断：每段 <1s 误差；大量短会话可积少成多。 | `internal/stats/query.go` | 统一改成基于毫秒的累计/四舍五入（所有视图同一个函数），加测试 |
| A3 | P1 | 日期范围无上限：`from=1900&to=2100` → `dayKeys` 7 万多桶，内存/CPU 可被滥用。 | `rangeWindow` / `dayKeys` | `const MaxRangeDays = 400`（可议），越界返回 400；API 层同样校验 |
| A4 | P1 | `application_daily_summary` 写多读少：每次 flush 重建 touched days（扫描 detail），但**所有读接口都从 detail 现算**，没读 summary → 维护成本 + 潜在不一致源。 | grep：query 路径无 `SELECT … application_daily_summary` | 二选一：用它加速 `/api/app-usage/daily` 或停维护；推荐保留为"明细为真相源的缓存"，加 `RebuildApplicationSummaries` 一致性校验 |
| A5 | P2 | `sessions` 语义混：usage/daily 的 `sessions`=**行切片数**（跨午夜 1 条拆 2）；hourly 的 `sessions`=每个小时有贡献就+1（跨小时会重复计）。 | `usageRange` / `dailySeries` / `hourlyBreakdown` | API 文档写清；字段建议叫 `session_slices`；要真实“一次会话”需保留源 session id（后续） |
| A6 | P2 | `to only` 参数：`ParseStatsRange("", to)` 把 from 设为 today → `to < today` 即报 `from is after to`；`from only` 对 `/api/app-usage/daily` 又特判为"到今天"。 | `ParseStatsRange` / server.go | 统一规则：`from` 缺省 = `to`（单日）；`daily` 无参=近7天；文档写清 |
| A7 | P2 | 前端 30d 视图的"提醒统计"实际请求 `/api/stats?range=7d`（后端只支持 today/7d/20d）→ 30d 下提醒数字是 7d 的。 | `desktop.js refreshStats` | 后端支持 `30d`，或 30d 下隐藏提醒数字；口径要一致 |
| A8 | P2 | 半秒级截断之外，时间戳存储带本地 offset（`RFC3339Nano`），`local_date` 是 Record 时固定 → 改时区仍按原日归属（这是想要的行为）；doc 里写明 | `formatTime`/`local_date` | 文档记录 |
| A9 | P2 | 噪声地板（<5s 焦点被吞/合并）是设计取舍：短切换不计数是"精度预算"的一部分 | `tracker.NoiseFloor` | 文档写清口径 |

### 1.3 口径（Accuracy Contract，需写进 API 文档）

- 使用时长 `foreground_seconds` = interactive + passive = 前台且**有在场证据**的时间；
- `interactive`= 输入活跃；`passive`= 无输入但有媒体/音频（或 smart 模式下的被动）；`background_*` 单列不算 foreground；
- 按自然日（本地时区）切分、按重叠秒计；跨午夜切片分别归两天；
- 会话切片：`sessions` 是行切片数（非“用户会话”）；hourly session 是“该小时有贡献的切片数”；
- 精度：秒级截断（A2 待修）；噪声地板 5s；采集周期 `check_interval_seconds`（默认 5s）；异常退出最多丢 1 个心跳周期（30s）。

---

## 2. API 现状与完善清单

### 2.1 现有端点（`internal/web/server.go`，均为本地命名管道 JSON RPC，无 HTTP）

| 端点 | 参数 | 返回 |
|---|---|---|
| `GET /api/status` | — | Snapshot 全字段 + `tracking{enabled,running,check_interval_seconds,last_tick,last_flush,last_error}` |
| `GET /api/stats` | `range=today\|7d\|20d` | 提醒仪表盘（work/break/idle/paused bars…） |
| `GET /api/app-usage` | `from,to` 或 `date`（缺省 today） | `[]AppUsageRow{app_key,name,foreground_seconds,interactive_seconds,passive_seconds,sessions,background_seconds,first_seen,last_seen}` |
| `GET /api/app-usage/daily` | `from,to`（无参=近7天；仅 from=到today） | `[]DayUsage{date, foreground_seconds, interactive_seconds, passive_seconds, background_seconds, sessions}`（补零、升序） |
| `GET /api/app-usage/hourly` | `date` 或 `from` | 24 个 `HourUsage`（跨小时裁剪） |
| `GET /api/app-sessions` | `app_key, from,to/date, limit(1..500 默认50)` | `[]AppSessionRow{id,app_key,name,start,end,seconds,type}` |
| `GET /api/app-timeline` | `date`（缺省 today） | `[]TimelineEntry{start,end(HH:MM),app_key,name,type}` 合并相邻 |
| `POST /api/config`、`/api/action`(pause/resume/break/snooze)、`/api/locale`、`/api/test-notification` | | |
| `GET /locales/{zh,en}.json` | | |

校验统一 `{"error":"..."}` + 400/404/500；空结果返回 `[]`（非 null）；无 HTTP 端口。

### 2.2 缺口（为下一步页面/设计需要补）

| 优先级 | 缺口 | 建议端点 / 改动 |
|---|---|---|
| P0 | **汇总 totals** 现在靠前端把 usage 数组相加 | `GET /api/app-usage/summary?from&to` → `{foreground_seconds, interactive_seconds, passive_seconds, background_seconds, sessions, app_count, active_days}` |
| P0 | **范围上限/参数规范化**（A3/A6） | `MaxRangeDays=400`；`to`-only 规则统一；错误文案明确 |
| P0 | **分类**：`applications.category` 列存在但没人用 | `GET /api/app-categories`（默认 + 用户覆盖）、`POST /api/app-category {app_key,category}`；usage 响应加 `category`；分类汇总 |
| P1 | **上下文切换次数 / 分心**（Dayflow 核心指标） | `GET /api/app-usage/switches?from&to` → `{total, by_day:[{date,count}], by_hour:[...]}`；定义=相邻切片 app_key 变化次数（同 app 切类型不算） |
| P1 | **按 app 的小时矩阵**（treemap/heatmap/stacked） | `/api/app-usage/hourly?date&by=app` → `[{hour, apps:{key:seconds}}]` 或 `[{hour,app_key,seconds}]` |
| P1 | **周环比 / 区间对比** | 前端可对两段调用 daily 自行比；后端可加 `/api/app-usage/compare?from&to&vs_from&vs_to` |
| P1 | **Markdown/CSV 导出**（Dayflow 有） | `GET /api/export?from&to&format=md\|csv`（或 RPC 返回字符串） |
| P2 | 搜索（应用/会话） | `/api/app-sessions/search?q=...` 或前端过滤 |
| P2 | `405` 方法不匹配、未知参数报错 | 统一错误体 |
| P2 | 文档化 `sessions` 语义（A5） | API 文档 + 注释 |

---

## 3. 页面设计（参考 Dayflow / ActivityWatch + 主流设计系统）

### 3.1 建议的信息架构 v2（基于 Dayflow 的侧栏 → 页 → 区块）

`统计（默认） · 时间线 Timeline · 周回顾 Weekly · 应用 Apps · 提醒 Reminder(overview) · 设置`

- **统计首页**：KPI（使用/交互/被动/应用数）+ 每日趋势 + 应用排行 + 一句话洞察（"80% 时间用在这几个应用"）
- **时间线**：按天活动卡片流（起止时间、应用色、应用名、时长、类型）；← → 日期导航 + 日历弹层；分类 chip 筛选（可禁用）
- **周回顾**：Focus Heatmap（7×24）→ Treemap（分类/app 面积）→ Donut（分类占比）→ Context shift/distraction 分布 → 周环比 → Highlights → Suggestions → 应用交互
- **应用**：既有 24h 时间轴 + 排行 + 会话明细（可保留）
- **设置**：分类管理、数据/保留期、活动检测、提醒、通知、外观、语言

### 3.2 主流设计系统（供设计参考）

| 系统 | 适用 | 可借的点 |
|---|---|---|
| **Fluent 2**（Microsoft，https://fluent2.microsoft.design） | Windows 桌面 → **主方向** | 4px 网格、圆角 4/8、Segoe UI Variable、语义色板、Mica/亚克力、深浅主题 token；Windows 11 设计原则 |
| Apple HIG（developer.apple.com/design） | macOS 参考（Dayflow 原生 Mac 观感） | 层级/留白、卡片化时间线 |
| Material 3（m3.material.io） | 通用 | 动态色、tonal palette |
| IBM Carbon / Atlassian / Shopify Polaris | 数据密集型后台 | 表格/密度/状态色规范 |
| **shadcn/ui + Radix + Tailwind + Lucide** | 代码实现层（React 生态的事实主流） | 可复制组件源码进项目、CSS 变量主题（我们已有 CSS var 体系） |
| 设计工具 | **Figma**（主流）+ **Penpot**（开源可自托管）+ Framer | Figma Community 有大量 dashboard 套件；Token 可导出 Design Tokens JSON；Penpot 作为开源替代 |

### 3.3 设计 token 建议（Fluent 2 + 紧凑看板）

- spacing: 4 / 8 / 12 / 16 / 24 / 32；radius: 8（卡）/ 12（容器）/ 999（chip）；字体 Segoe UI Variable 13/14 正文、20/24 标题、tabular-nums
- 语义色：surface / surface-raised / border / text / muted / accent；状态色：work(绿) / break(橙) / idle(紫) / paused(黄) / error
- 交互：键盘可达（已有 shortcut/aria 基础保持）、reduced motion、浅/深主题同时测
- 结构：**一眼总览 → 2 次点击内到明细**；时间第一（日期导航固定顶部）；颜色=分类，不滥用渐变

---

## 4. 技术栈评估

### 4.1 现状

- 后端 Go 1.27（`internal/activity` Win32 hooks/COM/WASAPI、`internal/tracker`、`internal/stats`、`internal/app`、`internal/tray`、`internal/web` RPC、`internal/ipc` 命名管道），测试 ~全部通过 + `-race`；
- 桌面壳 Tauri 2（Rust，`desktop/src-tauri`，私有命名管道客户端 + 窗口）；
- 前端 vanilla JS（~2,000 行）+ Bootstrap 5；`scripts/check-ui.mjs` + 无头 Edge `ui-smoke/ui-errors` 已覆盖 72 ids/100 keys。

### 4.2 选项对比

| 选项 | 工作量 | 设计上限 | 风险 | 建议 |
|---|---|---|---|---|
| 保留 vanilla JS + Bootstrap 5 继续增量 | 小 | 中（受手写组件/布局约束） | 低 | 只做短期小修 |
| **React 19 + TypeScript + Vite + Tailwind CSS v4 + Radix/shadcn 风格组件** | 中（重写 `internal/web` ~2k 行） | **高**（生态/图表/组件/设计 token） | 中（构建链增加 npm build） | **推荐** |
| Svelte 5 + Vite + Tailwind | 中 | 高 | 小生态 | 备选 |
| Vue 3 + Vite | 中 | 高 | 一般 | 备选 |
| **Rust 全栈（Tauri command 里做 stats）** | 极大（重写 Win32/WASAPI/SQLite/~4k 行 Go） | 高 | **很高**（COM/Win32 行为细节多、现有测试全丢） | **不做** |
| .NET WinUI 3 / WPF 重写 | 极大（tray/notify/采集/DB 全重写） | 高 | 很高 | 不做 |
| Electron 换 Tauri | 大且更重（内存/体积） | 同 | 低收益 | 不做 |

**建议**：后端 Go 与 Tauri 壳**保留**（采集/统计/管道/托盘是经过 100+ 单测与实机冒烟的核心资产，换语言没有收益）；**只换前端**：React+TS+Vite+Tailwind+Radix，图表可先保留我们的 SVG 组件或换 Recharts/visx。构建链：`web/`（Vite）`npm run build` → 输出到 `desktop/dist`（替换 `prepare-ui.mjs` 的拷贝步骤）；旧的 `internal/web` 在 parity 后删除。测试脚本（`check-ui` 的 DOM id/keys 契约、`ui-smoke`、`ui-errors`）随新 DOM 改造并保留。

### 4.3 迁移步骤（阶段 8–9）

1. `web/` 脚手架（Vite + React + TS + Tailwind token CSS）→ 复用 /api 响应类型（从 Go struct 手写 TS 类型）
2. 先做 **Stats 首页**（对齐现功能）→ `ui-smoke` 通过 → 替换默认入口
3. 再做 **Timeline / Weekly** 新页面（需 §2 的 API）
4. 再 **Apps / Settings / Reminder** 迁移；旧 `internal/web` 下架
5. `node scripts/check-ui.mjs` 改为校验新构建 bundle 的 id/i18n；`ui-smoke/ui-errors` 更新
6. `npm --prefix web ci && npm --prefix web run build` 接入 `desktop/build-tauri.cmd` 与 CI

---

## 5. 阶段 7 待办（check list）

- [x] 7.0a 新增 `internal/stats/accuracy_test.go`（跨视图不变量/行一致性/DST 回拨）
- [x] 7.0b 修 collector poll-fallback 顺序 bug（A1）
- [x] 7.1 准确性修正（2026-12-26）：A2 已改 `overlapMillis` 毫秒累计 + `roundSeconds`（每输出桶半入一次）；A3 已加 `MaxRangeDays=400`（ParseStatsRange + rangeWindow 双校验）；A6 语义统一（from-only=至今，to-only=单日，both-empty=今天）；A7 `30d` 提醒统计后端支持（normalizeRange/Summary）；A5 文档化（go doc 注释已写）；A4 `application_daily_summary` 保留为明细派生缓存（不再当读真相；`TestFlushRebuildsSummaryFromDetail` 继续守卫）。新增 `TestAccuracySubSecondRounding` / `TestAccuracySummarySwitchesAndHourlyByApp`；`TestParseStatsRangeDefaultsAndValidation` 更新。
- [x] 7.2 API 完善（本轮部分）：新增 `GET /api/app-usage/summary?from&to`（UsageSummary：foreground/interactive/passive/background/sessions/app_count/active_days）、`GET /api/app-usage/switches?from&to`（SwitchStats：total + by_day[{date,count}]，定义=相邻切片 app_key 变化）、`GET /api/app-usage/hourly?date&by=app`（HourlyAppUsage[] 每小时每应用）。server_test 增 8 条路径断言。待办：categories、export、compare。
- [ ] 7.3 待办：categories（applications.category 启用 + API）、export、compare、405 方法语义
- [ ] 8.0 设计系统落 token（Fluent 2）+ React/Vite 脚手架
- [ ] 9.0 Stats → Timeline → Weekly → Apps → Settings 页面重做
- [ ] 10.0 回归门禁（go test -race / check-ui / ui-smoke / ui-errors / 构建）
