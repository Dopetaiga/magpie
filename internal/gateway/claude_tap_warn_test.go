package gateway

import (
	"bytes"
	"encoding/json"
	"log"
	"path/filepath"
	"strings"
	"testing"
)

// A run whose guard never goes live — a Claude Code that takes no
// --preload never puts the guard file's per-turn safeguards in (2.1.339's
// AOT build, #9445) — goes on with the safeguards it started with, and is
// said once in the log, not on every turn.
func TestSetSafeguardsWarnsOnceWithoutTheTap(t *testing.T) {
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	guard := filepath.Join(t.TempDir(), "guard.json")
	with := func(z string) json.RawMessage {
		return json.RawMessage(`[{"classifier_context":{"git_state":{"cwd":"/w"},"shed":"` + z + `"}}]`)
	}
	r := &subscriptionRun{tui: true, model: "claude-opus-5-5", guard: guard, safeguards: with("1")}
	req := &Request{Safeguards: with("2")}
	if err := r.setSafeguards(req); err != nil {
		t.Fatalf("first: %v", err)
	}
	if err := r.setSafeguards(req); err != nil {
		t.Fatalf("second: %v", err)
	}
	if got := strings.Count(logs.String(), "loads no --preload"); got != 1 {
		t.Fatalf("warned %d times:\n%s", got, logs.String())
	}
}
