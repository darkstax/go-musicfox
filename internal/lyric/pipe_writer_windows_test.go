//go:build windows

package lyric

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// captureConfigWire 通过匿名管道捕获 sendConfigLocked 写入的 JSON 行：
// 后台 goroutine 阻塞读 → 调用 trigger（注入写句柄并补发）→ 测试关闭写端
// 驱动读循环以 ERROR_BROKEN_PIPE 结束。返回按行解析后的 JSON 对象列表。
// （vendor 的 x/sys 无 PeekNamedPipe，匿名管道只能阻塞读，用 goroutine +
// channel + select 超时控制；trigger 闭包内完成写入。）
func captureConfigWire(t *testing.T, w *LyricPipeWriter, timeout time.Duration) []map[string]any {
	t.Helper()

	var read, write windows.Handle
	if err := windows.CreatePipe(&read, &write, nil, 0); err != nil {
		t.Fatalf("CreatePipe: %v", err)
	}

	type result struct {
		data []byte
	}
	done := make(chan result, 1)
	go func() {
		var buf []byte
		chunk := make([]byte, 4096)
		for {
			var n uint32
			err := windows.ReadFile(read, chunk, &n, nil)
			buf = append(buf, chunk[:n]...)
			if err != nil {
				done <- result{buf}
				return
			}
		}
	}()

	// 注入写句柄并触发补发（同包测试直接访问私有字段，绕过真实命名管道）；
	// 随后把 writer 的引用摘掉，写端由本函数唯一持有并关闭，避免双重 CloseHandle。
	w.mu.Lock()
	w.handle = write
	w.sendConfigLocked()
	w.handle = 0
	w.mu.Unlock()
	if err := windows.CloseHandle(write); err != nil {
		t.Fatalf("CloseHandle(write): %v", err)
	}
	t.Cleanup(func() { windows.CloseHandle(read) })

	select {
	case r := <-done:
		var out []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(r.data)), "\n") {
			if line == "" {
				continue
			}
			var msg map[string]any
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				t.Fatalf("JSON 解析失败: %v (line=%q)", err, line)
			}
			out = append(out, msg)
		}
		return out
	case <-time.After(timeout):
		// 超时分支先关读端，驱动后台阻塞 ReadFile 退出（审查 Y6），
		// 避免 goroutine 泄漏到测试结束后仍持有句柄；
		// 读端由本函数接管，t.Cleanup 仍会再 Close（对已关闭句柄为幂等错误，忽略）。
		_ = windows.CloseHandle(read)
		t.Fatal("读取管道数据超时")
		return nil
	}
}

// TestSetTaskbarConfigColorsAlwaysSent 覆盖新语义：颜色 key 始终下发，
// 留空下发空串（C++ 侧据此回到"跟随主题"），显式设置下发固定色。
func TestSetTaskbarConfigColorsAlwaysSent(t *testing.T) {
	w := NewLyricPipeWriter()
	w.SetTaskbarConfig("auto", "Microsoft YaHei UI", 14, 14, "", "")
	cfg := w.taskbarConfig
	if v, ok := cfg["color_primary"]; !ok {
		t.Fatal("color_primary 应始终下发（留空 = 跟随主题语义），实际缺失")
	} else if v != "" {
		t.Errorf("留空应下发空串: color_primary = %q, want \"\"", v)
	}
	if v, ok := cfg["color_secondary"]; !ok {
		t.Fatal("color_secondary 应始终下发，实际缺失")
	} else if v != "" {
		t.Errorf("留空应下发空串: color_secondary = %q, want \"\"", v)
	}

	// 显式颜色：原样下发
	w.SetTaskbarConfig("auto", "Microsoft YaHei UI", 14, 14, "0xFF4FC3F7", "0xB31A1A1A")
	if w.taskbarConfig["color_primary"] != "0xFF4FC3F7" || w.taskbarConfig["color_secondary"] != "0xB31A1A1A" {
		t.Errorf("显式颜色应原样下发: %v", w.taskbarConfig)
	}

	// 从显式改回留空：key 仍在且值为空串（旧语义下 key 消失 → C++ 缓存只覆盖
	// 不清空，无法取消显式覆盖）
	w.SetTaskbarConfig("auto", "Microsoft YaHei UI", 14, 14, "", "")
	if v, ok := w.taskbarConfig["color_primary"]; !ok || v != "" {
		t.Errorf("改回留空应下发空串取消覆盖: got (%q,%v)", v, ok)
	}
}

