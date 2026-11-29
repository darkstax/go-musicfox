package lyric

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-musicfox/go-musicfox/internal/structs"
)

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

// 边界测试：任务栏推送的输入来自 State()，而上游把 SetSong（同步）改成了
// LoadSong（异步）。异步加载在 beginLoad 里同步 resetState，因此从切歌那一刻
// 起 State() 会短暂处于"无歌词但未在播放"状态。本测试锁定该转换期任务栏
// 不应推空串——否则 C++ 侧会闪回"等待 go-musicfox…"占位。
func TestBuildTaskbarLyricDuringAsyncTrackSwitch(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()

	s := NewService(lyricFetchFunc(func(_ context.Context, song structs.Song) (structs.LRCData, error) {
		if song.Id == 2 {
			close(entered)
			<-release
		}
		return structs.LRCData{Original: "[00:00.00]first line\n[00:05.00]second line"}, nil
	}), false, 0, false)

	if err := s.SetSong(context.Background(), structs.Song{Id: 1}); err != nil {
		t.Fatal(err)
	}
	s.UpdatePosition(0)
	primary, _ := BuildTaskbarLyric(s.State())
	if primary == "" {
		t.Fatalf("expected lyric visible after synchronous load, got empty")
	}

	// 切歌：异步加载进行中，State() 已被 reset
	s.LoadSong(context.Background(), structs.Song{Id: 2})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("asynchronous load did not start")
	}

	state := s.State()
	primary, _ = BuildTaskbarLyric(state)
	hasLines := HasLyricLines(state)
	skip := ShouldSkipTaskbarPushForState(state)

	t.Logf("during switch: IsRunning=%v IsLoading=%v fragments=%d primary=%q hasLines=%v skip=%v",
		state.IsRunning, state.IsLoading, len(state.Fragments), primary, hasLines, skip)
	if !state.IsLoading {
		t.Fatalf("expected IsLoading during async switch, got %+v", state)
	}
	if !skip {
		t.Errorf("during async switch push must be skipped, otherwise taskbar flickers to placeholder")
	}

	unblock()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		state = s.State()
		if !state.IsLoading {
			if !state.IsRunning || len(state.Fragments) == 0 {
				t.Fatalf("load finished without publishing lyrics: %+v", state)
			}
			if ShouldSkipTaskbarPushForState(state) {
				t.Fatal("after load finished push must resume")
			}
			return
		}
		select {
		case <-deadline.C:
			t.Fatal("loading flag never cleared")
		case <-ticker.C:
		}
	}
}

// TestStopClearsLoadingFlag 保证 Stop 后不会残留 loading 标记，
// 否则任务栏在停止播放后会永久跳过推送（连占位文本都不清）。
func TestStopClearsLoadingFlag(t *testing.T) {
	entered := make(chan struct{})
	s := NewService(lyricFetchFunc(func(ctx context.Context, _ structs.Song) (structs.LRCData, error) {
		close(entered)
		<-ctx.Done()
		return structs.LRCData{}, ctx.Err()
	}), false, 0, false)
	s.LoadSong(context.Background(), structs.Song{Id: 1})
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("load did not start")
	}
	if !s.State().IsLoading {
		t.Fatal("expected IsLoading while fetching")
	}
	s.Stop()
	if state := s.State(); state.IsLoading || state.IsRunning {
		t.Fatalf("Stop must clear loading state: %+v", state)
	}
}
