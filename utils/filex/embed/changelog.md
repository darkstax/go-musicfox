# go-musicfox v5.1.1-taskbarlyrics

本版基于上游 v5.1.1，并重新接入 Windows 任务栏歌词能力。

## 1. Windows 任务栏歌词（本分支特性）

通过命名管道把当前歌词行（含翻译）推送到独立工具 [Taskbar-Lyrics](https://github.com/darkstax/Taskbar-Lyrics)，在 Windows 11 任务栏上实时显示。

- **自动拉起**：`taskbarPipe = true` 时按「配置路径 → 安装目录 → 同目录 → PATH」顺序查找并启动工具
- **管道自适应**：懒连接 + 1s/2s/5s 退避重连；断线重连后自动补发配置，新连接视为读端无状态并强制重推当前行，避免停留在占位文本
- **内容去重节流**：状态未变化时不下发，减少管道写入
- **翻译与间奏处理**：次要行优先取当前行翻译，无翻译时取下一行原文（LRC / YRC 同逻辑）；间奏空行自动抑制
- **颜色可配置**：`taskbarColorPrimary` / `taskbarColorSecondary` 留空即跟随 Windows 浅色/深色主题（推荐），也可用十六进制固定覆盖；非法格式告警一次并按留空处理
- **可配置外观**：对齐方式（auto/left/center/right）、字体族、原文/翻译字号

颜色 key 始终下发（含空串，用于表达「回到跟随主题」），需配套 **taskbar-lyrics ≥ 2026-09 主题跟随版**；旧版工具用 `std::stoul("")` 解析空串会崩溃。

## 2. 主题化播放栏配色（上游）

- 播放栏歌名、进度时间、hover 高亮、状态栏 `musicfox` 标识与进度条已填充渐变默认继承主题调色板，不再回落固定 ANSI 值
- 新增主题键 `playbarSong` / `playbarTime` / `playbarHover` / `statusBarLogo` / `playbarProgressStart` / `playbarProgressEnd`，6 个内置主题均已补齐
- `playbarMode` / `Volume` / `Playing` / `Paused` / `Heart*` / `Artist` 未配置时同样回落到调色板语义色

## 3. 歌词加载可取消（上游）

- 新增 `lyric.Service.LoadSong`：调用线程只登记请求，网络获取在后台进行且不持状态锁
- 快速切歌时取消上一次加载，提交前检查取消状态，修复旧歌词（含相同歌曲 ID 的旧请求）覆盖新歌词的竞态
- `track.Manager.GetLyric` 用 `singleflight` 合并并发请求，调用方可独立取消等待
- 播放器关闭时取消加载并清空状态

## 4. 歌单详情改用 v6 接口（上游）

- 升级 netease-music SDK 至 v1.7.0，歌单详情改用 `/api/v6/playlist/detail`
- 校验 JSON 业务码与歌单对象；`tracks` 缺失时用 `trackIds` 回填歌曲

## 5. 其他（上游）

- `github.com/klauspost/compress` v1.18.2 → v1.18.7
- vendor 目录同步；CI 固定 opencode action 版本

---

## 6. v5.1.0 回顾

- **网页登录**：macOS WKWebView / Windows WebView2 / Linux WebKitGTK 三平台原生窗口，轮询 `MUSIC_U` Cookie 自动登录；检测不可用时入口自动隐藏，失败有明确错误提示
- **崩溃诊断**：panic 自动落盘日志并提示上报；Windows 异常退出恢复控制台；超大日志截断不丢；原生库加载失败静默降级
- **渲染与性能**：渲染帧率限制、频谱渲染器重构、按墙钟时间滚动、Kitty 封面渲染优化、MPRIS 节流
- **播放器稳定性**：mpv 命令连接排空与 file-loaded watchdog、beep 进度落后与切歌竞态修复、频谱采样竞态修复
- **其他**：FLAC 下载补封面、二维码登录模拟 Chrome TLS 指纹规避 462 风控、退出死锁与封面取消渲染卡死修复

历史版本的完整条目见仓库根目录 `CHANGELOG.md`。
