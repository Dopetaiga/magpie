package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/usage"
	"github.com/yetone/magpie/internal/usageapi"
)

// #11751, lyh0825: the input can come at either end of the stream.
// The observer sees the same safe counts as dsh, but books no miss.
func TestMessagesNullCache(t *testing.T) {
	const (
		nulls = `,"cache_creation_input_tokens":null,"cache_read_input_tokens":null`
		zeros = `,"cache_creation_input_tokens":0,"cache_read_input_tokens":0`
		hit   = `,"cache_creation_input_tokens":0,"cache_read_input_tokens":8`
		start = `"input_tokens":12,"output_tokens":0`
		empty = `"input_tokens":0,"output_tokens":0`
		delta = `"input_tokens":12,"output_tokens":6`
		end   = `"output_tokens":6`
		blank = `"input_tokens":0,` + end
	)
	for _, c := range []struct {
		name, first, last string
		unknown           bool
		read              int
	}{
		{"start", start + nulls, end + nulls, true, 0},
		{"delta", empty + nulls, delta + nulls, true, 0},
		{"placeholder zeros", empty + zeros, delta + nulls, true, 0},
		{"gather placeholder zeros", empty + zeros, delta + nulls, true, 0},
		{"gather output only", start, end + nulls, false, 0},
		{"gather trailing nulls", start + nulls, blank + nulls, true, 0},
		{"gather trailing zeros", start + nulls, blank + zeros, true, 0},
		{"gather keep hit", start + hit, blank + zeros, false, 8},
		{"escaped nulls", start + `,"cache_creation_input_token\u0073":null,"cache_read_input_token\u0073":null`, end, true, 0},
		{"escaped hit", start + `,"cache_creation_input_token\u0073":0,"cache_read_input_token\u0073":8`, end, false, 8},
		{"translated", start + nulls, end + nulls, true, 0},
		{"later zero", start + nulls, delta + zeros, false, 0},
		{"later hit", start + nulls, delta + hit, false, 8},
		{"keep zero", start + zeros, end + nulls, false, 0},
		{"keep hit", start + hit, end + nulls, false, 8},
		{"output only", start + nulls, end, true, 0},
		{"all zero delta", start + nulls, blank + zeros, true, 0},
		{"omitted", start, end, false, 0},
		{"one null", start + `,"cache_read_input_tokens":null`, end, false, 0},
		{"one zero", start + `,"cache_read_input_tokens":null,"cache_creation_input_tokens":0`, end, false, 0},
		{"relay mark", start + zeros, end + `,"magpie_cache_unknown":true`, false, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh(t)
			stream := sse(
				`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[],"usage":{`+c.first+`}}}`,
				`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":"hi"}}`,
				`data: {"type":"content_block_stop","index":0}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{`+c.last+`}}`,
				`data: {"type":"message_stop"}`)
			up := setup(t, provider.Anthropic, &fake{reply: stream})
			streamed := "true"
			if strings.HasPrefix(c.name, "gather ") {
				// A Remote magpie is asked streamed even for a whole reply.
				streamed = "false"
				if err := provider.Save(provider.Provider{ID: "fake", Preset: provider.RemoteMagpiePreset, Key: "k", Chat: up.URL, Anthropic: up.URL, Models: []string{"m1"}}); err != nil {
					t.Fatal(err)
				}
			}
			o := &fakeObserver{watch: true, bodies: usage.WholeBodies}
			defer usage.Observe(o)()
			s := New()
			path := "/v1/messages"
			if c.name == "translated" {
				path = "/v1/chat/completions"
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, httptest.NewRequest("POST", path, strings.NewReader(`{"model":"fake/m1","max_tokens":32,"stream":`+streamed+`,"messages":[{"role":"user","content":"hi"}]}`)))
			if w.Code != 200 {
				t.Fatalf("gateway: %d %s", w.Code, w.Body)
			}
			o.mu.Lock()
			defer o.mu.Unlock()
			route := lastRoute(s)
			row := lastRecord(t)
			if len(route.Usage) != 1 || len(o.attempts) != 1 {
				t.Fatalf("route %+v, attempts %d", route.Usage, len(o.attempts))
			}
			a := o.attempts[0]
			if streamed == "false" {
				for _, body := range []string{w.Body.String(), a.BodyOut} {
					var msg struct {
						Type  string
						Usage map[string]any
					}
					if err := json.Unmarshal([]byte(body), &msg); err != nil || msg.Type != "message" {
						t.Fatalf("wanted one gathered JSON message, got %s (%v)", body, err)
					}
					// The gathered body still carries a trailing placeholder.
					input := 12
					if strings.HasPrefix(c.last, blank) {
						input = 0
					}
					wantCounts(t, "gathered", msg.Usage, input, 0, 0, 6)
				}
			}
			if row.CacheUnknown != c.unknown || a.CacheUnknown != c.unknown || route.Usage[0].CacheUnknown != c.unknown {
				t.Errorf("unknown in ledger, observer, route = %v, %v, %v, want %v", row.CacheUnknown, a.CacheUnknown, route.Usage[0].CacheUnknown, c.unknown)
			}
			if row.Input != 12 || row.Output != 6 || row.CacheRead != c.read || row.CacheWrite != 0 {
				t.Errorf("booked %+v", row)
			}
			if c.name == "translated" {
				if prompt, cached := chatTold(t, w.Body.String()); prompt != 12 || cached != 0 || strings.Contains(w.Body.String(), "magpie_cache_unknown") {
					t.Errorf("translated usage: %s", w.Body)
				}
			} else if c.name == "start" || c.name == "delta" {
				for _, body := range []string{w.Body.String(), a.BodyOut} {
					counts, err := dshUsage(body)
					if err != nil || counts["input_tokens"] != 12 || counts["output_tokens"] != 6 {
						t.Errorf("normalized stream: %v\n%s", err, body)
					}
					first, last := startAndEnd(t, body)
					for _, key := range []string{"cache_read_input_tokens", "cache_creation_input_tokens"} {
						if _, ok := last[key]; ok || first[key] != float64(0) {
							t.Errorf("%s in start %v, delta %v", key, first, last)
						}
					}
				}
			}
		})
	}
}

