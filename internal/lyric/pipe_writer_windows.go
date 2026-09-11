//go:build windows

package lyric

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

// taskbarPipeName 是 Taskbar-Lyrics 独立 EXE 的命名管道名称（协议已冻结）。
const taskbarPipeName = `\\.\pipe\go-musicfox.lyric.v1`

// taskbarColorRe 校验颜色配置格式（审查修复 R1，与 C++ 侧 ParseColorValue 对齐）：
// 可选 0x/0X 前缀 + 恰好 6 位十六进制（RRGGBB，C++ 侧自动补 FF alpha）
// 或 8 位十六进制（AARRGGBB）。
var taskbarColorRe = regexp.MustCompile(`^(?:0[xX])?[0-9A-Fa-f]{6}(?:[0-9A-Fa-f]{2})?$`)

// isTaskbarColorValid 空串（跟随主题）、theme/auto 关键字（C++ 侧同义：清除
// 覆盖回到跟随，大小写不敏感）与合法 hex 均放行，其余非法。
func isTaskbarColorValid(value string) bool {
	value = strings.TrimSpace(value) // 与 C++ 侧 ParseColorValue 的 trim 对齐（审查 N2）
	if value == "" {
		return true
	}
	lower := strings.ToLower(value)
	if lower == "theme" || lower == "auto" {
		return true
	}
	return taskbarColorRe.MatchString(value)
}

// sanitizeTaskbarColor 轻量颜色格式校验：空串/theme/auto/合法 hex 原样返回；
// 非法值 slog.Warn 一次并按空串下发（回到跟随主题）——避免非法值在
// C++ 侧被静默忽略（用户感知为“配了颜色没反应”，日志也不同步）。
// 注：选择“按空串下发”而非“原样下发”，是因为 C++ 侧对非法值的最终行为
// 就是保持当前值，不如在源头显式回到确定的跟随态。
func sanitizeTaskbarColor(key, value string) string {
	if isTaskbarColorValid(value) {
		return value
	}
	slog.Warn("Taskbar lyric: invalid color config, sent as empty (follow system theme)",
		"key", key, "value", value)
	return ""
}

// taskbarPipeMaxBackoff 是连接失败重试的最大退避间隔。
const taskbarPipeMaxBackoff = 5 * time.Second

// pipeLyricMsg 是推送到管道的 JSON Lines 消息（每行一个 JSON 对象，UTF-8）。
type pipeLyricMsg struct {
	Type      string `json:"type"`
	Primary   string `json:"primary"`
	Secondary string `json:"secondary"`
}

// pipeConfigMsg 是推送到管道的 config 消息，携带任务栏歌词窗口配置。
// 注意：config 内所有值均为字符串（C++ setConfig 分发表接收 string）。
type pipeConfigMsg struct {
	Type   string            `json:"type"`
	Config map[string]string `json:"config"`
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

	taskbarConfig map[string]string // 任务栏歌词窗口配置（连接建立后自动补发）

	backoff     time.Duration // 当前退避间隔
	lastAttempt time.Time     // 上次连接尝试时间
}

// NewLyricPipeWriter 创建管道写入器（懒连接，首次 PushLyric 才尝试连接）。
func NewLyricPipeWriter() *LyricPipeWriter {
	return &LyricPipeWriter{backoff: time.Second}
}

// SetTaskbarConfig 设置任务栏歌词窗口配置（对齐、字体、字号、颜色），
// 并转成字符串键值写入 config map（对齐方式映射为 C++ 语义数字码）。
// 颜色 key 始终下发：留空 = 跟随系统主题，非空 = 固定颜色覆盖；
// 非法格式按留空处理并告警（见 sanitizeTaskbarColor，审查修复 R1）。
// 配置只在设置时发送；若此时尚未连接，连接（含重连）成功后自动补发。
func (w *LyricPipeWriter) SetTaskbarConfig(alignment, fontFamily string, sizePrimary, sizeSecondary int, colorPrimary, colorSecondary string) {
	w.mu.Lock()
	defer w.mu.Unlock()

	cfg := map[string]string{
		"window_alignment": taskbarAlignmentCode(alignment),
		"font_family":      fontFamily,
		"size_primary":     strconv.Itoa(sizePrimary),
		"size_secondary":   strconv.Itoa(sizeSecondary),
	}
	// 颜色：始终下发（含空串）。留空时下发 ""，C++ 侧据此回到
	// “跟随 Windows 浅色/深色主题自动选色”；非空 = 固定颜色覆盖。
	// （旧语义“非空才下发”无法表达“改回留空”，C++ 侧 config 缓存只覆盖
	// 不清空，会残留上次的显式颜色，故改为全量下发。）
	cfg["color_primary"] = sanitizeTaskbarColor("taskbarColorPrimary", colorPrimary)
	cfg["color_secondary"] = sanitizeTaskbarColor("taskbarColorSecondary", colorSecondary)
	if equalStringMap(w.taskbarConfig, cfg) {
		return // 配置未变化
	}
	w.taskbarConfig = cfg
	if w.handle != 0 {
		w.sendConfigLocked()
	}
}

// equalStringMap 比较两个字符串 map 是否完全一致（nil 视为空）。
func equalStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// taskbarAlignmentCode 将配置中的对齐方式字符串映射为 C++ 语义数字码
// （0=auto 1=left 2=center 3=right），未知值回退为 auto。
func taskbarAlignmentCode(alignment string) string {
	switch alignment {
	case "left":
		return "1"
	case "center":
		return "2"
	case "right":
		return "3"
	default:
		return "0"
	}
}

// sendConfigLocked 写入 config 消息（调用方需持有 mu；
// 未连接或尚无配置时跳过，连接建立后自动补发）。
func (w *LyricPipeWriter) sendConfigLocked() {
	if w.handle == 0 || len(w.taskbarConfig) == 0 {
		return
	}
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(pipeConfigMsg{Type: "config", Config: w.taskbarConfig}); err != nil {
		slog.Error("Taskbar lyric pipe: encode config message failed", "error", err)
		return
	}
	var written uint32
	if err := windows.WriteFile(w.handle, buf.Bytes(), &written, nil); err != nil {
		// config 不做重试/节流：写失败由后续 PushLyric 触发重连，重连成功后自动补发
		slog.Debug("Taskbar lyric pipe: config write failed", "error", err)
	}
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
		// 刚建立连接（含重连/工具重启）：读端无任何历史状态，当前行必须重发，
		// 否则任务栏会停留在占位文本直到下一次歌词行变化
		changed = true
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
	// 连接（含重连）成功后自动补发 config，保证先开 musicfox 后开 Taskbar-Lyrics 时配置不丢
	w.sendConfigLocked()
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
