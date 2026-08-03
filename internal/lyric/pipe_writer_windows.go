//go:build windows

package lyric

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// taskbarPipeName 是 Taskbar-Lyrics 独立 EXE 的命名管道名称（协议已冻结）。
const taskbarPipeName = `\\.\pipe\go-musicfox.lyric.v1`

// taskbarPipeMaxBackoff 是连接失败重试的最大退避间隔。
const taskbarPipeMaxBackoff = 5 * time.Second

// pipeLyricMsg 是推送到管道的 JSON Lines 消息（每行一个 JSON 对象，UTF-8）。
type pipeLyricMsg struct {
	Type      string `json:"type"`
	Primary   string `json:"primary"`
	Secondary string `json:"secondary"`
}

// LyricPipeWriter 将歌词以 JSON Lines 形式推送到 Taskbar-Lyrics 命名管道。
//
// 连接模型（与 Taskbar-Lyrics 的 C++ server 对应）：
//   - C++ 侧是 server（CreateNamedPipe + 阻塞等待），本侧是 client；
//   - 懒连接：首次推送时才用 CreateFileW 打开管道，失败视为工具未启动，
//     按 1s → 2s → 5s 退避，由后续推送事件驱动重试；
//   - 写失败（如 ERROR_BROKEN_PIPE）视为工具退出，断开句柄，下次推送重连。
//
// PushLyric 可被多个 goroutine（stateChan 与 TimeChan 循环）并发调用，
// 内部用 Mutex 保护句柄与节流状态。
type LyricPipeWriter struct {
	mu sync.Mutex

	handle windows.Handle // 0 表示未连接

	lastPrimary   string // 上次成功推送的内容（节流去重）
	lastSecondary string

	backoff     time.Duration // 当前退避间隔
	lastAttempt time.Time     // 上次连接尝试时间
}

// NewLyricPipeWriter 创建管道写入器（懒连接，首次 PushLyric 才尝试连接）。
func NewLyricPipeWriter() *LyricPipeWriter {
	return &LyricPipeWriter{backoff: time.Second}
}

// PushLyric 推送一行歌词。内容与上次成功推送相同时跳过（节流），
// 避免每个 tick 都写管道；工具未启动时按退避策略由后续推送重试。
func (w *LyricPipeWriter) PushLyric(primary, secondary string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	changed := primary != w.lastPrimary || secondary != w.lastSecondary

	if w.handle == 0 {
		if !w.tryConnectLocked() {
			// 工具未启动：内容保持待推送状态，退避到期后由下次推送重试
			return
		}
	}

	if !changed {
		return
	}

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(pipeLyricMsg{
		Type:      "lyric",
		Primary:   primary,
		Secondary: secondary,
	}); err != nil {
		slog.Error("Taskbar lyric pipe: encode message failed", "error", err)
		return
	}

	var written uint32
	if err := windows.WriteFile(w.handle, buf.Bytes(), &written, nil); err != nil {
		// 工具退出或管道断开（ERROR_BROKEN_PIPE 等）：断开，下次推送重连；
		// 同时清空节流状态，使当前内容保持待推送
		if errors.Is(err, windows.ERROR_BROKEN_PIPE) {
			slog.Debug("Taskbar lyric pipe: peer closed (ERROR_BROKEN_PIPE), reconnect on next push")
		} else {
			slog.Debug("Taskbar lyric pipe: write failed, reconnect on next push", "error", err)
		}
		w.closeLocked()
		w.lastPrimary, w.lastSecondary = "", ""
		return
	}

	// 写入成功，更新节流状态
	w.lastPrimary = primary
	w.lastSecondary = secondary
}

// tryConnectLocked 尝试连接命名管道。受退避控制，退避期内直接返回 false。
// 调用方需持有 mu。
func (w *LyricPipeWriter) tryConnectLocked() bool {
	now := time.Now()
	if !w.lastAttempt.IsZero() && now.Sub(w.lastAttempt) < w.backoff {
		return false // 退避中，等待下次推送再试
	}
	w.lastAttempt = now

	pathPtr, err := windows.UTF16PtrFromString(taskbarPipeName)
	if err != nil {
		return false
	}

	// C++ server 正常阻塞等待时，同步模式 CreateFile 立即返回
	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE,
		nil,
		windows.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		w.backoff *= 2
		if w.backoff > taskbarPipeMaxBackoff {
			w.backoff = taskbarPipeMaxBackoff
		}
		slog.Debug("Taskbar lyric pipe: connect failed (tool not running)", "error", err, "backoff", w.backoff.String())
		return false
	}

	w.handle = handle
	w.backoff = time.Second
	slog.Info("Taskbar lyric pipe: connected", "pipe", taskbarPipeName)
	return true
}

// closeLocked 关闭管道句柄（调用方需持有 mu）。
func (w *LyricPipeWriter) closeLocked() {
	if w.handle != 0 {
		_ = windows.CloseHandle(w.handle)
		w.handle = 0
	}
}

// Close 关闭管道，释放句柄。应用退出时调用。
func (w *LyricPipeWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closeLocked()
	return nil
}
