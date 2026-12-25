# macOS 开源使用统计参考研究 — DeskTide 功能与页面逻辑设计参考

> 调研日期：2026-12-26（GitHub API 实时数据）
> 目的：为 DeskTide 的下一版「使用统计中心」找一款开源、macOS、口碑好、star 多的参考产品，
> 分析其功能结构与页面信息架构，转化为可落地的设计建议。

## 1. 候选筛选（GitHub 数据快照）

| 仓库 | ★ Star | 语言 | 许可证 | 定位 | 结论 |
|---|---:|---|---|---|---|
| **[JerryZLiu/Dayflow](https://github.com/JerryZLiu/Dayflow)** | **7,650** | Swift | MIT | macOS 专属的自动工作日志/时间线（隐私优先、本地优先、可全本地 AI） | **主参考** |
| [ActivityWatch/activitywatch](https://github.com/ActivityWatch/activitywatch) | 20,202 | Python | MPL-2.0 | 跨平台（含 macOS）开源自动时间追踪，可扩展、隐私优先 | **辅助参考**（看板/页面结构） |
| [WINBIGFOX/TimeScribe](https://github.com/WINBIGFOX/TimeScribe) | 954 | PHP/TS | — | macOS + Windows 本地时间追踪 | 备选 |
| [pkamenarsky/atea](https://github.com/pkamenarsky/atea) | 612 | Clojure | — | macOS 菜单栏极简时间追踪 | 备选（太简单） |
| [wakatime/macos-wakatime](https://github.com/wakatime/macos-wakatime) | 235 | Swift | — | WakaTime 的 macOS 客户端 | 不建议（强依赖 WakaTime 账号/云） |
| [exelban/stats](https://github.com/exelban/stats) | ~30k | Swift | MIT | macOS 系统监控（CPU/内存/网络） | 不是使用统计，排除 |
| [super-productivity/super-productivity](https://github.com/super-productivity/super-productivity) | 24,932 | TypeScript | MIT | 待办/时间追踪/日程（跨平台，非 macOS 专属） | 参考价值有限 |
| [antonyshakirov/hop](https://github.com/antonyshakirov/hop) | 194 | Swift | MIT | macOS 菜单栏 18 合 1 工具包（含番茄钟/时间追踪） | 备选 |

**结论**：主参考选 **Dayflow**（macOS 专属、7.6k stars、MIT、2025-09 发布后持续活跃；定位与 DeskTide「本地优先的桌面使用统计」最接近）。ActivityWatch 20.2k stars 是跨平台项目，其 Web 看板的页面组织（Timeline / Activity / Trends / Reports / Categories…）作为统计看板结构补充参考。

> 说明：无头 `web_search` 工具当前不可用（API 401），以上数据来自 GitHub REST API（api.github.com）与对 Dayflow 源码（codeload tarball，`Dayflow/Views/UI` 与 `Core/Weekly` 等）及 aw-webui 源码（`src/route.ts`、`src/views`）的直接阅读；star 数是 2026-12-26 快照。

---

## 2. Dayflow 功能地图（README 原文归纳）

| 功能 | 怎么实现 | 对用户的价值 |
|---|---|---|
| **Automatic Timeline 自动时间线** | 轻量截屏片段 → 用 AI provider 分析 → 生成「活动卡片」 | 不用手动计时/记笔记就有准确工作日历 |
| **Context-aware summaries 上下文摘要** | 看屏幕上在做什么，不只是哪个 app 在前台 | Cursor/Chrome/YouTube/Slack 变成有意义的工作上下文 |
| **Daily Standup 每日站会** | 从时间线提取昨日 highlights、今日任务、blockers | 几分钟写完更新 |
| **Chat with your work journal** | 对时间线/近期活动自然语言提问 | 找回细节、解释时间去哪了 |
| **Weekly Review 周回顾** | 聚合时间线→专注模式/分类/app 使用/交互图 | 看到一周真实去向与习惯 |
| **Distraction tracking 分心追踪** | 识别分心时段并与专注工作并列展示 | 及早发现漂移 |
| **Timeline export** | 任意日期范围导出 Markdown | 周报、客户记录、可搜索存档 |
| **Local-first storage** | 数据、数据库本地保存；可随时删 | 数据自己掌控 |
| **AI provider choice** | 本地 Ollama/LM Studio；Gemini/ChatGPT/Claude 自备 key | 隐私-质量-成本自己权衡 |
| **Automatic cleanup** | 配置存储上限，自动清理旧记录 | 不撑爆硬盘 |

数据目录：`~/Library/Application Support/Dayflow/`。要求 macOS 14+，屏幕录制权限。

## 3. Dayflow 页面结构（从源码 Views 目录归纳）

侧栏（`SidebarView.swift` 的 `SidebarIcon` 枚举，按此顺序）：
**Timeline · Daily · Weekly · Chat · Flow · Agents ·（Bug report）· Settings**

### 3.1 Timeline（默认首页）
- 左侧时间线：**按天**的活动卡片流（`MainView`、`ActivityCard`、`CanvasActivityCard`）
- 顶部：**日期导航**（`DateNavigationControls`：前一天/后一天）、**日历弹层**（`TimelineCalendarPopover`）、**分类筛选条** `TabFilterBar`（彩色分类 chip，可 mute 某分类、拖拽排序、管理分类）
- 卡片字段（`TimelineDataModels.TimelineActivity`）：`startTime/endTime/title/summary/detailedSummary/category/subcategory/distractions[]/screenshot/appSites`。
  即：时间范围 + 分类色 + 标题 + 摘要 + 截屏缩略图 + 分心列表 + app/网站
- 支持**回看/复盘**（TimelineReview 系列：视频缩略图、scrubber 进度条、逐帧回放）
- 状态：处理中（spinner）/ 等待 AI / 重试 / 失败提示
- 周时间网格的另一种视图（`WeekTimelineGridView`）

### 3.2 Daily（每日回顾 / Standup）
- GitHub 风格的活动格（`DailyWorkflowGrid`）
- **昨日 highlights / 今日 priorities / blockers**，自动生成可直接贴到 standup 的更新
- `DailyWorkflowComputation` 计算工作流

### 3.3 Weekly（周回顾 — 信息最丰富的一页）
从上到下的 section（`WeeklyView.swift` 调用顺序）：
1. **topSummarySection** 顶部总览（`WeeklyOverviewSection`）
2. **WeeklyWorkflowSection**「Most common work patterns」（最常工作模式）
3. **WeeklyFocusHeatmapSection** 专注热力图（周 × 时段）
4. **WeeklyTreemapSection** 树图（时间按类别/app 的面积比例）
5. **WeeklySankeySection** 桑基图（类别 → 应用的流向）
6. **WeeklyDonutSection** 环形图（时间分布/占比）
7. **WeeklyContextChartsSection**「Context shift and distractions distribution」上下文切换/分心分布
8. **WeeklyContextShiftComparisonSection** 与上周对比
9. **WeeklyHighlightsSection** 高光
10. **WeeklySuggestionsSection** 建议
11. **WeeklyApplicationInteractionsSection**「Interactions between most used applications」常用应用交互
12. **WeeklyInteractionGraph** 交互关系图

指标口径可见：`Number of times distracted`（分心次数）、`Number of context shifts`（上下文切换次数）、
`focus heatmap`（专注时段）、`context shift comparison`（同类时间段对比）、"More than 80% of recorded time was spent using these applications."（80% 集中度文案）。

### 3.4 其它
- **Chat**：对话式问工作日（需要 AI）
- **Flow**：专注/目标流程（`DayGoalFlowView`）
- **Agents**：AI agent 使用会话的录制与回顾（`AgentPlaybackView` 等）
- **Settings**：AI provider、隐私/权限、存储与清理、导出等
- Onboarding：屏幕录制权限 → 选 provider → 测试连接 → 进入
- 全局：**按用户自定义分类**（`TimelineCategory` / `CategoryPicker` / `CategorySetupCards` / 颜色色轮）
- **Export Markdown**（任意日期范围）

## 4. ActivityWatch（辅助参考）页面结构

`aw-webui/src/route.ts` 路由清单：
`/home`（Home）· `/activity/:host/:periodLength?/:date?` → 子视图（`ActivityView`，含 Activity/ActivityView 视图）· `/buckets`、`/buckets/:id`（Buckets/Bucket）· `/timeline`（Timeline）· `/trends`（Trends）· `/report`（Report）· `/query`（Query Explorer）· `/alerts`（Alerts）· `/timespiral`（TimespiralView）· `/settings`（Settings）· `/category-builder`（CategoryBuilder）· `/stopwatch`（Stopwatch）· `/search`（Search）· `/work-report`（WorkReport）等。

可借鉴的统计看板思路：
- **Activity 视图**按 host/period（day/week/month/year）切换，有 summary 子视图；
- **Timeline** 是「整天事件流」的可视化；
- **Trends** 看趋势；
- **Category builder** 自定义分类规则（正则/窗口标题/应用名）；
- **Buckets** 是数据源（window、afk、web 等），每类一个 bucket；
- **Stopwatch / Report / Alerts** 手动计时、报告与提醒；
- **Search / Query Explorer** 高级检索；
- `afk`（空闲）作为独立事件流（与桌面使用统计的“交互/被动/空闲”呼应）。

---

## 5. 对 DeskTide 现有版本的差距（Gap）

现状（v0.8.0 + 阶段 0–6）：
- 统计首页：今日/7 天/30 天切换、4 个指标卡（使用/交互/被动/应用数）、每日趋势柱、应用排行（可点开看会话明细）
- 应用页：24 小时活动时间轴 + 排行
- 总览页：久坐提醒仪表盘
- 设置页：数据/活动检测/提醒/通知/外观
- 数据：`application_sessions`（app、start、end、type: interactive/passive）、`application_daily_summary`（按天汇总）

| 维度 | 参考产品有 | DeskTide 现状 | 建议 |
|---|---|---|---|
| 时间线（按天） | Dayflow 主屏：按天活动卡片流 + 日期导航 + 日历 | 只有 `#apps` 的 24h 时间轴 | **补一个「今日时间线」主视图**（卡片流/分钟条） |
| 日期导航 | 前/后一天 + 日历弹层 | 只有 今日/7天/30天 快捷段 | **加日期翻页与日历**（看任意一天） |
| 分类 | 用户自定义分类、彩色 chip、筛选、可 mute | 无分类 | **应用分类**（默认自动：开发/浏览/沟通/娱乐/其他；可改） |
| 周回顾 | 专注热力图、treemap、sankey、donut、上下文切换/分心分布、周环比、highlights/suggestions | 只有 7/30 天柱状条 | **周回顾页**（见 §6 P1） |
| 上下文切换/分心 | context shifts、distracted 次数、与上周对比 | 无 | 从 session 切换即可算：次数、分布、对比 |
| 专注热力图 | 7×24 热力图 | 无 | 用 hourly + 日期直接画 7×24 |
| 导出 | Markdown 导出（任意日期范围） | 无 | **导出 Markdown / CSV** |
| 搜索 | ActivityWatch Search | 无 | 应用/会话搜索（P2） |
| 数据源/桶 | ActivityWatch buckets | 单一 `application_sessions` | 无需改造，保持本地 SQLite |
| 隐私 | local-first、删除数据 | local-first、可清空 | 保持 |
| AI 摘要/聊天 | 有（屏幕录制+LLM） | **不做**（我们不做屏幕录制/内容分析） | 明确不引入；不复制其截屏边界 |

## 6. 建议的 DeskTide 下一版（可落地、按优先级）

### P0（纯页面/交互，不动采集）
1. **统计首页增加「今日时间线」**：把 `application_sessions` 画成一天的活动卡片（时间范围 + 应用色 + 应用名 + 类型），点开看会话；样式参考 Dayflow 的 Timeline（时间尺度在左/上，卡片纵排）+ 现有 `#apps` 时间轴可合并。
2. **日期导航**：`‹ 2026-12-24 ›` + 日历弹层，可看历史某天（`from=to=<date>` 已支持）；对应 Dayflow `DateNavigationControls` / `TimelineCalendarPopover`。
3. **应用分类与筛选**：给 app 配分类（默认按 exe 粗糙分类 + 可自定义），分类色点、筛选 chip（含「不启用」）、按分类汇总——参考 Dayflow `TabFilterBar` / `CategoryPicker` / `WeeklyDonutSection`。
4. **空状态与「按天汇总」提示**：像 Dayflow 的高层次总结句（"More than 80% of recorded time was spent using these applications."）。

### P1（周回顾，Dayflow 的 Weekly 配方 → 用我们现有 session 数据即可算）
- **Weekly Review 页**（`#weekly`）：
  - 周总览：本周使用总时长、日均、较上周 ±%
  - **Focus Heatmap**：7 天 × 24 小时（按 `hourly` 聚合）——不用新数据
  - **Treemap**（分类/app 面积）：可先用简单 CSS 比例条/矩形树图
  - **Donut**（分类占比）
  - **Context shift / distraction**：`switches = 相邻会话 app 变化次数`；「分心」= 用户标为「非专注」的分类或时长占比
  - **周环比**（比上周）：自动摘要句
  - **Highlights**：最长专注段、Top app、最常切换时段
  - **Suggestions**：规则化建议（如"周三 14-16 点切换最频繁"）
  - **Application interactions**：同一小时内共现的应用 pair
- **Export**：当前统计/周报导出 Markdown（Dayflow 有）。

### P2
- 搜索：按应用名/日期/会话；对比两份时间范围；轻量「Stopwatch」（ActivityWatch 的手动计时）；可配置保留期/自动清理提示（已有 Prune）。
- 不要做的：屏幕截图 + AI 语义摘要、聊天式问日志（Dayflow 的强项但需要录屏/云/LLM），以及任何网络传输。

## 7. 数据可行性校验（DeskTide 现有表）
- 每段会话在 `application_sessions`：app_id、started_at、ended_at、duration_ms、activity_type（foreground_interactive / passive）、local_date。
- 已有 RPC：`/api/app-usage?from&to`、`/api/app-usage/daily?from&to`、`/api/app-usage/hourly?date`、`/api/app-timeline?date`、`/api/app-sessions?app_key&from&to&limit`。
- 由此可计算：时间线（timeline 已返回起止+type）、按小时（hourly）、按天（daily）、Top app（usage）、切次数（按相邻 session 的 app_key 变化）、专注时段（按小时 foreground 密度）、周环比（两段 daily 对比）、分类占比（需要在 UI/设置里新增 app→category 映射）。
- 无需新增采集；只需加聚合字段/接口（如 `switches`、`categories`）即可。

## 8. 引用
- Dayflow 仓库: https://github.com/JerryZLiu/Dayflow （MIT；README；`Dayflow/Views/UI`、`Dayflow/Core/Weekly` 源码）
- ActivityWatch: https://github.com/ActivityWatch/activitywatch （MPL-2.0）；aw-webui: https://github.com/ActivityWatch/aw-webui
- 其它候选: https://github.com/WINBIGFOX/TimeScribe ；https://github.com/pkamenarsky/atea ；https://github.com/wakatime/macos-wakatime ；https://github.com/exelban/stats
- Star 数据: GitHub REST API（2026-12-26 快照）

> 借鉴边界：仅参考其**功能组织与页面信息架构**；不复制代码（Dayflow MIT 可用但仅作参考），也不引入其屏幕录制/AI 内容分析能力。
