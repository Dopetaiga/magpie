package gateway

import (
	"cmp"
	"maps"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// #11760: a client can act on either done event before it sees how the
// stream ended. Check each event against the item that opened the call.
func TestResponsesInterruptedFunction(t *testing.T) {
	type call struct {
		id, namespace string
		deltas        []string
		want          string // empty if interrupted before the arguments arrived in full
	}
	type ending struct{ stop, status, reason string }
	type searches struct {
		query string // a search already shown
		count int    // total reported at the end
	}
	check := func(t *testing.T, end ending, calls []call, web searches) {
		req := &Request{Model: "m", Namespaced: map[string]nsTool{
			"books__lookup": {Name: "lookup", Namespace: "books"},
		}}
		rec := httptest.NewRecorder()
		enc := encoder(provider.Responses, newSSEWriter(rec), req)
		if web.query != "" {
			enc.event(Event{Kind: KSearch, Text: web.query})
		}
		for _, c := range calls {
			name := "lookup"
			if c.namespace != "" {
				name = c.namespace + "__" + name
			}
			enc.event(Event{Kind: KToolStart, ID: c.id, Name: name})
			for _, delta := range c.deltas {
				enc.event(Event{Kind: KToolArgs, Text: delta})
			}
		}
		if end.stop == "error" {
			enc.event(Event{Kind: KError, Code: "server_error", Text: "synthetic interruption"})
		} else {
			enc.event(Event{Kind: KStop, Stop: end.stop})
			if web.count > 0 {
				enc.event(Event{Kind: KUsage, Usage: Usage{Input: 11, Output: 7, searches: web.count}})
			}
			enc.finish()
		}

		frames := events(rec.Body.String())
		at := 0
		next := func(typ string, index int) map[string]any {
			t.Helper()
			if at >= len(frames) || frames[at]["type"] != "response."+typ || frames[at]["sequence_number"] != float64(at) ||
				(index >= 0 && frames[at]["output_index"] != float64(index)) {
				t.Fatalf("event %d: want %s at index %d, got %v", at, typ, index, frames[at:])
			}
			at++
			return frames[at-1]
		}
		next("created", -1)
		next("in_progress", -1)
		output := []any{}
		ids := make(map[string]bool)
		search := func(query string) {
			t.Helper()
			i := len(output)
			item, _ := next("output_item.added", i)["item"].(map[string]any)
			id, _ := item["id"].(string)
			action, _ := item["action"].(map[string]any)
			got, _ := action["query"].(string)
			completed := next("web_search_call.completed", i)
			done := next("output_item.done", i)
			if item["type"] != "web_search_call" || item["status"] != "completed" || id == "" || ids[id] || got != query ||
				completed["item_id"] != id || !reflect.DeepEqual(done["item"], item) {
				t.Fatalf("search at %d = %v, want query %q", i, item, query)
			}
			ids[id] = true
			output = append(output, item)
		}
		extra := web.count
		if web.query != "" {
			search(web.query)
			extra--
		}
		first := len(output)
		for n, c := range calls {
			i := first + n
			added, _ := next("output_item.added", i)["item"].(map[string]any)
			id, _ := added["id"].(string)
			if id == "" || ids[id] || added["call_id"] != c.id || added["type"] != "function_call" || added["status"] != "in_progress" {
				t.Fatalf("call %s added as %v", c.id, added)
			}
			if ns, _ := added["namespace"].(string); added["name"] != "lookup" || ns != c.namespace {
				t.Fatalf("call %s added with wrong name or namespace: %v", c.id, added)
			}
			ids[id] = true
			for _, delta := range c.deltas {
				got := next("function_call_arguments.delta", i)
				if got["item_id"] != id || got["delta"] != delta {
					t.Fatalf("delta for %s = %v, want %q", id, got, delta)
				}
			}
			want := c.want
			if want == "" {
				if end.stop != "tool_calls" {
					if extra > 0 {
						// Later searches need the positions after this call.
						item := maps.Clone(added)
						item["status"], item["arguments"] = "incomplete", strings.Join(c.deltas, "")
						output = append(output, item)
					}
					continue
				}
				want = cmp.Or(strings.TrimSpace(strings.Join(c.deltas, "")), "{}")
			}
			args := next("function_call_arguments.done", i)
			item, _ := next("output_item.done", i)["item"].(map[string]any)
			if args["item_id"] != id || item["id"] != id || item["status"] != "completed" || item["type"] != "function_call" {
				t.Fatalf("completion for %s = %v %v", id, args, item)
			}
			for _, got := range []map[string]any{args, item} {
				ns, _ := got["namespace"].(string)
				if got["call_id"] != c.id || got["arguments"] != want || got["name"] != "lookup" || ns != c.namespace {
					t.Fatalf("call %s done as %v, want %q", c.id, got, want)
				}
			}
			output = append(output, item)
		}
		// The 200-item limit applies only to searches missing from the stream.
		for range min(extra, 200) {
			search("")
		}
		res, _ := next(end.status, -1)["response"].(map[string]any)
		if web.count > 0 {
			usage, _ := res["usage"].(map[string]any)
			if _, leaked := usage["magpie_searches"]; leaked || usage["input_tokens"] != float64(11) || usage["output_tokens"] != float64(7) {
				t.Fatalf("unexpected usage %v", usage)
			}
		}
		if at != len(frames) || res["status"] != end.status || !reflect.DeepEqual(res["output"], output) {
			t.Fatalf("want only %s with output %v, got %v", end.status, output, frames[at-1:])
		}
		if end.status == "failed" {
			err, _ := res["error"].(map[string]any)
			if err["code"] != "server_error" || err["message"] != "synthetic interruption" {
				t.Fatalf("failure = %v", res)
			}
		}
		if end.reason != "" {
			details, _ := res["incomplete_details"].(map[string]any)
			if details["reason"] != end.reason {
				t.Fatalf("want %s, got %v", end.reason, res)
			}
		}
	}

	first := call{"a", "", []string{"{}"}, "{}"}
	for _, end := range []ending{
		{"error", "failed", ""},
		{"length", "incomplete", "max_output_tokens"},
		{"filter", "incomplete", "content_filter"},
		{"tool_calls", "completed", ""},
	} {
		for _, tc := range []struct {
			name  string
			calls []call
		}{
			{"missing", []call{first, {id: "b"}}},
			{"blank", []call{first, {"b", "", []string{" \t"}, ""}}},
			{"non_json_space", []call{first, {"b", "", []string{"\f{}"}, ""}}},
			{"partial", []call{first, {"b", "", []string{`{"x":`}, ""}}},
			{"invalid", []call{first, {"b", "", []string{`{"x":!}`}, ""}}},
			{"only", []call{{"b", "", []string{`{"x":`}, ""}}},
			{"namespaced", []call{first, {"b", "books", []string{"{"}, ""}}},
			{"explicit", []call{first, {"b", "", []string{"{}"}, "{}"}}},
			{"whole", []call{first, {"b", "", []string{`{"x":1}`}, `{"x":1}`}}},
			{"split", []call{first, {"b", "", []string{" {", `"x": `, "1} "}, `{"x": 1}`}}},
			{"namespaced_whole", []call{first, {"b", "books", []string{"{}"}, "{}"}}},
			{"array", []call{first, {"b", "", []string{"[1]"}, "[1]"}}},
		} {
			t.Run(end.stop+"/"+tc.name, func(t *testing.T) {
				check(t, end, tc.calls, searches{})
			})
		}
		if end.stop != "error" {
			t.Run(end.stop+"/search_count", func(t *testing.T) {
				check(t, end, []call{{id: "b"}}, searches{count: 1})
			})
			t.Run(end.stop+"/more_searches", func(t *testing.T) {
				check(t, end, []call{first, {"b", "books", []string{" {", `"x": `}, ""}}, searches{"books", 3})
			})
			t.Run(end.stop+"/bounded_searches", func(t *testing.T) {
				check(t, end, []call{{"b", "", []string{`{"x":`}, ""}}, searches{count: 201})
			})
			t.Run(end.stop+"/bounded_after_search", func(t *testing.T) {
				check(t, end, []call{first, {"b", "books", []string{`{"x":`}, ""}}, searches{"books", 201})
			})
			t.Run(end.stop+"/all_searches_shown", func(t *testing.T) {
				check(t, end, []call{{id: "b"}}, searches{"books", 1})
			})
			t.Run(end.stop+"/complete_before_search", func(t *testing.T) {
				check(t, end, []call{first}, searches{count: 1})
			})
		}
	}
}

// A client-side search still ends with its own tool_search_call item.
func TestResponsesInterruptedToolSearch(t *testing.T) {
	req := &Request{Model: "m", Namespaced: map[string]nsTool{"tool_search": {Search: true}}}
	rec := httptest.NewRecorder()
	enc := encoder(provider.Responses, newSSEWriter(rec), req)
	enc.event(Event{Kind: KToolStart, ID: "s", Name: "tool_search"})
	enc.event(Event{Kind: KError, Code: "server_error", Text: "synthetic interruption"})

	out := events(rec.Body.String())
	if len(out) != 5 || out[2]["type"] != "response.output_item.added" || out[3]["type"] != "response.output_item.done" || out[4]["type"] != "response.failed" {
		t.Fatalf("search events = %v", out)
	}
	item, _ := out[3]["item"].(map[string]any)
	res, _ := out[4]["response"].(map[string]any)
	if item["type"] != "tool_search_call" || item["call_id"] != "s" || item["status"] != "completed" || !reflect.DeepEqual(res["output"], []any{item}) {
		t.Fatalf("search = %v, failed response = %v", item, res)
	}
}
