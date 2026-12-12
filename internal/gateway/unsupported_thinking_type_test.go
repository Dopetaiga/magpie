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
	const keyed = `{"model":"relay/m1","stream":true,"input":"hi","reasoning":{"effort":"none"},"prompt_cache_key":"thread-A"}`
	withImage := strings.Replace(keyed, `"input"`, `"tools":[{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen"}]}],"input"`, 1)
	const enabled = `{"model":"relay/m1","max_tokens":8192,"thinking":{"type":"enabled","budget_tokens":2048},"messages":[{"role":"user","content":"hi"}]}`
	const adaptive = `{"model":"relay/m1","max_tokens":8192,"thinking":{"type":"adaptive"},"messages":[{"role":"user","content":"hi"}]}`
	vendor := thinkingTypeVendor{status: 400, message: refusal}
	for _, route := range []struct {
		path, request, fallback string
	}{
		{"/v1/messages", title, ""},
		{"/v1/responses", none, "enabled/4096"},
	} {
		name := strings.TrimPrefix(route.path, "/v1/")
		t.Run(name, func(t *testing.T) {
			ask := vendor.serve(t, route.path)
			ask(route.request, 200, "disabled", route.fallback)
			ask(route.request, 200, route.fallback)
			if route.path == "/v1/messages" {
				ask(enabled, 200, "enabled/2048")
				ask(adaptive, 200, "adaptive")
			} else {
				ask(strings.Replace(none, "none", "high", 1), 200, "enabled/24000")
			}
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
				ask := thinkingTypeVendor{status: c.status, message: c.message}.serve(t, route.path)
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
			ask := vendor.serve(t, route.path)
			withExtraBody(t, "relay", `{"!thinking":{"type":"adaptive"}}`)
			ask(route.request, 400, "adaptive")
			withExtraBody(t, "relay", "null")
			ask(route.request, 200, "disabled")
		})
		t.Run(name+"/forced disabled", func(t *testing.T) {
			ask := vendor.serve(t, route.path)
			withExtraBody(t, "relay", `{"!thinking":{"type":"disabled"}}`)
			ask(route.request, 400, "disabled")
			withExtraBody(t, "relay", "null")
			ask(route.request, 200, "disabled")
		})
	}
	for _, c := range []struct {
		name, request, sent string
		status              int
	}{
		{"422 with cache key", keyed, "disabled", 422},
		{"high with cache key", strings.Replace(keyed, "none", "high", 1), "enabled/24000", 400},
		{"422 with image tool", withImage, "disabled", 422},
		{"high with image tool", strings.Replace(withImage, "none", "high", 1), "enabled/24000", 400},
	} {
		t.Run(c.name, func(t *testing.T) {
			ask := thinkingTypeVendor{status: c.status, message: refusal}.serve(t, "/v1/responses")
			ask(c.request, c.status, c.sent)
			ask(withImage, 200, "disabled")
			ask(strings.Replace(withImage, "relay/m1", "relay/m2", 1), 200, "disabled")
		})
	}
	for _, c := range []struct{ name, request string }{
		{"with cache key", keyed},
		{"with image tool", withImage},
	} {
		t.Run("forced disabled "+c.name, func(t *testing.T) {
			ask := vendor.serve(t, "/v1/responses")
			withExtraBody(t, "relay", `{"!thinking":{"type":"disabled"}}`)
			ask(c.request, 400, "disabled")
			withExtraBody(t, "relay", "null")
			ask(c.request, 200, "disabled")
			ask(strings.Replace(c.request, "relay/m1", "relay/m2", 1), 200, "disabled")
		})
	}
	for _, c := range []struct{ name, path, request, fallback string }{
		{"messages", "/v1/messages", title, ""},
		{"responses", "/v1/responses", none, "enabled/4096"},
		{"with cache key", "/v1/responses", keyed, "enabled/4096"},
		{"with image tool", "/v1/responses", withImage, "enabled/4096"},
	} {
		t.Run("retry failed/"+c.name, func(t *testing.T) {
			v := vendor
			v.retryError = "fallback refused"
			ask := v.serve(t, c.path)
			ask(c.request, 400, "disabled", c.fallback)
			ask(c.request, 200, c.fallback)
			ask(strings.Replace(c.request, "relay/m1", "relay/m2", 1), 200, "disabled")
		})
	}
	for _, c := range []struct{ name, path, request string }{
		{"messages", "/v1/messages", title},
		// The cap leaves no room for a thinking budget on the retry.
		{"responses", "/v1/responses", strings.Replace(none, `"input"`, `"max_output_tokens":1024,"input"`, 1)},
		{"default alone", "/v1/responses", `{"model":"relay/m1","stream":true,"input":"hi","max_output_tokens":1024}`},
	} {
		t.Run("thinking default/"+c.name, func(t *testing.T) {
			v := vendor
			v.rejectDisabled = true
			ask := v.serve(t, c.path)
			withExtraBody(t, "relay", `{"thinking":{"type":"disabled"}}`)
			ask(c.request, 200, "disabled", "")
			ask(c.request, 200, "")
		})
	}
	for _, c := range []struct{ path, request string }{
		{"/v1/messages", enabled},
		{"/v1/responses", strings.Replace(none, `"input"`, `"max_output_tokens":8192,"input"`, 1)},
	} {
		t.Run("learned cap"+c.path, func(t *testing.T) {
			v := vendor
			v.outputCap, v.rejectDisabled = 1024, true
			ask := v.serve(t, c.path)
			ask(c.request, 200, "disabled", "")
			ask(c.request, 200, "")
		})
	}
	t.Run("positive default", func(t *testing.T) {
		ask := vendor.serve(t, "/v1/messages")
		withExtraBody(t, "relay", `{"thinking":{"type":"adaptive"}}`)
		ask(title, 200, "disabled", "adaptive")
		ask(title, 200, "adaptive")
		ask(enabled, 200, "enabled/2048")
	})
	t.Run("between tools sent as disabled", func(t *testing.T) {
		ask := vendor.serve(t, "/v1/messages")
		if err := provider.SetUpstreamName("relay/m1", "claude-sonnet-5"); err != nil {
			t.Fatal(err)
		}
		req := strings.Replace(title, `"messages"`, `"thinking":{"type":"between_tools"},"messages"`, 1)
		ask(req, 200, "disabled", "")
		ask(req, 200, "")
	})
	for _, c := range []struct{ request, want string }{
		{enabled, "enabled/2048"},
		{adaptive, "adaptive"},
	} {
		t.Run(c.want, func(t *testing.T) {
			ask := vendor.serve(t, "/v1/messages")
			ask(c.request, 400, c.want)
			ask(title, 200, "disabled")
		})
	}
	t.Run("translated high", func(t *testing.T) {
		ask := vendor.serve(t, "/v1/responses")
		ask(strings.Replace(none, "none", "high", 1), 400, "enabled/24000")
		ask(none, 200, "disabled")
	})
	b := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"unsupported thinking.type"}}`)
	if SideOffRefused(400, b) || SideOffRefused(422, b) || needsReasoning("none", b) {
		t.Error("a field refusal alone said a side call or a Chat or Responses model must think")
	}
}

// An account can retain settings it doesn't send. The stored !thinking
// must block a retry only when it would put disabled back on the wire.
func TestUnsupportedThinkingTypeAccountOverride(t *testing.T) {
	body := []byte(`{"thinking":{"type":"disabled"}}`)
	refusal := []byte(`{"type":"error","error":{"type":"invalid_request_error","message":"unsupported thinking.type"}}`)
	for _, agent := range []string{"copilot", "codex"} {
		p := provider.Provider{
			Account:   &provider.Account{Agent: agent},
			ExtraBody: provider.ExtraBody{"!thinking": []byte(`{"type":"disabled"}`)},
		}
		ctx := withWireAt(t.Context(), &wireAt{sentDisabled: true})
		again, retry := retryWithoutThinkingOff(ctx, p, body, refusal)
		if retry != (agent == "copilot") || retry && gjson.GetBytes(p.WithExtraBody(again, provider.Conversation{}), "thinking").Exists() {
			t.Errorf("%s: retry %v with %s", agent, retry, again)
		}
	}
}

type thinkingTypeVendor struct {
	status              int
	message, retryError string
	rejectDisabled      bool
	outputCap           int
}

func (v thinkingTypeVendor) serve(t *testing.T, path string) func(string, int, ...string) {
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
		var message string
		if n == 1 || v.rejectDisabled && gjson.GetBytes(ask.body, "thinking.type").String() == "disabled" {
			message = v.message
		} else if n == 2 {
			message = v.retryError
		}
		if message != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(v.status)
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
	if v.outputCap > 0 {
		s.outputCaps.learn("relay", "m1", v.outputCap)
	}
	return func(request string, wantStatus int, want ...string) {
		t.Helper()
		_, before := rec.last()
		code, reply := postTo(t, s, path, request)
		rec.mu.Lock()
		defer rec.mu.Unlock()
		var sent []string
		for _, ask := range rec.got[before:] {
			if hasImageTool(request) && !hasImageTool(string(ask.body)) {
				t.Errorf("lost the image tool: %s", ask.body)
			}
			if gjson.GetBytes(ask.body, "prompt_cache_key").Exists() {
				t.Errorf("Messages got a prompt cache key: %s", ask.body)
			}
			limit := v.outputCap
			if limit == 0 {
				limit = int(gjson.Get(request, "max_output_tokens").Int())
			}
			if limit > 0 && askedMax(t, ask.body) != limit {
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
		message := v.message
		if code == 200 {
			message = `"hi"`
		} else if v.retryError != "" {
			if strings.Contains(reply, v.message) {
				t.Errorf("first refusal leaked into the retry's error: %s", reply)
			}
			message = v.retryError
		}
		if !strings.Contains(reply, message) {
			t.Errorf("unexpected reply: %d %s", code, reply)
		}
	}
}
