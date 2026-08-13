# go-musicfox — 项目技术文档

> 基于 Go 与 bubbletea 的网易云音乐 TUI 客户端(fork,支持 macOS/Linux/Windows),
> 含任务栏歌词管道输出(配合 Taskbar-Lyrics 使用)。

## 1. 技术栈

| 类别 | 内容 |
|------|------|
| 语言/UI | Go + bubbletea + foxful-cli(部分定制,核心 UI 框架) |
| 音频 | beep、go-mp3、go-flac;多播放引擎(见架构) |
| 存储 | BoltDB(用户信息、播放状态、播放列表快照、桌面歌词窗口位置/显示器) |
| 配置 | TOML + mapstructure;`configs.SetTOMLValue`/`UpgradeConfig` 按键路径保真编辑并原子写回 |
| API | netease-music SDK |
| 通信 | 命名管道 `\\.\pipe\go-musicfox.lyric.v1`(JSON Lines,客户端角色,配合 Taskbar-Lyrics) |

## 2. 架构概览

```
cmd/musicfox.go → runtime.Run()(加载配置 → 数据迁移 → 启动 TUI)
  └── internal/ui/netease.go(UI 协调器:login、search、player、lyricService、trackManager)
        ├── Menu 接口(internal/ui/menu.go):IsPlayable/IsLocatable;SongsMenu/PlaylistsMenu
        ├── Player 接口(internal/player/player.go):Play/Pause/Resume/Stop/Toggle/Seek/Volume/State/Close
        ├── event_handler.go:40+ 键盘操作、鼠标事件、可配置快捷键
        └── Components() 注册渲染器(Update/View)
```

播放引擎:

| 引擎 | 平台 | 特点 |
|------|------|------|
| Beep(默认) | 跨平台 | MP3/FLAC/OGG/WAV |
| DLNA | 跨平台 | 设备投送 |
| MPV | 跨平台 | IPC 控制(命令连接带排空 goroutine;切歌带 file-loaded 超时 watchdog) |
| MPD | Linux | 远程服务器 |
| AVFoundation | macOS | 原生集成 |
| MediaPlayer | Windows | WinRT API |

其他模块:歌词(LRC/YRC,smooth/wave/glow 渲染,云盘歌曲优先云盘歌词接口)、播放列表模式(列表/顺序/单曲/随机/无限随机/心动)、远程控制(MPRIS/Now Playing/System Media)、状态栏组件注入(`model.DefaultStatusBar.Components`)、实时频谱(仅 macOS osx 引擎,`internal/player/spectrum.go` + harmonica 弹簧推进)、主题系统(`[dark.app]`/`[light.app]` 背景、Transparent 主题 `»` 面包屑)、自定义表单页面(`internal/ui/page_layout.go` 统一标题返回/面包屑/输入框样式)、Kitty 封面图渲染(独立页面清理须在 `MenuToPage.BeforeEnterMenuHook` 调 `coverRenderer.ClearDisplayed()`)。

## 3. 目录结构

```
go-musicfox/
├── cmd/                    # 入口(cmd/musicfox.go)
├── internal/               # 核心业务(22 个包:ui、player、lyric、keybindings、configs 等)
├── utils/                  # 工具
├── configs/                # 嵌入式默认配置
├── vendor/                 # 依赖(vendor 模式;含 foxful-cli:vendor/github.com/anhoder/foxful-cli/)
├── Makefile / hack/        # 构建脚本(Windows 兼容,见约束)
└── AGENTS.md / CLAUDE.md   # 本技术文档
```

## 4. 构建与测试

```bash
make build        # 或按平台 hack/ 脚本;更新依赖用 make vendor(tidy + vendor + CGo 头文件)
```

- 依赖更新流程:改 `go.mod`(本地 `replace` 指向 `~/Desktop/foxful-cli`)→ foxful-cli 提交打 tag → 注释 replace 升级版本 → `make vendor`。
- 测试:Go 单测按包运行;跨平台构建须验证 Windows 兼容(见约束)。

## 5. 运行与部署

- 入口 `cmd/musicfox.go`;配置 TOML(`[main.lyric]` 的 `taskbarPipe/taskbarAlignment/taskbarFontFamily/taskbarFontSizePrimary/Secondary` 控制任务栏歌词输出)。
- 与 Taskbar-Lyrics 集成:启用 `taskbarPipe=true`,go-musicfox 作为命名管道客户端自动拉起歌词工具。
- 交叉编译 Windows:`GOOS=windows ... -tags "enable_global_hotkey purego"`。

## 6. 关键约束

- **沟通语言**:与用户交流用中文;代码注释/提交信息用英文(Conventional Commits)。
- **编码行为**:三思而后行、简单性优先、精准修改(不"顺手"改进无关代码)、目标驱动执行(可验证目标 + 循环验证)。
- **跨平台构建兼容**:改 `Makefile`/`hack/` 必须保持 Windows 兼容——Unix 命令要有 Windows 替代(`which`→`where`、`/dev/null`→`nul`、`$(PACKAGE_ROOT)` 代替 `` `pwd` ``、`.sh` 配 `.ps1`),用 `$(OS)`/`Windows_NT` 条件分支;仅 Docker 内部脚本例外。
- **文档维护**:修改代码后必须检查本文件是否需更新(架构变更高优先、路径变更中、细微修复低);快捷键变更须同步 README(help 菜单动态生成无需手改)。
- 探索优先 code-review-graph;编辑前查 `git status`。

## 7. 开发约定

- 提交信息**英文**,遵循 Conventional Commits:`feat/fix/refactor/perf/test/chore/docs/revert` 前缀,标题 ≤50 字符,现在时动词开头。
- 改动后维护本文件与 README 的同步;架构/结构变化时同步更新 `CLAUDE.md`。
