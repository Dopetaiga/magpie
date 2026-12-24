package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
)

// #10995: ZCode 4.2's bundled deepseek-flash rule on anthropic-messages emits
// {"thinking":{"type":"enabled"},"output_config":{"effort":"low"}} without
// thinking.budget_tokens, which strict Messages upstreams (e.g. PackyCode)
// reject with HTTP 400 "***.enabled.budget_tokens: Field required".
func TestWithThinkingBudget(t *testing.T) {
	for _, c := range []struct {
		name       string
		body       string
		wantBudget int64
		wantType   string
	}{
		{
			name:       "low effort fills 4096",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"enabled"},"output_config":{"effort":"low"}}`,
			wantBudget: 4096, wantType: "enabled",
		},
		{
			name:       "high effort fills 24000",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"enabled"},"output_config":{"effort":"high"}}`,
			wantBudget: 24000, wantType: "enabled",
		},
		{
			name:       "max effort fills 32000 under 32768",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"enabled"},"output_config":{"effort":"max"}}`,
			wantBudget: 32000, wantType: "enabled",
		},
		{
			name:       "unset effort fills default 10000",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"enabled"}}`,
			wantBudget: 10000, wantType: "enabled",
		},
		{
			name:       "clamped below max_tokens leaving 1024 for output",
			body:       `{"model":"deepseek-flash-fast","max_tokens":16384,"thinking":{"type":"enabled"},"output_config":{"effort":"high"}}`,
			wantBudget: 15360, wantType: "enabled",
		},
		{
			name:       "small max_tokens above 1024 clamped to max_tokens-1",
			body:       `{"model":"deepseek-flash-fast","max_tokens":1500,"thinking":{"type":"enabled"},"output_config":{"effort":"low"}}`,
			wantBudget: 1499, wantType: "enabled",
		},
		{
			name:       "max_tokens <= 1024 left untouched",
			body:       `{"model":"deepseek-flash-fast","max_tokens":1024,"thinking":{"type":"enabled"},"output_config":{"effort":"low"}}`,
			wantBudget: 0, wantType: "enabled",
		},
		{
			name:       "explicit positive budget_tokens preserved",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"enabled","budget_tokens":8192},"output_config":{"effort":"max"}}`,
			wantBudget: 8192, wantType: "enabled",
		},
		{
			name:       "disabled thinking untouched",
			body:       `{"model":"deepseek-flash-fast","max_tokens":32768,"thinking":{"type":"disabled"}}`,
			wantBudget: 0, wantType: "disabled",
		},
		{
			name:       "adaptive thinking untouched",
			body:       `{"model":"claude-opus-5-5","max_tokens":32768,"thinking":{"type":"adaptive"}}`,
			wantBudget: 0, wantType: "adaptive",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := withThinkingBudget(provider.Provider{}, "/v1/messages", []byte(c.body))
			if got := gjson.GetBytes(out, "thinking.type").String(); got != c.wantType {
				t.Errorf("thinking.type = %q, want %q: %s", got, c.wantType, out)
			}
			if got := gjson.GetBytes(out, "thinking.budget_tokens").Int(); got != c.wantBudget {
				t.Errorf("thinking.budget_tokens = %d, want %d: %s", got, c.wantBudget, out)
			}
		})
	}
}

// #10995 end-to-end: a relayed Anthropic /v1/messages request with
// thinking.type=enabled and no budget_tokens reaches a strict Messages upstream
// with budget_tokens filled (and < max_tokens), while adaptive-only Claudes
// still become adaptive without budget_tokens.
func TestPassthroughAnthropicEnabledThinkingFillsMissingBudget(t *testing.T) {
	fresh(t)
	var mu sync.Mutex
	var gotBodies [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		gotBodies = append(gotBodies, b)
		mu.Unlock()
		th := gjson.GetBytes(b, "thinking")
		if th.Get("type").String() == "enabled" && th.Get("budget_tokens").Int() <= 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"thinking.enabled.budget_tokens: Field required"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_1", "type": "message", "role": "assistant", "model": gjson.GetBytes(b, "model").String(),
			"content":     []map[string]any{{"type": "text", "text": "ok"}},
			"stop_reason": "end_turn",
			"usage":       map[string]any{"input_tokens": 10, "output_tokens": 2},
		})
	}))
	t.Cleanup(srv.Close)
	if err := provider.Save(provider.Provider{
		ID: "packycode", Name: "PackyCode", Key: "k", Anthropic: srv.URL,
		Models: []string{"deepseek-flash-fast", "claude-opus-5-5"},
	}); err != nil {
		t.Fatal(err)
	}
	h := New().Handler()
	for _, tc := range []struct {
		model, effort string
		wantType      string
		wantBudget    int64
	}{
		{"packycode/deepseek-flash-fast", "low", "enabled", 4096},
		{"packycode/deepseek-flash-fast", "max", "enabled", 32000},
		{"packycode/claude-opus-5-5", "high", "adaptive", 0},
	} {
		body := `{"model":"` + tc.model + `","max_tokens":32768,"thinking":{"type":"enabled"},"output_config":{"effort":"` + tc.effort + `"},"messages":[{"role":"user","content":"hi"}]}`
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%s (%s): status %d: %s", tc.model, tc.effort, rec.Code, rec.Body.String())
		}
		mu.Lock()
		sent := gotBodies[len(gotBodies)-1]
		mu.Unlock()
		if got := gjson.GetBytes(sent, "thinking.type").String(); got != tc.wantType {
			t.Errorf("%s (%s): sent thinking.type = %q, want %q: %s", tc.model, tc.effort, got, tc.wantType, sent)
		}
		if got := gjson.GetBytes(sent, "thinking.budget_tokens").Int(); got != tc.wantBudget {
			t.Errorf("%s (%s): sent budget_tokens = %d, want %d: %s", tc.model, tc.effort, got, tc.wantBudget, sent)
		}
	}
}

// #11367: Qwen Token Plan refused ZCode's streamed Messages request
// when the gateway added a thinking budget alongside its medium effort.
func TestQwenPlanStreamsWithEffortAlone(t *testing.T) {
	fresh(t)
	p, err := provider.FromPreset("qwen-token-plan")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls int
	var sent []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		calls++
		sent = b
		mu.Unlock()
		if r.Method != "POST" || r.URL.Path != "/apps/anthropic/v1/messages" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		req := gjson.ParseBytes(b)
		if req.Get("stream").Bool() && req.Get("output_config.effort").Exists() && req.Get("thinking.budget_tokens").Exists() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"code":"InvalidParameter","message":"'reasoning_effort' and 'thinking_budget' cannot be set simultaneously"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, anthropicSSE("accepted"))
	}))
	defer up.Close()
	if err := p.AtAddress(up.URL); err != nil {
		t.Fatal(err)
	}
	p.ID, p.Key, p.Models = "plan", "k", []string{"qwen3.8-flash"}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	code, reply := postWith(t, "/v1/messages", `{"model":"plan/qwen3.8-flash","stream":true,"max_tokens":32768,"thinking":{"type":"enabled"},"output_config":{"effort":"medium"},"messages":[{"role":"user","content":"hi"}]}`, map[string]string{"User-Agent": "ZCode/4.2.1"})
	mu.Lock()
	defer mu.Unlock()
	t.Logf("%d upstream calls, sent %s, gateway status %d", calls, sent, code)
	req := gjson.ParseBytes(sent)
	if calls != 1 || req.Get("model").Str != "qwen3.8-flash" || !req.Get("stream").Bool() || req.Get("max_tokens").Int() != 32768 ||
		req.Get("thinking.type").Str != "enabled" || req.Get("output_config.effort").Str != "medium" || req.Get("thinking.budget_tokens").Exists() {
		t.Errorf("want one stream with medium effort alone, got %d requests, last: %s", calls, sent)
	}
	if code != http.StatusOK || !strings.Contains(reply, "message_stop") {
		t.Fatalf("gateway returned %d: %s", code, reply)
	}
	if text, _, _, stop := anthropicRead(t, reply); text != "accepted" || stop != "end_turn" {
		t.Fatalf("incomplete stream: %s", reply)
	}
}

func TestQwenPlanThinkingBudget(t *testing.T) {
	fresh(t)
	s := New()
	const (
		messages = "/v1/messages"
		planChat = "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1"
		plan     = "https://token-plan.maas.qianwenaiapi.com/apps/anthropic"
		relay    = "https://relay.test"
		enabled  = `"thinking":{"type":"enabled"}`
		medium   = `"output_config":{"effort":"medium"}`
		stream   = `"stream":true,` + enabled + "," + medium
	)
	qwen := provider.Provider{ID: "custom", Anthropic: plan}
	for _, c := range []struct {
		name                 string
		p                    provider.Provider
		path, fields, budget string
	}{
		{"plan host", qwen, messages, stream, ""},
		{"only Messages on plan", provider.Provider{Chat: relay, Anthropic: plan}, messages + "?beta=true", stream, ""},
		{"only Chat on plan", provider.Provider{Chat: planChat, Anthropic: relay}, messages, stream, "10000"},
		{"preset with separate Messages relay", provider.Provider{Preset: "qwen-token-plan", Chat: planChat, Anthropic: relay}, messages, stream, "10000"},
		{"preset relaying Messages alone", provider.Provider{Preset: "qwen-token-plan", Anthropic: relay}, messages, stream, ""},
		{"strict relay with plan name", provider.Provider{ID: "qwen-token-plan", Anthropic: relay}, messages, stream, "10000"},
		{"Chat request", provider.Provider{Chat: planChat}, "/chat/completions", stream, ""},
		{"Bailian", provider.Provider{Preset: "bailian-token-plan", Anthropic: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic"}, messages, stream, "10000"},
		{"whole", qwen, messages, `"stream":false,` + enabled + "," + medium, "10000"},
		{"forced whole", provider.Provider{Anthropic: plan, StreamOff: true}, messages, stream, "10000"},
		{"count only", qwen, messages + "/count_tokens", stream, "10000"},
		{"explicit budget", qwen, messages, `"stream":true,"thinking":{"type":"enabled","budget_tokens":8192},` + medium, "8192"},
		{"zero budget", qwen, messages, `"stream":true,"thinking":{"type":"enabled","budget_tokens":0},` + medium, "10000"},
		{"no effort", qwen, messages, `"stream":true,` + enabled, "10000"},
		{"blank effort", qwen, messages, `"stream":true,"output_config":{"effort":"  "},` + enabled, "10000"},
		{"empty effort", qwen, messages, `"stream":true,"output_config":{"effort":""},` + enabled, "10000"},
		{"non-string effort", qwen, messages, `"stream":true,"output_config":{"effort":42},` + enabled, "10000"},
		{"only a past effort", qwen, messages, `"stream":true,"messages":[{"role":"system","output_config":{"effort":"low"}}],` + enabled, "4096"},
		{"missing thinking", qwen, messages, `"stream":true,` + medium, ""},
		{"disabled", qwen, messages, `"stream":true,"thinking":{"type":"disabled"},` + medium, ""},
		{"adaptive", qwen, messages, `"stream":true,"thinking":{"type":"adaptive"},` + medium, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var sent gjson.Result
			s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				defer r.Body.Close()
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				sent = gjson.ParseBytes(b)
				return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
			})}
			c.p.Key = "k"
			body := `{"model":"qwen3.8-flash","max_tokens":32768,` + c.fields + `}`
			to := provider.Anthropic
			if c.path == "/chat/completions" {
				to = provider.Chat
			}
			res, err := s.forwardOnce(t.Context(), c.p, to, c.path, []byte(body), http.Header{})
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			asked := gjson.Parse(body)
			if !sent.Exists() || sent.Get("thinking.budget_tokens").Raw != c.budget || sent.Get("thinking.type").Raw != asked.Get("thinking.type").Raw ||
				sent.Get("output_config.effort").Raw != asked.Get("output_config.effort").Raw || sent.Get("stream").Bool() != (asked.Get("stream").Bool() && !c.p.StreamOff) {
				t.Errorf("want budget %q and the requested thinking and effort, sent %s", c.budget, sent.Raw)
			}
		})
	}
}
