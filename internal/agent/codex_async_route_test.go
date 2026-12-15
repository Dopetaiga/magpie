package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Codex app's app-server reads its config.toml as it starts, so one
// running keeps the background-compaction feature as it was when magpie's
// Sync wrote the file — the turn's feature tag stayed async_compaction
// false on every new thread until Codex was quit whole (#10342). The
// route counts the feature's value now, so a change ends the running
// app-servers the way the route's changes do.
func TestCodexAppRouteCountsAsyncCompaction(t *testing.T) {
	_, read := codexHome(t, "", "model = \"gpt-a\"\n")
	before, _, known := codexAppRoute()
	if !known || strings.Contains(before, "features.async_compaction") {
		t.Fatalf("no feature in the config: route %q", before)
	}
	// the Sync's write: the feature on
	path := filepath.Join(read0(), "config.toml")
	if err := os.WriteFile(path, []byte("model = \"gpt-a\"\n[features]\nasync_compaction = true\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	on, _, _ := codexAppRoute()
	if !strings.Contains(on, "features.async_compaction=true") {
		t.Fatalf("the feature on is not in the route:\n%s", on)
	}
	// and off again: the value, not merely the key's being there, counts
	if err := os.WriteFile(path, []byte("model = \"gpt-a\"\n[features]\nasync_compaction = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	off, _, _ := codexAppRoute()
	if !strings.Contains(off, "features.async_compaction=false") || off == on {
		t.Fatalf("false reads as true:\n%s\nwas\n%s", off, on)
	}
	// the config not carrying the feature at all reads as its own value
	if err := os.WriteFile(path, []byte("model = \"gpt-a\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	none, _, _ := codexAppRoute()
	if none == on || none == off {
		t.Fatalf("the feature's absence reads as a value:\n%s", none)
	}
	_ = read
}

// read0 is the sandbox home codexHome set up, read back from the
// environment it left in place.
func read0() string {
	home, _ := homes()
	return filepath.Join(home, ".codex")
}
