//go:build windows

package lyric

import (
	"os"
	"path/filepath"
	"testing"
)

// 测试 resolveTaskbarLyricsBinFrom 的搜索优先级：
// 配置指定路径 > 安装目录 > musicfox 同目录（PATH 分支依赖环境，不单测）
func TestResolveTaskbarLyricsBinFrom(t *testing.T) {
	dir := t.TempDir()
	cfgBin := filepath.Join(dir, "cfg", "taskbar-lyrics.exe")
	installed := filepath.Join(dir, "installed", "taskbar-lyrics.exe")
	sameDir := filepath.Join(dir, "exedir", "taskbar-lyrics.exe")

	mustWrite(t, cfgBin)
	mustWrite(t, installed)
	mustWrite(t, sameDir)

	// 1. 配置路径优先
	if bin, ok := resolveTaskbarLyricsBinFrom(cfgBin, filepath.Join(dir, "exedir"), installed); !ok || bin != cfgBin {
		t.Errorf("配置路径应优先，got %q ok=%v", bin, ok)
	}
	// 2. 配置为空 → 安装目录优先
	if bin, ok := resolveTaskbarLyricsBinFrom("", filepath.Join(dir, "exedir"), installed); !ok || bin != installed {
		t.Errorf("安装目录应优先于同目录，got %q ok=%v", bin, ok)
	}
	// 3. 配置与安装目录都空 → 同目录
	os.Remove(cfgBin)
	os.Remove(installed)
	if bin, ok := resolveTaskbarLyricsBinFrom("", filepath.Join(dir, "exedir"), ""); !ok || bin != sameDir {
		t.Errorf("同目录应兜底，got %q ok=%v", bin, ok)
	}
	// 4. 全部不存在（PATH 无 taskbar-lyrics.exe 时）
	os.Remove(sameDir)
	if _, ok := resolveTaskbarLyricsBinFrom("", filepath.Join(dir, "exedir"), ""); ok {
		t.Error("全部不存在时不应找到（PATH 兜底仅当环境恰好有同名 exe）")
	}
	// 5. 目录而非文件
	mustWrite(t, cfgBin)
	os.Remove(cfgBin)
	if err := os.MkdirAll(cfgBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolveTaskbarLyricsBinFrom(cfgBin, filepath.Join(dir, "exedir"), installed); ok {
		t.Error("目录不应被当作可执行文件")
	}
}

func mustWrite(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
