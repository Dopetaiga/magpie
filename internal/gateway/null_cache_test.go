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
		{"gather null input", start + nulls, `"input_tokens":null,` + end + hit, false, 8},
		{"gather restated hit", start + hit, delta + nulls, false, 8},
		{"gather restated zero", start + zeros, delta + nulls, false, 0},
		{"gather restated omitted", start + hit, delta, false, 8},
		{"gather measured write only", start + hit, delta + `,"cache_read_input_tokens":null,"cache_creation_input_tokens":0`, false, 8},
		{"gather restated measured", start + hit, delta + zeros, false, 0},
		{"restated hit", start + hit, delta + nulls, false, 8},
		{"restated zero", start + zeros, delta + nulls, false, 0},
		{"restated omitted", start + hit, delta, false, 8},
		{"restated measured", start + hit, delta + zeros, false, 0},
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
					input, read := 12, c.read
					if strings.HasPrefix(c.last, blank) {
						input, read = 0, 0
					}
					wantCounts(t, "gathered", msg.Usage, input, read, 0, 6)
				}
			}
			if row.CacheUnknown != c.unknown || a.CacheUnknown != c.unknown || route.Usage[0].CacheUnknown != c.unknown {
				t.Errorf("unknown in ledger, observer, route = %v, %v, %v, want %v", row.CacheUnknown, a.CacheUnknown, route.Usage[0].CacheUnknown, c.unknown)
			}
			if row.Input != 12 || row.Output != 6 || row.CacheRead != c.read || row.CacheWrite != 0 ||
				a.CacheRead != c.read || route.Usage[0].CacheRead != c.read {
				t.Errorf("ledger %+v, cache read in observer and route %d, %d", row, a.CacheRead, route.Usage[0].CacheRead)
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

// A delta can count the same input again before the rest of the counts
// arrive. A repeated total without a split still costs what it did (#11751).
func TestMessagesRestatedCacheWrites(t *testing.T) {
	const (
		hit       = `"cache_read_input_tokens":8`
		hour      = `"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":5}`
		both      = hit + "," + hour
		short     = `"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":5,"ephemeral_1h_input_tokens":0}`
		gap       = `"input_tokens":12,"cache_read_input_tokens":null,"cache_creation_input_tokens":null`
		longPart  = `"cache_creation":{"ephemeral_1h_input_tokens":3}`
		shortPart = `"cache_creation":{"ephemeral_5m_input_tokens":2}`
	)
	for _, c := range []struct {
		name, start              string
		updates                  []string
		input, read, write, hour int
	}{
		{"read then write", hit, []string{gap, hour, gap}, 12, 8, 5, 5},
		{"write then read", hour, []string{gap, hit, gap}, 12, 8, 5, 5},
		{"same write", hour, []string{gap, `"input_tokens":12,"cache_creation_input_tokens":5`, gap}, 12, 0, 5, 5},
		{"new write", hour, []string{gap, `"input_tokens":12,"cache_creation_input_tokens":3`, gap}, 12, 0, 3, 0},
		{"new split", hour, []string{gap, `"input_tokens":12,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":5}`, gap}, 12, 0, 5, 0},
		{"new zero", hour, []string{gap, `"input_tokens":12,"cache_read_input_tokens":0,"cache_creation_input_tokens":0`, gap}, 12, 0, 0, 0},
		{"repeat write", both, []string{gap, `"input_tokens":12,"cache_read_input_tokens":null,"cache_creation_input_tokens":5`}, 12, 8, 5, 5},
		{"repeat read", both, []string{gap, `"input_tokens":12,"cache_read_input_tokens":8,"cache_creation_input_tokens":null`}, 12, 8, 5, 5},
		{"zero read", both, []string{gap, `"input_tokens":12,"cache_read_input_tokens":0`}, 12, 0, 5, 5},
		{"zero write", both, []string{gap, `"input_tokens":12,"cache_creation_input_tokens":0`}, 12, 8, 0, 0},
		{"all cached", both, []string{gap, `"input_tokens":0,"cache_read_input_tokens":0,"cache_creation_input_tokens":5`}, 0, 0, 5, 5},
		{"short before gap", hour, []string{short, gap}, 12, 0, 5, 0},
		{"short between gaps", hour, []string{gap, short, gap}, 12, 0, 5, 0},
		{"partial split", hour, []string{gap, `"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":0}`}, 12, 0, 5, 5},
		{"hour then short", longPart, []string{gap, shortPart}, 12, 0, 5, 3},
		{"short then hour", shortPart, []string{gap, longPart}, 12, 0, 5, 3},
		{"hour then total", longPart, []string{`"cache_creation_input_tokens":5`}, 12, 0, 5, 3},
		{"complete then short", `"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":3}`, []string{shortPart}, 12, 0, 3, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newSniffer(provider.Anthropic, "text/event-stream")
			s.parse([]byte(`{"type":"message_start","message":{"usage":{"input_tokens":12,` + c.start + `}}}`))
			for _, fields := range c.updates {
				s.parse([]byte(`{"type":"message_delta","usage":{` + fields + `}}`))
			}
			// Native books the sniffer directly. A relay adds its result
			// to the call first, even when the final input was zero.
			var call Usage
			counts := s.usage()
			call.add(counts)
			for _, got := range []Usage{counts, call} {
				u := got.saidBy(provider.Provider{})
				if u.Input != c.input || u.CacheRead != c.read || u.CacheWrite != c.write || u.CacheWrite1h != c.hour || u.cacheNotCounted() {
					t.Errorf("booked %+v, want input %d, read %d, write %d (%d for an hour)", u, c.input, c.read, c.write, c.hour)
				}
			}
		})
	}
}

