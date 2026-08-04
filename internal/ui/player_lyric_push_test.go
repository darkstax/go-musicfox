package ui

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
			if got := shouldSkipTaskbarPush(c.primary, c.hasLyricLine); got != c.want {
				t.Errorf("shouldSkipTaskbarPush(%q, %v) = %v, want %v", c.primary, c.hasLyricLine, got, c.want)
			}
		})
	}
}
