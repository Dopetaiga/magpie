package provider

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
)

// A routing group's own compact is the auto_compact_token_limit Codex is
// told for its entry (#9258), as Claude Code's list carries it: the user
// set it on the group, over what the members' provider says. The finder
// the codex catalog builder kept answered Group{} always, so the group's
// own was never read and the members' word stood in.
func TestCodexCatalogKeepsTheGroupsCompact(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	os.MkdirAll(filepath.Join(cache, "magpie"), 0o755)
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"codexcat":{"models":{"gpt-6.2-sol":{"id":"gpt-6.2-sol","limit":{"context":400000}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := Save(Provider{ID: "relay", Name: "Relay", Key: "k", Chat: "http://127.0.0.1:1/v1",
		Models: []string{"gpt-6.2-sol"}}); err != nil {
		t.Fatal(err)
	}
	if err := SetModelCompacts("relay", map[string]int{"*": 300000}); err != nil {
		t.Fatal(err)
	}
	if err := SaveGroup(Group{ID: "compact-probe", Name: "Compact probe",
		Members: []string{"relay/gpt-6.2-sol"}, Compact: 250000}); err != nil {
		t.Fatal(err)
	}
	shown, _ := CatalogFor("codex")
	shown = append(shown, Entry{ID: "group/compact-probe", Model: "group/compact-probe", Name: "Compact probe", Group: "compact-probe", Provider: &Provider{ID: "relay"}})
	for _, m := range CodexCatalog(shown) {
		switch m.ID {
		case "group/compact-probe":
			if m.Compact != 250000 {
				t.Errorf("the group's own compact: %d, want 250000", m.Compact)
			}
		case "relay/gpt-6.2-sol":
			if m.Compact != 300000 {
				t.Errorf("the provider's word for its model: %d, want 300000", m.Compact)
			}
		}
	}
}
