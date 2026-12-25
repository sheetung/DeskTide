# DeskTide

> Understand your desktop usage.

一款轻量级、本地优先的 Windows 桌面使用统计与分析工具（**[sheetung/DeskTide](https://github.com/sheetung/DeskTide)**），同时内置久坐提醒。

> A lightweight, privacy-first desktop usage tracker and analytics tool for Windows.

`windows` · `golang` · `tauri` · `activity-tracker` · `time-tracking` · `desktop-analytics` · `local-first`

它以 Windows 桌面使用统计为中心：常驻系统托盘，持续记录前台应用使用时长（交互 / 被动），通过桌面控制中心查看今日、7 天、30 天的使用趋势、应用排行与会话明细；到达久坐阈值时发送系统提醒，但暂停或休息提醒不会停止统计采集。

## 现有功能及开发计划

|      |      功能名      | 状态 |
| :--: | :--------: | :--: |
|  1   |     久坐提醒    |  ✅   |
|  2   |  多语言切换  |  ✅   |
|  3   |  个性化通知  |  ✅   |
|  4   | 数据记录分析 |  ✅   |
|  5   |     开机自启     |  ✅   |
|  6   |     2048 game     |  ✅   |
|  7   |     增加安装包支持     |  ✅   |
|  8   |     多源活动检测（智能久坐识别）     |  ✅   |
|  9   |     应用使用时长统计与时间轴     |  ✅   |
|  10   |     媒体播放 / 音频被动使用识别     |  ✅   |
|  11   |     锁屏 / 休眠 / 屏幕状态感知     |  ✅   |
|  12   |     神秘系统     |  ☐   |



## UI 展示

### 控制中心首页

![控制中心首页](assets/1.png)

### 统计视图

![统计视图 1](assets/2-0.png)

![统计视图 2](assets/2-1.png)

![统计视图 3](assets/2-3.png)

### 提醒设置

![其他界面](assets/3.png)

## 功能说明

- Windows 托盘常驻运行，启动后不弹黑色终端窗口
- 检测键盘与鼠标活动，按连续使用时长进行久坐提醒
- 到达阈值后发送 Windows 系统通知，点击通知可打开控制中心
- 控制中心使用 Tauri 2 无边框桌面窗口（系统 WebView2，无需浏览器），支持原生拖动、双击最大化和窗口控制按钮；页面资源内嵌在桌面程序中，通过本地命名管道与 Go 通信，不提供网页端或 HTTP 端口
- 支持修改提醒分钟数、空闲重置分钟数、检测间隔、通知标题和通知内容
- 支持手动 `暂停`、`开始 / 恢复`、`我已起身活动`
- “我已起身活动”会停止当前计时，并在前端显示一个 10 分钟活动倒计时
- 支持中英文界面切换，默认中文
- 控制中心默认首页为「统计」：今日 / 7 天 / 30 天切换、使用指标卡、每日趋势、应用使用排行（点击应用可查看会话明细）；久坐提醒总览与应用时间轴保留在侧栏
- 所有数据保存在本地 SQLite，不依赖任何云服务；`/api/status` 同时提供后台采集健康状态（`tracking`）

### 多源活动检测

在传统键鼠空闲检测之上，升级为多源活动感知，三种检测模式可在设置中切换：

| 模式 | 说明 |
|---|---|
| 传统 | 仅根据键鼠空闲判断，与旧版本行为一致 |
| 智能（推荐，默认） | 结合键鼠、前台应用、媒体/音频播放与系统状态综合判断，看视频、开会不再被误判为空闲 |
| 宽松 | 根据前台活动与会话状态计时，适合阅读文档、看课程等低交互场景 |

- 前台应用切换通过 Windows 事件钩子（`SetWinEventHook`）即时捕获，1 秒低频轮询兜底
- 媒体/音频活动通过 WASAPI 会话状态与峰值检测，只读状态不录音；仅补偿前台应用的被动使用，后台音乐不会无限延长久坐计时，补偿默认上限 120 分钟
- 锁屏、休眠、屏幕关闭事件实时感知，休眠期间绝不累计使用时长
- 正确处理 49.7 天开机时长回绕、系统休眠恢复、跨日凌晨统计切割
- 应用统计崩溃后可从心跳记录恢复，不虚增时长；异常退出最多丢失一个心跳周期（30 秒）

### 应用使用统计

- 今日各应用前台使用时长、交互 / 被动使用时长、会话次数
- 按排名着色的应用排行与 24 小时活动时间轴（控制中心内查看）
- 应用排除列表、数据保留天数（默认 90 天自动清理）、窗口标题默认不记录
- 所有数据保存在本地 SQLite，不依赖任何云服务；数据目录为 `%LOCALAPPDATA%\DeskTide`（`desktide.db`）

## 从 Release 下载

如果你只是想直接使用程序，推荐从 GitHub Releases 下载已经打包好的版本：

[点击前往 Releases 页面](https://github.com/sheetung/DeskTide/releases)

下载后解压 zip，运行其中的 `desktide.exe` 即可。

## 本地运行

1. 安装 Go 1.26.1 或更高版本、Rust stable、Node.js 20 或更高版本，以及 Visual Studio 2022 C++ 构建工具（MSVC + Windows SDK；`build-tauri.cmd` 会用 vswhere 自动查找 Community/Professional/BuildTools 任意一种安装）
2. 在项目目录执行（需要 `cmd.exe`）：

```bat
npm ci --prefix desktop
go build -ldflags="-H windowsgui -s -w" -o desktide.exe .
cmd /c desktop\build-tauri.cmd
powershell -ExecutionPolicy Bypass -File scripts\embed-icon.ps1 -ExePath .\desktide.exe -IconPath .\assets\desktide_black.ico
```

可选：安装 Inno Setup 6 后可用 `ISCC.exe /DMyAppVersion=0.8.0 setup.iss` 生成安装包 `dist/DeskTide-0.8.0-Setup.exe`；`Compress-Archive -LiteralPath desktide.exe, desktide-desktop.exe -DestinationPath dist/desktide-v0.8.0-windows.zip` 生成便携包。

不要使用 `go run .` 或省略 `-H windowsgui`。前者用于调试，会显示控制台窗口，关闭控制台也会停止托盘程序。

3. 确保 `desktide.exe` 与 `desktide-desktop.exe` 在同一目录，然后运行：

```powershell
.\desktide.exe
```

4. 程序启动后会进入系统托盘
5. 单击托盘图标可打开控制中心

## 校验与计划
- 控制中心界面静态检查：`node scripts/check-ui.mjs`（CI 在 `go test ./...` 之前执行；改动 `internal/web` 后必须重新通过）
- 真实 DOM 交互冒烟：`node scripts/ui-smoke.mjs`（无头 Edge + Tauri IPC mock，覆盖统计首页、应用明细、总览、应用、设置与双主题）
- 页面错误捕获：`node scripts/ui-errors.mjs`（5 条路由断言无控制台/页面错误）
- 竞态检测：`CGO_ENABLED=1 go test -race ./...`（需 gcc/mingw）
- 当前迭代计划与阶段进度见 [docs/USAGE_STATS_CENTER_PLAN.md](docs/USAGE_STATS_CENTER_PLAN.md)


## 致谢

- 今天统计图的 UI 实现思路参考了 Mizuki 的文章，感谢原作者提供的设计与实现分享。
  - 作者：Mizuki 链接：https://www.cnblogs.com/mizuki-vone/p/17752988.html

- 2048 游戏功能基于 gabrielecirulli 的开源项目，感谢原作者的创意和实现。
  - 项目地址：https://github.com/gabrielecirulli/2048

- 多源活动检测与应用统计的设计参考了以下开源项目的实现思想（仅参考技术方案，未复制代码）：
  - [Toki](https://github.com/Ciatel-Arlanta/Toki)（MIT）— 事件驱动采集、音频豁免、会话状态机；应用统计 UI 的排行/时间轴设计语言
  - [Focusd](https://github.com/0xarchit/Focusd)（MIT）— Go 原生采集、UWP 应用解析、崩溃恢复
  - [aw-watcher-afk](https://github.com/ActivityWatch/aw-watcher-afk)（MPL-2.0）— 输入空闲回绕处理
  - [ActivityWatch](https://github.com/ActivityWatch/activitywatch) — 模块化采集与时间区间统计设计

## 声明

- 本项目采用 MIT License 开源协议。
- 本工程由 Codex 协助编写与迭代实现。
