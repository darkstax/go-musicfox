//go:build !windows

package lyric

// EnsureTaskbarLyricsRunning 非 Windows 平台空实现（Taskbar-Lyrics 仅支持 Windows）。
func EnsureTaskbarLyricsRunning(binCfg string) bool {
	return false
}
