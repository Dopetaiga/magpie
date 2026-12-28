package gateway

import (
	"cmp"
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
	check := func(t *testing.T, end ending, calls []call) {
		req := &Request{Model: "m", Namespaced: map[string]nsTool{
			"books__lookup": {Name: "lookup", Namespace: "books"},
		}}
		rec := httptest.NewRecorder()
		enc := encoder(provider.Responses, newSSEWriter(rec), req)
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
		var previous string
		for i, c := range calls {
			added, _ := next("output_item.added", i)["item"].(map[string]any)
			id, _ := added["id"].(string)
			if id == "" || id == previous || added["call_id"] != c.id || added["type"] != "function_call" || added["status"] != "in_progress" {
				t.Fatalf("call %s added as %v", c.id, added)
			}
			previous = id
			for _, delta := range c.deltas {
				got := next("function_call_arguments.delta", i)
				if got["item_id"] != id || got["delta"] != delta {
					t.Fatalf("delta for %s = %v, want %q", id, got, delta)
				}
			}
			want := c.want
			if want == "" {
				if end.stop != "tool_calls" {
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
		res, _ := next(end.status, -1)["response"].(map[string]any)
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
				check(t, end, tc.calls)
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
