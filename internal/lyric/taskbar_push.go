package lyric

import "strings"

// 任务栏歌词推送的纯逻辑（无 build tag，跨平台可测）。
// internal/ui 整包在 Linux/WSL 下因 cgo 依赖（minimp3/alsa）无法编译，
// 故将取数之后的判定/拼接逻辑下沉到本包，保证有测试证据。

// BuildTaskbarLyric 从歌词状态中提取任务栏歌词的 primary（当前行原文）与
// secondary。secondary 优先级沿用旧实现语义：当前行翻译 → 否则下一行原文
// （YRC/LRC 两分支同逻辑）。未开始播放/无歌词行时返回空串。
func BuildTaskbarLyric(state State) (primary, secondary string) {
	if !state.IsRunning {
		return "", ""
	}

	if state.YRCEnabled && len(state.YRCLines) > 0 {
		idx := clampLineIndex(state.YRCLineIndex, len(state.YRCLines))
		primary = JoinYRCWords(state.YRCLines[idx])
		if state.ShowTranslation && state.YRCLines[idx].TranslatedLyric != "" {
			secondary = state.YRCLines[idx].TranslatedLyric
		} else if idx+1 < len(state.YRCLines) {
			secondary = JoinYRCWords(state.YRCLines[idx+1])
		}
		return primary, secondary
	}

	if len(state.Fragments) > 0 {
		idx := clampLineIndex(state.CurrentIndex, len(state.Fragments))
		primary = state.Fragments[idx].Content
		trans := ""
		if state.ShowTranslation {
			trans = state.TranslatedFragments[state.Fragments[idx].StartTimeMs]
		}
		if trans != "" {
			secondary = trans
		} else if idx+1 < len(state.Fragments) {
			secondary = state.Fragments[idx+1].Content
		}
	}
	return primary, secondary
}

// HasLyricLines 报告状态里是否存在可显示的歌词行（LRC 或 YRC 任一非空）。
// 用于间奏空行抑制判定，见 ShouldSkipTaskbarPush。
func HasLyricLines(state State) bool {
	return len(state.Fragments) > 0 || len(state.YRCLines) > 0
}

// clampLineIndex 把歌词行下标收敛到 [0, n-1]，防御负值与越界。
func clampLineIndex(idx, n int) int {
	if idx < 0 {
		return 0
	}
	if idx >= n {
		return n - 1
	}
	return idx
}

// ShouldSkipTaskbarPush 判定是否跳过任务栏歌词推送：
// 当前行内容为空但歌词集非空（间奏空段落/暂停）时为 true，
// 此时任务栏维持上一行显示而非清空成占位。
// 无歌词集（hasLyricLines=false）时仍推空串，让 C++ 侧显示等待占位。
func ShouldSkipTaskbarPush(primary string, hasLyricLines bool) bool {
	return primary == "" && hasLyricLines
}

// ShouldSkipTaskbarPushForState 是任务栏推送的完整边界判定，供 internal/ui 直接调用。
//
// 相比 ShouldSkipTaskbarPush，它额外区分「异步加载转换期」：切歌时
// lyric.Service 会先同步清空状态再异步拉取，此间 State() 报
// IsRunning=false 且无歌词行，若按"无歌词集 → 推空串"处理，C++ 侧会
// 闪回"等待 go-musicfox…"占位。加载期间应保持上一行显示。
func ShouldSkipTaskbarPushForState(state State) bool {
	if state.IsLoading {
		return true
	}
	primary, _ := BuildTaskbarLyric(state)
	return ShouldSkipTaskbarPush(primary, HasLyricLines(state))
}

// JoinYRCWords 将 YRC 行的 Words 顺序拼接为纯文本（与歌词渲染的拼接方式一致）。
func JoinYRCWords(line YRCLine) string {
	var b strings.Builder
	for _, word := range line.Words {
		b.WriteString(word.Word)
	}
	return b.String()
}