// A Remote magpie can repeat just one duration alongside a null write
// count. Its gathered Message still contains the total (#11751).
func TestMessagesCacheWriteDuration(t *testing.T) {
	const (
		start = `data: {"type":"message_start","message":{"type":"message","usage":{"input_tokens":20,"cache_read_input_tokens":8,"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}}}}`
		part  = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":20,"output_tokens":6,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"cache_creation":`
		total = `data: {"type":"message_delta","usage":{"input_tokens":20,"cache_creation_input_tokens":5}}`
		stop  = `data: {"type":"message_stop"}`
	)
	for _, tc := range []struct{ name, split string }{
		{"hour", `{"ephemeral_1h_input_tokens":3}`},
		{"short", `{"ephemeral_5m_input_tokens":2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update := part + tc.split + `}}`
			for _, stream := range []string{sse(start, update, stop), sse(start, update, total, stop)} {
				body, status, prompt, err := gatherMessages(strings.NewReader(stream))
				if err != nil || status != 200 || prompt == nil || topGet(body, "usage").Get("cache_creation_input_tokens").Int() != 5 {
					t.Fatalf("gathered %d %s, %v", status, body, err)
				}
				u := prompt.saidBy(provider.Provider{})
				if u.Input != 20 || u.CacheRead != 8 || u.CacheWrite != 5 || u.CacheWrite1h != 3 || u.cacheNotCounted() {
					t.Errorf("booked %+v for %s", u, stream)
				}
			}
		})
	}
}

// Both durations together can revise their earlier sum. Only a write
// total the provider actually reported still counts alongside them.
func TestMessagesCacheSplitChanges(t *testing.T) {
	const (
		first   = `"input_tokens":20,"cache_read_input_tokens":8,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}`
		smaller = `"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":2`
	)
	for _, c := range []struct {
		name, start, split string
		repeat             bool
		write, hour        int
	}{
		{"inferred", first, smaller, false, 3, 2},
		{"then total", first, smaller, true, 3, 2},
		{"declared", first + `,"cache_creation_input_tokens":5`, smaller, false, 5, 2},
		{"short only", first, `"ephemeral_5m_input_tokens":1`, false, 5, 3},
		{"zero hour", first, `"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":0`, false, 1, 0},
		{"zero split", first, `"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0`, false, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			events := []string{
				`data: {"type":"message_start","message":{"type":"message","usage":{` + c.start + `}}}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"input_tokens":20,"output_tokens":6,"cache_read_input_tokens":null,"cache_creation_input_tokens":null,"cache_creation":{` + c.split + `}}}`,
			}
			if c.repeat {
				events = append(events, `data: {"type":"message_delta","usage":{"input_tokens":20,"cache_creation_input_tokens":3}}`)
			}
			stream := sse(append(events, `data: {"type":"message_stop"}`)...)
			body, status, prompt, err := gatherMessages(strings.NewReader(stream))
			if err != nil || status != 200 || prompt == nil || topGet(body, "usage").Get("cache_creation").Raw != "{"+c.split+"}" {
				t.Fatalf("gathered %d %s, %v", status, body, err)
			}
			s := newSniffer(provider.Anthropic, "text/event-stream")
			s.write([]byte(stream))
			for name, counts := range map[string]Usage{"gather": *prompt, "stream": s.usage()} {
				u := counts.saidBy(provider.Provider{})
				if u.Input != 20 || u.CacheRead != 8 || u.CacheWrite != c.write || u.CacheWrite1h != c.hour || u.cacheNotCounted() {
					t.Errorf("%s booked %+v, want %d writes, %d for an hour", name, u, c.write, c.hour)
				}
			}
		})
	}
}

