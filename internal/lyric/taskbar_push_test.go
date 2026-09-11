package lyric

import "testing"

func TestShouldSkipTaskbarPush(t *testing.T) {
	cases := []struct {
		name         string
		primary      string
		hasLyricLine bool
		want         bool
	}{
		{"正常歌词行，推送", "第一行歌词", true, false},
		{"间奏空行且有歌词集，跳过（维持上一行）", "", true, true},
		{"暂停（空行且有歌词集），跳过", "", true, true},
		{"无歌词且空行，推送（清空显示）", "", false, false},
		{"YRC 空 Words 行，跳过", "", true, true},
		{"有翻译时 primary 非空，推送", "Lyric line", true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := ShouldSkipTaskbarPush(c.primary, c.hasLyricLine); got != c.want {
				t.Errorf("ShouldSkipTaskbarPush(%q, %v) = %v, want %v", c.primary, c.hasLyricLine, got, c.want)
			}
		})
	}
}

func TestJoinYRCWords(t *testing.T) {
	line := YRCLine{Words: []YRCWord{
		{Word: "第一"},
		{Word: "句", StartTime: 100, EndTime: 400},
		{Word: "歌词"},
	}}
	if got := JoinYRCWords(line); got != "第一句歌词" {
		t.Errorf("JoinYRCWords 拼接结果 = %q, want %q", got, "第一句歌词")
	}
	// 空 Words 行应返回空串（配合 ShouldSkipTaskbarPush 实现间奏抑制）
	if got := JoinYRCWords(YRCLine{}); got != "" {
		t.Errorf("空行 JoinYRCWords = %q, want 空串", got)
	}
}

func TestBuildTaskbarLyricLRC(t *testing.T) {
	state := State{
		IsRunning: true,
		Fragments: []LRCFragment{
			{Content: "第一行", StartTimeMs: 1000},
			{Content: "第二行", StartTimeMs: 5000},
		},
		TranslatedFragments: map[int64]string{1000: "line one"},
		CurrentIndex:        0,
	}
	// 无翻译：secondary = 下一行原文
	state.ShowTranslation = false
	if p, s := BuildTaskbarLyric(state); p != "第一行" || s != "第二行" {
		t.Errorf("LRC 无翻译: got (%q,%q), want (第一行,第二行)", p, s)
	}
	// 开启翻译且有译文：secondary = 当前行翻译
	state.ShowTranslation = true
	if p, s := BuildTaskbarLyric(state); p != "第一行" || s != "line one" {
		t.Errorf("LRC 有翻译: got (%q,%q), want (第一行,line one)", p, s)
	}
	// 开启翻译但该行无译文：回退下一行原文
	state.CurrentIndex = 1
	if p, s := BuildTaskbarLyric(state); p != "第二行" || s != "" {
		t.Errorf("LRC 末行无译文: got (%q,%q), want (第二行,空)", p, s)
	}
	state.CurrentIndex = 0
	// 未播放时返回空
	stopped := state
	stopped.IsRunning = false
	if p, s := BuildTaskbarLyric(stopped); p != "" || s != "" {
		t.Errorf("未播放应返回空: got (%q,%q)", p, s)
	}
}

func TestBuildTaskbarLyricYRC(t *testing.T) {
	state := State{
		IsRunning:  true,
		YRCEnabled: true,
		YRCLines: []YRCLine{
			{Words: []YRCWord{{Word: "逐字"}, {Word: "歌词"}}, TranslatedLyric: "yrc line"},
			{Words: []YRCWord{{Word: "下一行"}}},
		},
		YRCLineIndex: 0,
	}
	// 无翻译：secondary = 下一行拼接
	if p, s := BuildTaskbarLyric(state); p != "逐字歌词" || s != "下一行" {
		t.Errorf("YRC 无翻译: got (%q,%q), want (逐字歌词,下一行)", p, s)
	}
	// 开启翻译：secondary = 当前行翻译
	state.ShowTranslation = true
	if p, s := BuildTaskbarLyric(state); p != "逐字歌词" || s != "yrc line" {
		t.Errorf("YRC 有翻译: got (%q,%q), want (逐字歌词,yrc line)", p, s)
	}
	// 末行：无下一行可退，secondary 为空
	state.YRCLineIndex = 1
	if p, s := BuildTaskbarLyric(state); p != "下一行" || s != "" {
		t.Errorf("YRC 末行: got (%q,%q), want (下一行,空)", p, s)
	}
	// 越界下标应被收敛而非 panic
	state.YRCLineIndex = 99
	if p, _ := BuildTaskbarLyric(state); p != "下一行" {
		t.Errorf("越界下标应收敛到末行: got %q", p)
	}
	// HasLyricLines
	if !HasLyricLines(state) {
		t.Error("HasLyricLines 应为 true")
	}
	if HasLyricLines(State{}) {
		t.Error("空状态 HasLyricLines 应为 false")
	}
}
