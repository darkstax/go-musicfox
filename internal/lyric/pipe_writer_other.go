//go:build !windows

package lyric

// LyricPipeWriter 非 Windows 平台的空实现（stub）。
// Windows 命名管道仅在 Windows 上可用，其他平台保持接口一致但不做任何事，
// 以保证 Linux/macOS 构建与运行不受影响。
type LyricPipeWriter struct{}

// NewLyricPipeWriter 创建管道写入器 stub。
func NewLyricPipeWriter() *LyricPipeWriter {
	return &LyricPipeWriter{}
}

// PushLyric 空操作（非 Windows 平台无管道功能）。
func (w *LyricPipeWriter) PushLyric(_, _ string) {}

// SetTaskbarConfig 空操作（非 Windows 平台无管道功能）。
func (w *LyricPipeWriter) SetTaskbarConfig(_, _ string, _, _ int, _, _ string) {}

// Close 空操作。
func (w *LyricPipeWriter) Close() error { return nil }
