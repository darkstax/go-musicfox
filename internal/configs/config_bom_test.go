package configs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	toml "github.com/pelletier/go-toml/v2"
	tomledit "github.com/pelletier/go-toml/v2/unstable/edit"
)

// goTOMLV2RejectedBOM pins the upstream constraint that motivated stripping the
// BOM before parsing: neither go-toml/v2 nor its edit parser accepts a leading
// UTF-8 BOM. If this test ever starts failing, the BOM stripping below may be
// removable.
func goTOMLV2RejectedBOM(t *testing.T, data []byte) {
	t.Helper()
	var m map[string]any
	if err := toml.Unmarshal(data, &m); err == nil {
		t.Fatalf("go-toml/v2 unexpectedly accepted BOM; revisit stripBOM")
	}
	if _, err := tomledit.Parse(data); err == nil {
		t.Fatalf("go-toml/v2 edit parser unexpectedly accepted BOM; revisit stripBOM")
	}
}

func TestUpgradeConfigAcceptsBOMPrefixedUserConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const body = "# User configuration\n[main]\nenableMouseEvent = false\n"
	// Write a UTF-8 BOM followed by the config body, as Notepad/PowerShell
	// rewrites on Windows do.
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...), 0o600); err != nil {
		t.Fatal(err)
	}
	goTOMLV2RejectedBOM(t, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...))

	added, err := UpgradeConfig(path)
	if err != nil {
		t.Fatalf("UpgradeConfig() error = %v", err)
	}
	if added == 0 {
		t.Fatal("UpgradeConfig() added no built-in defaults")
	}

	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	// The BOM must be preserved: silently dropping it would change the byte
	// sequence other tools rely on.
	if !strings.HasPrefix(string(written), "\ufeff") {
		t.Fatalf("UpgradeConfig() dropped the leading BOM:\n%x", written[:min(len(written), 16)])
	}
	if !strings.Contains(string(written), "# User configuration\n[main]\nenableMouseEvent = false") {
		t.Fatalf("UpgradeConfig() changed existing content:\n%s", written)
	}
	if !strings.Contains(string(written), "loadingSeconds = 2") {
		t.Fatalf("UpgradeConfig() did not append built-in defaults:\n%s", written)
	}
}

func TestUpgradeConfigBOMPrefixedIsIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const body = "[main]\nenableMouseEvent = false\n"
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeConfig(path); err != nil {
		t.Fatalf("first UpgradeConfig() error = %v", err)
	}
	first, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := UpgradeConfig(path)
	if err != nil {
		t.Fatalf("second UpgradeConfig() error = %v", err)
	}
	if again != 0 {
		t.Fatalf("second added key count = %d, want 0", again)
	}
	second, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Fatalf("second UpgradeConfig() changed TOML:\n%s", second)
	}
	// Exactly one BOM must remain.
	if got := strings.Count(string(second), "\ufeff"); got != 1 {
		t.Fatalf("BOM count = %d, want 1:\n%x", got, second[:min(len(second), 16)])
	}
}

func TestSetTOMLValueAcceptsBOMAndPreservesIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const body = "[theme]\nactiveTheme = \"Default\"\n"
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetTOMLValue(path, []string{"theme", "activeTheme"}, "Nord"); err != nil {
		t.Fatalf("SetTOMLValue() error = %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(written), "\ufeff") {
		t.Fatalf("SetTOMLValue() dropped the leading BOM:\n%x", written[:min(len(written), 16)])
	}
	if !strings.Contains(string(written), "activeTheme = \"Nord\"") {
		t.Fatalf("SetTOMLValue() did not update value:\n%s", written)
	}
}

func TestConfigWithBOMLoadsInKoanf(t *testing.T) {
	// Sanity: the koanf/pelletier-v1 config loader tolerates BOM, so the main
	// TUI path never failed on this file; only upgrade-config did.
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	const body = "[main]\nenableMouseEvent = false\n"
	if err := os.WriteFile(path, append([]byte{0xEF, 0xBB, 0xBF}, []byte(body)...), 0o600); err != nil {
		t.Fatal(err)
	}
	conf, err := NewConfigFromTomlFile(path)
	if err != nil {
		t.Fatalf("NewConfigFromTomlFile() error = %v", err)
	}
	if conf.Main.EnableMouseEvent {
		t.Fatal("BOM-prefixed user value was not applied")
	}
}
