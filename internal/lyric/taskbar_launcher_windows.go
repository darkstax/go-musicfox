//go:build windows

package lyric

import (
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

// EnsureTaskbarLyricsRunning 确保 Taskbar-Lyrics 工具在运行：
// 按顺序搜索可执行文件（配置指定路径 → 安装目录 → musicfox 同目录 → PATH），
// 找到且未运行时后台启动它。已运行时静默跳过（互斥锁防多开，避免弹框）。
// 返回是否成功确保其可用（找到文件即视为成功，启动失败返回错误）。
func EnsureTaskbarLyricsRunning(binCfg string) bool {
	bin, ok := resolveTaskbarLyricsBin(binCfg)
	if !ok {
		slog.Warn("Taskbar-Lyrics: 未找到可执行文件，任务栏歌词不会自动启动",
			"searched", "taskbarPipeBin > %LOCALAPPDATA%\\Programs\\Taskbar-Lyrics > musicfox 同目录 > PATH")
		return false
	}
	if isTaskbarLyricsRunning() {
		slog.Debug("Taskbar-Lyrics: 已在运行，跳过启动", "bin", bin)
		return true
	}
	cmd := exec.Command(bin)
	if err := cmd.Start(); err != nil {
		slog.Warn("Taskbar-Lyrics: 启动失败", "bin", bin, "error", err)
		return false
	}
	// detach：不 Wait，进程独立运行（工具自身管理生命周期）
	_ = cmd.Process.Release()
	slog.Info("Taskbar-Lyrics: 已自动启动", "bin", bin)
	return true
}

// resolveTaskbarLyricsBin 按优先级搜索 Taskbar-Lyrics 可执行文件。
// 顺序：1) 配置指定路径  2) 安装目录 %LOCALAPPDATA%\Programs\Taskbar-Lyrics
//  3. musicfox 自身所在目录  4) PATH
func resolveTaskbarLyricsBin(binCfg string) (string, bool) {
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(exe)
	}
	installed := filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs", "Taskbar-Lyrics", "taskbar-lyrics.exe")
	return resolveTaskbarLyricsBinFrom(binCfg, exeDir, installed)
}

// resolveTaskbarLyricsBinFrom 可注入版（便于单测）：exeDir 为 musicfox 所在目录，installed 为安装目录候选。
func resolveTaskbarLyricsBinFrom(binCfg, exeDir, installed string) (string, bool) {
	candidates := []string{binCfg, installed}
	if exeDir != "" {
		candidates = append(candidates, filepath.Join(exeDir, "taskbar-lyrics.exe"))
	}
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if info, err := os.Stat(c); err == nil && !info.IsDir() {
			return c, true
		}
	}
	// PATH 兜底
	if p, err := exec.LookPath("taskbar-lyrics.exe"); err == nil {
		return p, true
	}
	return "", false
}

// isTaskbarLyricsRunning 枚举进程，检查 taskbar-lyrics.exe 是否在运行
// （进程名精确匹配，忽略路径；大小写不敏感）。
func isTaskbarLyricsRunning() bool {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		slog.Warn("Taskbar-Lyrics: 进程枚举失败", "error", err)
		return false // 保守：枚举失败时默认尝试启动（互斥锁会兜底）
	}
	defer windows.CloseHandle(snapshot)

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		name := windows.UTF16ToString(entry.ExeFile[:])
		if strings.EqualFold(name, "taskbar-lyrics.exe") {
			return true
		}
	}
	return false
}