// The native route writes its own ledger row and relays even nulls verbatim.
func TestNativeMessagesNullCache(t *testing.T) {
	const counts = `{"input_tokens":12,"output_tokens":6,"cache_read_input_tokens":null,"cache_creation_input_tokens":null}`
	const whole = `{"type":"message","usage":` + counts + `}`
	for _, c := range []struct {
		name, reply, contentType string
		unknown                  bool
	}{
		{"whole", whole, "application/json", true},
		{"stream", sse(`data: {"type":"message_start","message":{"usage":{"input_tokens":0}}}`,
			`data: {"type":"message_delta","usage":`+counts+`}`, `data: {"type":"message_stop"}`), "text/event-stream", true},
		{"zero", strings.ReplaceAll(whole, "null", "0"), "application/json", false},
		{"relay mark", `{"type":"message","usage":{"input_tokens":12,"output_tokens":6,"magpie_cache_unknown":true}}`, "application/json", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			fresh(t)
			setup(t, provider.Anthropic, &fake{reply: c.reply, ctype: c.contentType})
			w := nativeDo(nativeServe(t), "POST", "http://127.0.0.1:3425"+NativePath+"fake/v1/messages", "127.0.0.1:50000", `{"model":"m1"}`)
			if w.Code != 200 || w.Body.String() != c.reply {
				t.Fatalf("native reply: %d %s", w.Code, w.Body)
			}
			row := lastRecord(t)
			if row.Operation != "native" || row.Input != 12 || row.Output != 6 || row.CacheRead != 0 || row.CacheWrite != 0 || row.CacheUnknown != c.unknown {
				t.Errorf("booked %+v", row)
			}
		})
	}
}

// A measured miss and hit after an unknown whole reply, on the same gateway.
func TestMessagesCacheHitRate(t *testing.T) {
	fresh(t)
	setup(t, provider.Anthropic, &fake{refuse: func(body []byte) (int, string) {
		read, write := "null", "null"
		if strings.Contains(string(body), `"miss"`) {
			read, write = "0", "0"
		} else if strings.Contains(string(body), `"hit"`) {
			read, write = "8", "0"
		}
		return 200, `{"type":"message","id":"msg_1","role":"assistant","model":"m1","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":12,"output_tokens":6,"cache_read_input_tokens":` + read + `,"cache_creation_input_tokens":` + write + `}}`
	}})
	h := lanGuard(New().Handler())
	call := func(method, path, body string) string {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	for i, turn := range []string{"unknown", "miss", "hit"} {
		body := call("POST", "/v1/messages", `{"model":"fake/m1","max_tokens":32,"messages":[{"role":"user","content":"`+turn+`"}]}`)
		if _, err := dshUsage(body); err != nil {
			t.Fatal(err)
		}
		var summary usageapi.Usage
		var page usageapi.Ledger
		for path, dst := range map[string]any{"/v1/magpie/usage": &summary, "/v1/magpie/usage/requests": &page} {
			if err := json.Unmarshal([]byte(call("GET", path+"?period=all", "")), dst); err != nil {
				t.Fatal(err)
			}
		}
		for _, totals := range []usage.Totals{summary.Totals, page.Totals} {
			if totals.Input != 12*(i+1) || totals.Output != 6*(i+1) || totals.CacheUnknown != 12 || totals.CacheUnknownCalls != 1 {
				t.Errorf("after %s: %+v", turn, totals)
			}
		}
		for name, rate := range map[string]*float64{"summary": summary.CacheHitRate, "requests": page.CacheHitRate} {
			if i == 0 && rate != nil {
				t.Errorf("%s: unknown turn gave rate %v", name, *rate)
			}
			if i > 0 {
				want := 0.0
				if turn == "hit" {
					want = 8.0 / (12 + 12 + 8)
				}
				if rate == nil || *rate != want {
					t.Errorf("%s after %s: want rate %v", name, turn, want)
				}
			}
		}
	}
}
