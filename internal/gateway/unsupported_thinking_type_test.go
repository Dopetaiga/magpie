package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/yetone/magpie/internal/provider"
)

// #9833: a Messages endpoint names the field it refuses, not the value.
// Refuse the first call and check what actually went out on each turn.
func TestUnsupportedThinkingType(t *testing.T) {
	const refusal = "unsupported thinking.type"
	const title = `{"model":"relay/m1","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`
	const none = `{"model":"relay/m1","stream":true,"input":"hi","reasoning":{"effort":"none"}}`
	for _, route := range []struct {
		path, request, fallback string
	}{
		{"/v1/messages", title, ""},
		{"/v1/responses", none, "enabled/4096"},
	} {
		name := strings.TrimPrefix(route.path, "/v1/")
		t.Run(name, func(t *testing.T) {
			ask := thinkingTypeVendor(t, route.path, 400, refusal, false)
			ask(route.request, 200, "disabled", route.fallback)
			ask(route.request, 200, route.fallback)
			ask(strings.Replace(route.request, "relay/m1", "relay/m2", 1), 200, "disabled")
			ask(strings.Replace(route.request, "relay/m1", "other/m1", 1), 200, "disabled")
		})

		for _, c := range []struct {
			name, message string
			status        int
			wire, sent    string
		}{
			{"other status", refusal, 422, "", "disabled"},
			{"other field", "unsupported thinking.type_extra", 400, "", "disabled"},
			{"other mode", "unsupported thinking.type.enabled", 400, "", "disabled"},
			{"no dot", "unsupported thinkingXtype", 400, "", "disabled"},
			{"other parameter", "unsupported top_k", 400, "", "disabled"},
			{"generic", "Unsupported Messages request", 400, "", "disabled"},
			{"omitted", refusal, 400, "claude-opus-5-5", ""},
			{"rewritten", refusal, 400, "claude-sonnet-5-5", "between_tools"},
		} {
			t.Run(name+"/"+c.name, func(t *testing.T) {
				ask := thinkingTypeVendor(t, route.path, c.status, c.message, false)
				if err := provider.SetUpstreamName("relay/m1", c.wire); err != nil {
					t.Fatal(err)
				}
				ask(route.request, c.status, c.sent)
				if err := provider.SetUpstreamName("relay/m1", ""); err != nil {
					t.Fatal(err)
				}
				ask(route.request, 200, "disabled")
			})
		}
		t.Run(name+"/provider override", func(t *testing.T) {
			ask := thinkingTypeVendor(t, route.path, 400, refusal, false)
			withExtraBody(t, "relay", `{"!thinking":{"type":"adaptive"}}`)
			ask(route.request, 400, "adaptive")
			withExtraBody(t, "relay", "null")
			ask(route.request, 200, "disabled")
		})
		t.Run(name+"/forced disabled", func(t *testing.T) {
			ask := thinkingTypeVendor(t, route.path, 400, refusal, false)
			withExtraBody(t, "relay", `{"!thinking":{"type":"disabled"}}`)
			ask(route.request, 400, "disabled")
			withExtraBody(t, "relay", "null")
			ask(route.request, 200, "disabled")
		})
	}
	for _, c := range []struct{ path, request string }{
		{"/v1/messages", title},
		// The cap leaves no room for a thinking budget on the retry.
		{"/v1/responses", strings.Replace(none, `"input"`, `"max_output_tokens":1024,"input"`, 1)},
	} {
		t.Run("thinking default"+c.path, func(t *testing.T) {
			ask := thinkingTypeVendor(t, c.path, 400, refusal, true)
			withExtraBody(t, "relay", `{"thinking":{"type":"disabled"}}`)
			ask(c.request, 200, "disabled", "")
			ask(c.request, 200, "")
		})
	}
	t.Run("between tools sent as disabled", func(t *testing.T) {
		ask := thinkingTypeVendor(t, "/v1/messages", 400, refusal, false)
		if err := provider.SetUpstreamName("relay/m1", "claude-sonnet-5"); err != nil {
			t.Fatal(err)
		}
		req := strings.Replace(title, `"messages"`, `"thinking":{"type":"between_tools"},"messages"`, 1)
		ask(req, 200, "disabled", "")
		ask(req, 200, "")
	})
	for _, c := range []struct{ thinking, want string }{
		{`{"type":"enabled","budget_tokens":2048}`, "enabled/2048"},
		{`{"type":"adaptive"}`, "adaptive"},
	} {
		t.Run(c.want, func(t *testing.T) {
			ask := thinkingTypeVendor(t, "/v1/messages", 400, refusal, false)
			ask(strings.Replace(title, `"max_tokens":64`, `"max_tokens":8192,"thinking":`+c.thinking, 1), 400, c.want)
			ask(title, 200, "disabled")
		})
	}
	t.Run("translated high", func(t *testing.T) {
		ask := thinkingTypeVendor(t, "/v1/responses", 400, refusal, false)
		ask(strings.Replace(none, "none", "high", 1), 400, "enabled/24000")
		ask(none, 200, "disabled")
	})
	b := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"unsupported thinking.type"}}`)
	if SideOffRefused(400, b) || SideOffRefused(422, b) || needsReasoning("none", b) {
		t.Error("a field refusal alone said a side call or a Chat or Responses model must think")
	}
}

func thinkingTypeVendor(t *testing.T, path string, status int, message string, rejectDisabled bool) func(string, int, ...string) {
	t.Helper()
	fresh(t)
	var rec asksKept
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		rec.keep(r)
		ask, n := rec.last()
		if n == 1 || rejectDisabled && gjson.GetBytes(ask.body, "thinking.type").String() == "disabled" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, message)
			return
		}
		answerMessages(w, ask.body, `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"text","text":"hi"}],"stop_reason":"end_turn"}`)
	}))
	t.Cleanup(up.Close)
	for _, id := range []string{"relay", "other"} {
		if err := provider.Save(provider.Provider{ID: id, Name: id, Key: "k", Anthropic: up.URL, Models: []string{"m1", "m2"}}); err != nil {
			t.Fatal(err)
		}
	}
	s := New()
	return func(request string, wantStatus int, want ...string) {
		t.Helper()
		_, before := rec.last()
		code, reply := postTo(t, s, path, request)
		rec.mu.Lock()
		defer rec.mu.Unlock()
		var sent []string
		for _, ask := range rec.got[before:] {
			if cap := gjson.Get(request, "max_output_tokens"); cap.Exists() && gjson.GetBytes(ask.body, "max_tokens").Int() != cap.Int() {
				t.Errorf("reply limit changed: %s", ask.body)
			}
			th := gjson.GetBytes(ask.body, "thinking")
			mode := th.Get("type").String()
			if th.Exists() && mode == "" {
				t.Errorf("unexpected thinking: %s", th.Raw)
			}
			if budget := th.Get("budget_tokens"); budget.Exists() {
				mode += "/" + budget.String()
			}
			sent = append(sent, mode)
		}
		if code != wantStatus || !slices.Equal(sent, want) {
			t.Fatalf("%d %s, thinking sent %q, want %d %q", code, reply, sent, wantStatus, want)
		}
		if code == 200 && !strings.Contains(reply, `"hi"`) || code != 200 && !strings.Contains(reply, message) {
			t.Errorf("unexpected reply: %d %s", code, reply)
		}
	}
}