// TestSendConfigLockedCapturesJSON 完整链路上线验证：连接态 writer →
// sendConfigLocked → 管道字节流 → JSON 断言（含空串颜色 key —— C++ 侧
// 据此清除显式覆盖、回到跟随主题）。
func TestSendConfigLockedCapturesJSON(t *testing.T) {
	w := NewLyricPipeWriter()
	w.SetTaskbarConfig("center", "Microsoft YaHei UI", 20, 13, "", "0xFF00FF00")

	msgs := captureConfigWire(t, w, 5*time.Second)
	if len(msgs) != 1 {
		t.Fatalf("应恰有 1 条 config 消息, got %d", len(msgs))
	}
	msg := msgs[0]
	if msg["type"] != "config" {
		t.Fatalf("type = %v, want config", msg["type"])
	}
	cfg, ok := msg["config"].(map[string]any)
	if !ok {
		t.Fatalf("config 字段缺失或类型错误: %v", msg["config"])
	}

	// 关键断言：留空颜色以空串形式在线上传输（旧实现整个 key 缺失，C++
	// lastConfig 只覆盖不清空 → 无法回到跟随主题）
	v, ok := cfg["color_primary"]
	if !ok {
		t.Error("上线 JSON 缺少 color_primary（留空必须下发空串表达跟随主题）")
	} else if v != "" {
		t.Errorf("color_primary = %v, want 空串", v)
	}
	if cfg["color_secondary"] != "0xFF00FF00" {
		t.Errorf("color_secondary = %v, want 0xFF00FF00", cfg["color_secondary"])
	}
	if cfg["window_alignment"] != "2" || cfg["size_primary"] != "20" || cfg["size_secondary"] != "13" {
		t.Errorf("其余配置透传错误: %v", cfg)
	}
	if cfg["font_family"] != "Microsoft YaHei UI" {
		t.Errorf("font_family = %v", cfg["font_family"])
	}
}

// TestAlignmentCodeMapping 对齐方式字符串 → C++ 数字码映射（含未知回退 auto）。
func TestAlignmentCodeMapping(t *testing.T) {
	cases := map[string]string{"left": "1", "center": "2", "right": "3", "auto": "0", "": "0", "bogus": "0"}
	for in, want := range cases {
		if got := taskbarAlignmentCode(in); got != want {
			t.Errorf("taskbarAlignmentCode(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSanitizeTaskbarColor 覆盖审查修复 R1 的源头校验：合法 hex（含/不含
// 0x 前缀、6/8 位）原样透传；空串与 theme/auto 关键字放行（C++ 侧同义：
// 清除覆盖回跟随）；非法值（纯十进制短串、其它长度、非 hex 字符、9 位）
// 按空串下发（回到跟随主题）。
func TestSanitizeTaskbarColor(t *testing.T) {
	valid := []string{"", "FFFFFFFF", "FF4FC3F7", "0xFFFFFFFF", "0xff4fc3f7", "4FC3F7", "0x1A2b3C", "000000", "theme", "AUTO"}
	for _, v := range valid {
		if got := sanitizeTaskbarColor("taskbarColorPrimary", v); got != v {
			t.Errorf("合法值应原样透传: %q → %q", v, got)
		}
	}
	// 首尾空白与 C++ 侧 trim 对齐后仍按 trim 结果判定（审查 N2）。
	if got := sanitizeTaskbarColor("taskbarColorPrimary", "  FF4FC3F7  "); got != "  FF4FC3F7  " {
		t.Errorf("含空白合法值应放行（C++ 侧 trim）: %q", got)
	}
	invalid := []string{"abc", "12345", "4FC3F7890", "GGGGGG", "0x", "0x12345", "#FFFFFF", "FF4FC3F"}
	for _, v := range invalid {
		if got := sanitizeTaskbarColor("taskbarColorPrimary", v); got != "" {
			t.Errorf("非法值应按空串下发: %q → %q", v, got)
		}
	}
}

// TestSetTaskbarConfigInvalidColorBecomesEmpty 集成断言：非法颜色经
// SetTaskbarConfig 后在 config map 里变为空串（下发即跟随）。
func TestSetTaskbarConfigInvalidColorBecomesEmpty(t *testing.T) {
	w := NewLyricPipeWriter()
	w.SetTaskbarConfig("auto", "Microsoft YaHei UI", 14, 14, "4FC3F7890", "abc")
	if w.taskbarConfig["color_primary"] != "" || w.taskbarConfig["color_secondary"] != "" {
		t.Errorf("非法颜色应被替换为空串: %v", w.taskbarConfig)
	}
	w.SetTaskbarConfig("auto", "Microsoft YaHei UI", 14, 14, "FF4FC3F7", "0xFFFFFFFF")
	if w.taskbarConfig["color_primary"] != "FF4FC3F7" || w.taskbarConfig["color_secondary"] != "0xFFFFFFFF" {
		t.Errorf("合法颜色应原样下发: %v", w.taskbarConfig)
	}
}

// TestEqualStringMap 覆盖"空串值仍参与比较"（颜色 key 恒在后的变更检测依赖它）。
func TestEqualStringMap(t *testing.T) {
	a := map[string]string{"color_primary": "", "x": "1"}
	b := map[string]string{"color_primary": "0xFFFFFFFF", "x": "1"}
	if equalStringMap(a, b) {
		t.Error("空串与显式色应判定为不相等（触发补发）")
	}
	if !equalStringMap(a, map[string]string{"x": "1", "color_primary": ""}) {
		t.Error("同键同值（含空串）应判定为相等")
	}
}