// A positive split can be the only evidence that a zero input counts
// the prompt. The same split can exceed the total the vendor repeats.
func TestMessagesCacheSplitInput(t *testing.T) {
	const (
		first = `"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":3}`
		start = `"input_tokens":20,"cache_read_input_tokens":8,` + first
		hit   = `"input_tokens":null,"cache_read_input_tokens":8,"cache_creation_input_tokens":null,`
		pair  = `"cache_read_input_tokens":null,"cache_creation_input_tokens":null,`
		split = `"cache_creation":{"ephemeral_5m_input_tokens":1,"ephemeral_1h_input_tokens":2}`
		empty = `"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":0}`
		total = `"cache_creation_input_tokens":4`
	)
	for _, c := range []struct {
		name, first, last                   string
		input, read, stream, gathered, hour int
	}{
		{"zero", start, `"input_tokens":0,` + pair + split, 0, 8, 3, 3, 2},
		{"zero read", start, `"input_tokens":0,"cache_read_input_tokens":0,` + split, 0, 0, 3, 3, 2},
		{"null", start, `"input_tokens":null,` + pair + split, 20, 8, 3, 3, 2},
		{"omitted", start, pair + split, 20, 8, 3, 3, 2},
		{"placeholder", start, `"input_tokens":0,` + pair + empty, 20, 8, 5, 5, 3},
		{"clear inferred writes", `"input_tokens":0,` + first, hit + empty, 0, 8, 0, 0, 0},
		{"keep input", start, hit + empty, 20, 8, 0, 0, 0},
		{"keep reported total", start + `,"cache_creation_input_tokens":5`, hit + empty, 20, 8, 5, 5, 3},
		{"partial zero", start, hit + `"cache_creation":{"ephemeral_1h_input_tokens":0}`, 20, 8, 5, 5, 3},
		{"no input field", start, `"cache_read_input_tokens":8,` + empty, 20, 8, 5, 5, 3},
		{"repeated total", start + "," + total, total, 20, 8, 4, 5, 3},
		{"changed total", start + `,"cache_creation_input_tokens":5`, total, 20, 8, 4, 4, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			stream := sse(
				`data: {"type":"message_start","message":{"type":"message","usage":{`+c.first+`}}}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":6,`+c.last+`}}`,
				`data: {"type":"message_stop"}`)
			s := newSniffer(provider.Anthropic, "text/event-stream")
			s.write([]byte(stream))
			body, status, prompt, err := gatherMessages(strings.NewReader(stream))
			if err != nil || status != 200 || prompt == nil || !json.Valid(body) {
				t.Fatalf("gathered %d %s, %v", status, body, err)
			}
			check := func(path string, counts Usage, write int) {
				t.Helper()
				u := counts.saidBy(provider.Provider{})
				if u.Input != c.input || u.CacheRead != c.read || u.CacheWrite != write || u.CacheWrite1h != c.hour || u.cacheNotCounted() {
					t.Errorf("%s booked %+v, want input %d, read %d, write %d (%d for an hour)", path, u, c.input, c.read, write, c.hour)
				}
			}
			check("stream", s.usage(), c.stream)
			check("gather", *prompt, c.gathered)
		})
	}
}

// A hit can arrive without a new input, and a split before the first input.
// Check the stream, its second aggregation and the single gathered Message.
func TestMessagesCachePromptFields(t *testing.T) {
	const (
		gap   = `"input_tokens":12,"cache_read_input_tokens":null,"cache_creation_input_tokens":null`
		hit   = `"cache_read_input_tokens":8,"cache_creation_input_tokens":0`
		hour  = `"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_1h_input_tokens":5}`
		short = `"cache_creation_input_tokens":5,"cache_creation":{"ephemeral_5m_input_tokens":5,"ephemeral_1h_input_tokens":0}`
	)
	for _, c := range []struct {
		name, first, update, last string
		input, read, write        int
	}{
		{"null", gap, `"input_tokens":null,` + hit, `"output_tokens":6`, 12, 8, 0},
		{"clear write", `"input_tokens":12,` + hour, `"input_tokens":null,` + hit, `"output_tokens":6`, 12, 8, 0},
		{"omitted", gap, hit, `"output_tokens":6`, 12, 8, 0},
		{"zero", gap, `"input_tokens":0,` + hit, `"output_tokens":6`, 0, 8, 0},
		{"new input", gap, `"input_tokens":null,` + hit, `"input_tokens":13`, 13, 8, 0},
		{"zero start", `"input_tokens":0,` + hour, short, gap, 12, 0, 5},
		{"omitted start", hour, short, gap, 12, 0, 5},
		{"new total", hour, `"cache_creation_input_tokens":3,"cache_creation":{"ephemeral_5m_input_tokens":3}`, gap, 12, 0, 3},
	} {
		t.Run(c.name, func(t *testing.T) {
			stream := sse(
				`data: {"type":"message_start","message":{"type":"message","usage":{`+c.first+`}}}`,
				`data: {"type":"message_delta","usage":{`+c.update+`}}`,
				`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{`+c.last+`}}`,
				`data: {"type":"message_stop"}`)
			s := newSniffer(provider.Anthropic, "text/event-stream")
			s.write([]byte(stream))
			var call Usage
			call.add(s.usage())
			body, status, prompt, err := gatherMessages(strings.NewReader(stream))
			if err != nil || status != 200 || prompt == nil || !json.Valid(body) {
				t.Fatalf("gathered %d %s, %v", status, body, err)
			}
			for name, counts := range map[string]Usage{"stream": s.usage(), "call": call, "gather": *prompt} {
				u := counts.saidBy(provider.Provider{})
				if u.Input != c.input || u.CacheRead != c.read || u.CacheWrite != c.write || u.CacheWrite1h != 0 || u.cacheNotCounted() {
					t.Errorf("%s booked %+v, want input %d, read %d, 5m write %d", name, u, c.input, c.read, c.write)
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
