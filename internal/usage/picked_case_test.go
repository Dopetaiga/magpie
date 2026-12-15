package usage

import (
	"testing"
	"time"
)

// A model's group key names the model as vendors agree on it, so a model
// the gateway called glm-5.4 and a session log called GLM-5.4 count as
// the one group (#10290), whatever spelling each row carried; the group
// keeps the row's spelling, and a genuinely different model stays apart.
func TestPickedKeyCountsOneModelAsOneGroup(t *testing.T) {
	key, shown := pickedKey("zhipu", "glm-5.4", "", nil)
	if shown != "glm-5.4" {
		t.Fatalf("shown %q", shown)
	}
	key2, shown2 := pickedKey("zhipu", "GLM-5.4", "", nil)
	if key2 != key {
		t.Fatalf("the two spellings made two keys: %q and %q", key, key2)
	}
	if shown2 != "GLM-5.4" {
		t.Fatalf("the log row's spelling is gone: %q", shown2)
	}
	// a genuinely different model is still its own group
	if other, _ := pickedKey("zhipu", "glm-5.3", "", nil); other == key {
		t.Fatalf("glm-5.3 counted as %q", key)
	}
}

// through the summary: a gateway row and a session-log row of one model
// under two spellings are one Models group with both rows' counts.
func TestSummaryJoinsModelCase(t *testing.T) {
	now := time.Now()
	rows := []Row{
		{Record: Record{Provider: "zhipu", Model: "glm-5.4", Input: 10, Output: 5, Time: now}, Source: "log"},
		{Record: Record{Provider: "zhipu", Model: "GLM-5.4", Input: 20, Output: 8, Time: now}, Source: "log"},
		{Record: Record{Provider: "zhipu", Model: "glm-5.3", Input: 1, Output: 1, Time: now}, Source: "log"},
	}
	s := direct(All, now, rows)
	if len(s.Models) != 2 {
		t.Fatalf("%d model groups: %+v", len(s.Models), s.Models)
	}
	byID := map[string]Group{}
	for _, g := range s.Models {
		byID[g.ID] = g
	}
	one, ok := byID["zhipu/glm-5.4"]
	if !ok {
		t.Fatalf("the joined group is missing: %+v", byID)
	}
	if one.Totals.Input != 30 || one.Totals.Output != 13 {
		t.Fatalf("joined totals: %+v", one.Totals)
	}
	if _, ok := byID["zhipu/glm-5.3"]; !ok {
		t.Fatalf("glm-5.3 is not its own group: %+v", byID)
	}
}
