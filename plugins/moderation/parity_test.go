package moderation

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/OnyxAxisOwO/ObsidianArc/internal/settings"
)

func TestBrowserPluginSettingKeysMatchGoDefinitions(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "plugins", "moderation", "moderation.plugin.ts"))
	if err != nil {
		t.Fatalf("read browser plugin: %v", err)
	}
	re := regexp.MustCompile(`key:\s*'(moderation\.[a-z0-9_]+)'`)
	matches := re.FindAllStringSubmatch(string(raw), -1)
	var browserKeys []string
	for _, m := range matches {
		browserKeys = append(browserKeys, m[1])
	}
	slices.Sort(browserKeys)
	browserKeys = slices.Compact(browserKeys)

	var goKeys []string
	for _, def := range settings.DefinitionsOf(Name) {
		goKeys = append(goKeys, def.Key)
	}
	slices.Sort(goKeys)

	if !slices.Equal(browserKeys, goKeys) {
		t.Fatalf("moderation setting keys drift:\n  go:      %v\n  browser: %v", goKeys, browserKeys)
	}
}
