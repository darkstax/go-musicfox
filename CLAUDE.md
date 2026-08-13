# go-musicfox — 快捷指南

> 完整技术文档见 `AGENTS.md`;本文件为精简版,与 AGENTS.md 保持同步。

## 速览

- Go + bubbletea 网易云音乐 TUI 客户端(macOS/Linux/Windows),含任务栏歌词管道输出。
- 架构:`cmd/musicfox.go` 入口 → `internal/ui/netease.go` 协调器 → Menu/Player 接口 + 事件处理。
- 多播放引擎:Beep(默认)/DLNA/MPV/MPD/AVFoundation/MediaPlayer。

## 常用命令

```bash
make build      # 构建(按平台 hack/ 脚本)
make vendor     # 更新依赖(tidy + vendor + CGo 头文件)
```

## 关键约束

- 与用户交流用中文;提交信息**英文** Conventional Commits(标题 ≤50 字符)。
- 改 `Makefile`/`hack/` 必须 Windows 兼容(`which`→`where`、`/dev/null`→`nul`、`.sh` 配 `.ps1`)。
- 编码行为:简单性优先、精准修改、目标驱动执行(可验证目标)。
- 快捷键变更须同步 README;代码变更后检查 AGENTS.md 是否需更新。

## 开发约定

- 提交信息英文:`feat/fix/refactor/perf/test/chore/docs/revert` 前缀,现在时动词开头。
- 架构/结构变化时同步更新 `AGENTS.md` 与 `CLAUDE.md`。
