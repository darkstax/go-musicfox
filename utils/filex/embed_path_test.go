package filex

import (
	"strings"
	"testing"
)

func TestEmbedPathUsesSlashes(t *testing.T) {
	got := EmbedPath("embed", "themes", "default.toml")
	if want := "embed/themes/default.toml"; got != want {
		t.Fatalf("EmbedPath() = %q, want %q", got, want)
	}
	// The result must be usable as an embed.FS key on every OS (no backslashes).
	if strings.ContainsRune(got, '\\') {
		t.Fatalf("EmbedPath() produced a platform separator: %q", got)
	}
}

const builtinEmbedThemesDir = "embed/themes"

func TestReadEmbeddedThemeAcrossSeparators(t *testing.T) {
	// Regression: filepath.Join yields backslash separators on Windows and
	// embed.FS keys are slash-only, so built-in theme reads failed there.
	// Reading via EmbedPath must work on all platforms.
	data, err := ReadFileFromEmbed(EmbedPath(builtinEmbedThemesDir, "default.toml"))
	if err != nil {
		t.Fatalf("ReadFileFromEmbed() error = %v", err)
	}
	if !strings.Contains(string(data), "name = \"Default\"") {
		t.Fatalf("unexpected embedded theme content:\n%s", data)
	}
	entries, err := ReadDirFromEmbed(builtinEmbedThemesDir)
	if err != nil {
		t.Fatalf("ReadDirFromEmbed() error = %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("embedded themes directory is empty")
	}
}
