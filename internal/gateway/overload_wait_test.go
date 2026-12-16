package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

const overloadedWithWait = `{"error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"Our servers are currently overloaded. Please try again later.","headers":{"retry-after":371}}}`

func overloadStream(headers string) reply {
	event := strings.Replace(overloadedFailed, `"message":`, `"headers":{`+headers+`},"message":`, 1)
	return reply{200, "", sse(append(slices.Clone(overloadedLead), event)...)}
}

// The ChatGPT backend names its wait inside response.failed (#9332).
// On the last try, with no keepalive sent, only the sniffer sees it.
func TestCodexOneAccountOverloadWait(t *testing.T) {
	keep := keepHeldAfter
	keepHeldAfter = time.Hour
	t.Cleanup(func() { keepHeldAfter = keep })
	withMessage := overloadStream(`"retry-after":"371"`)
	withMessage.body = strings.Replace(withMessage.body, `"type":"response.failed"`, `"type":"response.failed","message":"unavailable"`, 1)
	byName := overloadStream(`"retry-after":"371"`)
	byName.body = strings.Replace(byName.body, `"type":"response.failed",`, "", 1)
	for _, tc := range []struct {
		name    string
		failure reply
		before  int
	}{
		{"seconds", overloadStream(`"retry-after":"371"`), 0},
		{"milliseconds", overloadStream(`"retry-after-ms":"371000"`), 0},
		{"both", overloadStream(`"retry-after":"371","retry-after-ms":"371000"`), 0},
		{"outer message", withMessage, 0},
		{"event name", byName, 0},
		{"overflow", overloadStream(`"retry-after":371,"retry-after-ms":1e999`), 0},
		{"last", overloadStream(`"retry-after":"371"`), lastRetries},
		{"last by name", byName, lastRetries},
		{"status", reply{529, "application/json", overloadedWithWait}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			replies := slices.Repeat([]reply{overloadStream("")}, tc.before)
			o := &overloadedBackend{replies: append(replies, tc.failure, reply{200, "", codexAnswer})}
			oneCodexAccount(t, o)
			start := time.Now()
			code, body := codexPost(t, oneAccountTurn)
			end := time.Now()
			h, run, held := overloadHold("gpt-5.5")
			const wait = 371 * time.Second
			if code != tc.failure.code || !strings.Contains(body, "server_is_overloaded") || strings.Contains(body, ": keepalive") ||
				o.asked() != tc.before+1 || !held || run.n != 1 || h.until.Before(start.Add(wait)) || h.until.After(end.Add(wait)) {
				t.Fatalf("status %d, asked %d, held %v for %v, step %d: %.250s", code, o.asked(), held, h.until.Sub(start), run.n, body)
			}
			rec := httptest.NewRecorder()
			codexServe(rec, oneAccountTurn)
			if rec.Code != 529 || rec.Header().Get("Retry-After") == "" || o.asked() != tc.before+1 {
				t.Fatalf("during wait: status %d, asked %d", rec.Code, o.asked())
			}
			key := codexOverKey("me@example.com", "gpt-5.5")
			if _, ok := codexHeld(key, h.until.Add(-time.Nanosecond)); !ok {
				t.Fatal("hold ended before its deadline")
			}
			if _, ok := codexHeld(key, h.until); ok {
				t.Fatal("still held at the deadline")
			}
			code, body = codexPost(t, oneAccountTurn)
			if _, run, held := overloadHold("gpt-5.5"); held || run.n != 0 || code != 200 || !strings.Contains(body, "hello") || o.asked() != tc.before+2 {
				t.Fatalf("after wait: status %d, asked %d, held %v, step %d", code, o.asked(), held, run.n)
			}
		})
	}
}

// An explicit account error must not turn into a model overload when
// the sniffer sees only the message at the end of a direct reply.
func TestOverloadWaitNamedStatus(t *testing.T) {
	const demand = "We are experiencing high demand. Please try again shortly."
	for _, tc := range []struct{ status, message string }{
		{"429", demand}, {"401", "overloaded"}, {"402", "overloaded"},
	} {
		for _, variant := range []string{"typed", "by name", "by name with HTTP"} {
			t.Run(tc.status+"/"+variant, func(t *testing.T) {
				event := `event: response.failed` + "\n" + `data: {"response":{"status":"failed","error":{"status":` + tc.status +
					`,"message":"` + tc.message + `","headers":{"retry-after":"371"}}}}`
				if variant == "typed" {
					event = strings.Replace(event, `{"response":`, `{"type":"response.failed","response":`, 1)
				}
				failed := reply{200, "", sse(append(slices.Clone(overloadedLead), event)...)}
				o := &overloadedBackend{replies: []reply{failed, {200, "", codexAnswer}}}
				oneCodexAccount(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if variant == "by name with HTTP" && o.asked() == 0 {
						w.Header().Set("Retry-After", "371")
					}
					o.ServeHTTP(w, r)
				}))
				pause := retryPause
				retryPause = time.Second
				t.Cleanup(func() { retryPause = pause })
				code, body := codexPost(t, oneAccountTurn)
				h, run, held := overloadHold("gpt-5.5")
				asked := o.asked()
				next, answer := codexPost(t, oneAccountTurn)
				if code != 200 || !strings.Contains(body, tc.message) || asked != 1 || held || run.n != 0 ||
					next != 200 || !strings.Contains(answer, "hello") || o.asked() != 2 {
					t.Fatalf("first %d, asked %d, hold %v for %v, step %d, next %d, asked %d", code, asked, held, time.Until(h.until), run.n, next, o.asked())
				}
			})
		}
	}
}

func TestOverloadWaitLastCode(t *testing.T) {
	keep := keepHeldAfter
	keepHeldAfter = time.Hour
	t.Cleanup(func() { keepHeldAfter = keep })
	for _, hint := range []string{"HTTP", "none"} {
		t.Run(hint, func(t *testing.T) {
			last := overloadStream("")
			last.body = strings.Replace(last.body, "Our servers are currently overloaded.", "Temporarily unavailable.", 1)
			replies := slices.Repeat([]reply{overloadStream("")}, lastRetries)
			o := &overloadedBackend{replies: append(replies, last, reply{200, "", codexAnswer})}
			oneCodexAccount(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if hint == "HTTP" && o.asked() == lastRetries {
					w.Header().Set("Retry-After", "371")
				}
				o.ServeHTTP(w, r)
			}))
			start := time.Now()
			code, body := codexPost(t, oneAccountTurn)
			end := time.Now()
			h, run, held := overloadHold("gpt-5.5")
			if code != 200 || !strings.Contains(body, "Temporarily unavailable.") || strings.Contains(body, ": keepalive") || o.asked() != lastRetries+1 {
				t.Fatalf("first %d, asked %d: %.500s", code, o.asked(), body)
			}
			next, answer := codexPost(t, oneAccountTurn)
			if hint == "HTTP" {
				if !held || run.n != 1 || h.until.Before(start.Add(371*time.Second)) || h.until.After(end.Add(371*time.Second)) || next != 529 || o.asked() != lastRetries+1 {
					t.Fatalf("held %v for %v, step %d, next %d, asked %d", held, h.until.Sub(start), run.n, next, o.asked())
				}
			} else if held || run.n != 0 || next != 200 || !strings.Contains(answer, "hello") || o.asked() != lastRetries+2 {
				t.Fatalf("no wait: held %v, step %d, next %d, asked %d", held, run.n, next, o.asked())
			}
		})
	}
}

func TestOverloadWaitTranslatedEvent(t *testing.T) {
	const name = "response.failed"
	const data = `{"response":{"error":{"code":"server_is_overloaded","headers":{"retry-after":371}}}}`
	got := withResponseFailureType(provider.Responses, name, data)
	if !replyEnds(provider.Responses, got, "") || eventStatus(got) != 529 || carriedRetryAfter([]byte(got), time.Now()) != 371*time.Second {
		t.Fatalf("failure lost in translation: %s", got)
	}
	for _, tc := range []struct {
		proto      provider.Protocol
		name, data string
	}{
		{provider.Chat, name, data},
		{provider.Responses, "response.completed", data},
		{provider.Responses, name, `{"type":"response.completed","response":{"error":{"message":"overloaded"}}}`},
		{provider.Responses, name, `{"Type":"response.completed","response":{"error":{"message":"overloaded"}}}`},
		{provider.Responses, name, `{"response":{"error":null}}`},
		{provider.Responses, name, `{"response":{"metadata":{"error":{}}}}`},
		{provider.Responses, name, `{"error":{"message":"overloaded"}}`},
		{provider.Responses, name, data + " invalid"},
	} {
		if got := withResponseFailureType(tc.proto, tc.name, tc.data); got != tc.data {
			t.Errorf("%s %s: changed %q to %q", tc.proto, tc.name, tc.data, got)
		}
	}
}

func TestOverloadWaitStaysWithFailedEvent(t *testing.T) {
	const data = `data: {"response":{"error":{"code":"server_is_overloaded","headers":{"retry-after":371}}}}`
	for _, tc := range []struct {
		event string
		wait  time.Duration
	}{
		{"event: response.failed\n" + data, 371 * time.Second},
		{"event: response.failed\n\n" + data, 0},
		{"event: response.completed\n" + data, 0},
		{"event: response.failed\ndata: " + `{"response":{"error":null},"headers":{"retry-after":371}}`, 0},
		{"event: response.failed\n" + strings.Replace(data, `{"response":`, `{"usage":"odd","response":`, 1), 371 * time.Second},
		{"event: response.failed\n" + strings.Replace(data, `{"response":`, `{"type":"response.completed","response":`, 1), 0},
	} {
		s := newSniffer(provider.Responses, "text/event-stream")
		s.write([]byte(sse(tc.event)))
		if s.failedWait != tc.wait || tc.wait > 0 && s.failedNamed != 529 {
			t.Errorf("%q: wait %v, status %d", tc.event, s.failedWait, s.failedNamed)
		}
	}
}

// The sniffer lends out the event's bytes only until the next write.
// The error and the reply's accounting facts must survive that write.
func TestOverloadWaitSurvivesBufferReuse(t *testing.T) {
	const data = `"sequence_number":7,"response":{"id":"resp_keep","created_at":41,"model":"gpt-keep","reasoning":{"context":"all_turns"},"error":{"message":"overloaded","code":"server_is_overloaded","headers":{"retry-after-ms":1e999,"retry-after":"371"}}}`
	for _, typ := range []string{`"type":"response.failed",`, ""} {
		s := newSniffer(provider.Responses, "text/event-stream")
		s.write([]byte(sse("event: response.failed\ndata: {" + typ + data + "}")))
		s.write([]byte(sse(`data: {"pad":"` + strings.Repeat("x", 208) + `"}`)))
		u := s.usage()
		if s.failedWait != 371*time.Second || s.failedNamed != 529 || !strings.Contains(s.failed, "overloaded") ||
			u.ResponseID != "resp_keep" || u.Served != "gpt-keep" || u.reasoningContext != "all_turns" ||
			s.resp.id != "resp_keep" || s.resp.next != 8 || s.resp.created != 41 {
			t.Errorf("%q: %s, status %d, wait %v, tail %+v, usage %+v", typ, s.failed, s.failedNamed, s.failedWait, s.resp, u)
		}
	}
	s := newSniffer(provider.Chat, "text/event-stream")
	s.write([]byte(sse(`data: {"id":"chat_keep","error":null}`)))
	if s.ended || s.failed != "" || s.u.ResponseID != "chat_keep" {
		t.Fatalf("null Chat error: ended %v, error %q, id %q", s.ended, s.failed, s.u.ResponseID)
	}
}

func TestOverloadWaitDropsOversizedEventName(t *testing.T) {
	tooLong := make([]byte, sniffEventMost+1)
	for _, line := range []bool{true, false} {
		s := newSniffer(provider.Responses, "text/event-stream")
		s.line([]byte("event: response.failed"))
		if line {
			s.buf = tooLong
			s.write(nil)
		} else {
			s.data = tooLong[:sniffEventMost]
			s.line([]byte("data: more"))
		}
		s.write([]byte(sse(`data: {"response":{"error":{"message":"overloaded","headers":{"retry-after":371}}}}`)))
		if s.failedWait != 0 || s.failedNamed != 0 {
			t.Errorf("oversized line %v: the next event inherited status %d and wait %v", line, s.failedNamed, s.failedWait)
		}
	}
}

// A kept conversation may move to a healthy account immediately. Its
// original account waits even when the client speaks another protocol.
func TestCodexPoolOverloadWait(t *testing.T) {
	const turn = `"messages":[{"role":"user","content":"ping"}]}`
	for _, door := range []struct{ name, path, body string }{
		{"codex", CodexPath + "/responses", oneAccountTurn},
		{"responses whole", "/v1/responses", `{"model":"codex/gpt-5.5","input":"ping"}`},
		{"chat stream", "/v1/chat/completions", `{"model":"codex/gpt-5.5","stream":true,` + turn},
		{"chat whole", "/v1/chat/completions", `{"model":"codex/gpt-5.5",` + turn},
		{"messages", "/v1/messages", `{"model":"codex/gpt-5.5","max_tokens":50,` + turn},
	} {
		for _, tc := range []struct {
			name, key, value string
			wait             time.Duration
		}{
			{"body", "", "", 371 * time.Second},
			{"HTTP", "Retry-After", "97", 97 * time.Second},
			{"by name", "", "", 371 * time.Second},
			{"by name with HTTP", "Retry-After", "97", 97 * time.Second},
			{"reset", "X-Ratelimit-Reset-Requests", "113s", 113 * time.Second},
			{"invalid", "Retry-After", "bad", 371 * time.Second},
			{"status", "", "", 371 * time.Second},
		} {
			t.Run(door.name+"/"+tc.name, func(t *testing.T) {
				codexSignedIn(t, "spare@example.com")
				if err := provider.SetRouting("codex", provider.Drain); err != nil {
					t.Fatal(err)
				}
				if err := provider.SetAffinity("codex", provider.AffinitySession); err != nil {
					t.Fatal(err)
				}
				failed := overloadStream(`"retry-after":"371","retry-after-ms":"371000","x-private":"private-value"`)
				if strings.HasPrefix(tc.name, "by name") {
					failed.body = strings.Replace(failed.body, `"type":"response.failed",`, "", 1)
				}
				if tc.name == "status" {
					failed = reply{529, "application/json", overloadedWithWait}
				}
				var mu sync.Mutex
				var asked []string
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					acct := r.Header.Get("chatgpt-account-id")
					mu.Lock()
					asked = append(asked, acct+"/"+modelOf(body))
					first := len(asked) == 1
					mu.Unlock()
					w.Header()["Content-Type"] = nil
					if !first && acct == "acct-1" {
						if tc.key != "" {
							w.Header().Set(tc.key, tc.value)
						}
						if failed.ctype != "" {
							w.Header().Set("Content-Type", failed.ctype)
						}
						w.WriteHeader(failed.code)
						io.WriteString(w, failed.body)
						return
					}
					io.WriteString(w, codexAnswer)
				}))
				t.Cleanup(up.Close)
				base, pause := provider.CodexBase, retryPause
				provider.CodexBase, retryPause = up.URL+"/backend-api/codex", time.Millisecond
				t.Cleanup(func() { provider.CodexBase, retryPause = base, pause })
				s := New()
				post := func() {
					t.Helper()
					w := httptest.NewRecorder()
					r := httptest.NewRequest("POST", door.path, strings.NewReader(door.body))
					r.Header.Set("session_id", "same-conversation")
					if door.name == "codex" {
						r.Header.Set("Authorization", "Bearer chatgpt-token")
						r.Header.Set("chatgpt-account-id", "acct-1")
					} else {
						r.Header.Set("Authorization", "Bearer "+TokenFor("opencode"))
						r.Header.Set("anthropic-version", "2023-06-01")
					}
					s.Handler().ServeHTTP(w, r)
					if w.Code != 200 || !strings.Contains(w.Body.String(), "hello") || strings.Contains(w.Body.String(), "private-value") ||
						w.Header().Get("X-Private") != "" || w.Header().Get("Retry-After") != "" || w.Header().Get("Retry-After-Ms") != "" {
						t.Fatalf("reply %d %v %.300s", w.Code, w.Header(), w.Body.String())
					}
				}
				post()
				start := time.Now()
				post()
				end := time.Now()
				aff := lastRoute(s).Affinity
				if aff == nil || !aff.Kept {
					t.Fatalf("second turn had no affinity: %+v", aff)
				}
				rest, ok := restOf("codex@me@example.com/gpt-5.5")
				post()
				mu.Lock()
				defer mu.Unlock()
				const a, b = "acct-1/gpt-5.5", "acct-2/gpt-5.5"
				if !slices.Equal(asked, []string{a, a, b, b}) || !ok || rest.By != "overloaded" || rest.Failures != 1 ||
					rest.Until.Before(start.Add(tc.wait)) || rest.Until.After(end.Add(tc.wait)) {
					t.Fatalf("asked %v, rest %v by %q step %d, want %v", asked, rest.Until.Sub(start), rest.By, rest.Failures, tc.wait)
				}
			})
		}
	}
}

// Short waits pace the same-account retry. Only the error's own two
// retry fields count, and only for a vendor overload.
func TestOverloadWaitPassing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   time.Duration
	}{
		{"flat", 529, `{"code":"server_is_overloaded","headers":{"Retry-After-Ms":"125","retry-after":371}}`, 125 * time.Millisecond},
		{"error", 529, `{"error":{"headers":{"retry-after-ms":75,"retry-after":371}}}`, 75 * time.Millisecond},
		{"response", 503, `{"response":{"error":{"message":"The model is overloaded","headers":{"retry-after":"0.25"}}}}`, 250 * time.Millisecond},
		{"outer headers", 529, `{"headers":{"retry-after":371},"error":{"message":"overloaded"}}`, retryPause},
		{"other error", 529, `{"error":{"headers":{"retry-after":371}},"response":{"error":{"message":"overloaded"}}}`, retryPause},
		{"metadata", 529, `{"metadata":{"headers":{"retry-after":371}}}`, retryPause},
		{"reset", 529, `{"error":{"headers":{"x-ratelimit-reset-requests":"371s"}}}`, retryPause},
		{"prose", 529, `{"error":{"message":"overloaded, retry-after: 371"}}`, retryPause},
		{"unavailable", 503, `{"error":{"message":"try again","headers":{"retry-after":371}}}`, retryPause},
		{"rate", 429, `{"error":{"message":"We are experiencing high demand. Please try again shortly.","headers":{"retry-after":371}}}`, retryPause},
	} {
		if got, ok := passing(tc.status, nil, []byte(tc.body), 0); !ok || got != tc.want {
			t.Errorf("%s: passing %v after %v, want %v", tc.name, ok, got, tc.want)
		}
	}
	for _, bad := range []string{`0`, `-1`, `"bad"`, `"NaN"`, `"+Inf"`, `1e999`, `"1e25"`, `true`, `["371"]`, `{}`} {
		body := []byte(`{"error":{"headers":{"retry-after-ms":` + bad + `,"retry-after":"0.5"}}}`)
		if got, ok := passing(529, nil, body, 0); !ok || got != 500*time.Millisecond {
			t.Errorf("invalid milliseconds %s: passing %v after %v, want 0.5s", bad, ok, got)
		}
		body = []byte(`{"error":{"headers":{"retry-after":` + bad + `}}}`)
		if got, ok := passing(529, nil, body, 0); !ok || got != retryPause {
			t.Errorf("invalid seconds %s: passing %v after %v, want %v", bad, ok, got, retryPause)
		}
	}
}

func TestOverloadWaitDate(t *testing.T) {
	fresh(t)
	back := time.Now().UTC().Truncate(time.Second).Add(371 * time.Second)
	body := []byte(`{"error":{"headers":{"retry-after":"` + back.Format(http.TimeFormat) + `"}}}`)
	c := candidate{rest: "key", model: "gpt-5.5"}
	if r := New().restAfter(c, 529, nil, body); !r.Until.Equal(back) || r.By != "overloaded" {
		t.Fatalf("rest until %v by %s, want %v", r.Until, r.By, back)
	}
}

func TestOverloadWaitLeavesOtherFailuresAlone(t *testing.T) {
	fresh(t)
	s := New()
	for _, tc := range []struct {
		status           int
		message, why, by string
	}{
		{429, "We are experiencing high demand. Please try again shortly.", failRate, "cooldown"},
		{503, "The server is unavailable.", failOther, "backoff"},
	} {
		c := candidate{rest: tc.why, model: "gpt-5.5"}
		body := []byte(`{"error":{"message":"` + tc.message + `","headers":{"retry-after":371}}}`)
		r := s.restAfter(c, tc.status, nil, body)
		if r.Why != tc.why || r.By != tc.by || r.Key != c.restKey() || time.Until(r.Until) > fallbackCooldown {
			t.Errorf("%d: %+v", tc.status, r)
		}
	}
}

func TestOverloadWaitFloor(t *testing.T) {
	fresh(t)
	pause, jitter := retryPause, overloadJitter
	retryPause, overloadJitter = time.Second, func() float64 { return 1.1 }
	t.Cleanup(func() { retryPause, overloadJitter = pause, jitter })
	s := New()
	for _, tc := range []struct {
		name, body string
		header     http.Header
	}{
		{"HTTP", overloadedStatus, http.Header{"Retry-After": {"900"}}},
		{"carried", `{"error":{"code":"server_is_overloaded","headers":{"retry-after":900}}}`, nil},
	} {
		c := candidate{rest: tc.name, model: "gpt-5.5"}
		for i := range 6 {
			clearRest(c.restID())
			begin := time.Now()
			r := s.restAfter(c, 529, tc.header, []byte(tc.body))
			want := 600 * time.Second
			if i == 5 {
				want = 660 * time.Second
			}
			if r.By != "overloaded" || r.Failures != i+1 || r.Until.Before(begin.Add(want)) || r.Until.After(time.Now().Add(want)) {
				t.Errorf("%s step %d: rest %v by %q, %d failures, want %v", tc.name, i+1, r.Until.Sub(begin), r.By, r.Failures, want)
			}
		}
	}
}

func TestOverloadWaitHTTPFirst(t *testing.T) {
	for _, tc := range []struct {
		name, key, value, carried string
		again                     time.Duration // zero for a wait too long to retry
	}{
		{"long HTTP", "Retry-After", "371", `"retry-after-ms":120`, 0},
		{"short HTTP", "Retry-After", "0.025", `"retry-after-ms":371000`, 25 * time.Millisecond},
		{"bad HTTP", "Retry-After", "bad", `"retry-after":371`, 0},
		{"overflow HTTP", "Retry-After-Ms", "1e25", `"retry-after":371`, 0},
		{"short carried", "", "", `"retry-after-ms":"25"`, 25 * time.Millisecond},
		{"bad carried", "", "", `"retry-after":"bad"`, retryPause},
		{"missing", "", "", "", retryPause},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := &overloadedBackend{replies: []reply{overloadStream(tc.carried), {200, "", codexAnswer}}}
			oneCodexAccount(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.key != "" && o.asked() == 0 {
					w.Header().Set(tc.key, tc.value)
				}
				o.ServeHTTP(w, r)
			}))
			s := New()
			start := time.Now()
			rec := codexAskTold(s)
			end := time.Now()
			h, _, held := overloadHold("gpt-5.5")
			if tc.again > 0 {
				tries := lastRoute(s).Tries
				if rec.Code != 200 || o.asked() != 2 || held || !strings.Contains(rec.Body.String(), "hello") ||
					len(tries) != 2 || tries[0].Again != tc.again.Milliseconds() {
					t.Fatalf("status %d, asked %d, held %v, want retry after %v: %+v", rec.Code, o.asked(), held, tc.again, tries)
				}
			} else if rec.Code != 200 || o.asked() != 1 || !held || h.until.Before(start.Add(371*time.Second)) || h.until.After(end.Add(371*time.Second)) {
				t.Fatalf("status %d, asked %d, held %v for %v", rec.Code, o.asked(), held, h.until.Sub(start))
			}
		})
	}
}

func TestOverloadWaitAfterOutput(t *testing.T) {
	failed := overloadStream(`"retry-after":"371"`)
	failed.body = strings.Replace(failed.body, "event: response.failed", `data: {"type":"response.output_text.delta","delta":"started"}`+"\n\nevent: response.failed", 1)
	o := &overloadedBackend{replies: []reply{failed, {200, "", codexAnswer}}}
	oneCodexAccount(t, o)
	code, body := codexPost(t, oneAccountTurn)
	if code != 200 || o.asked() != 1 || !strings.Contains(body, "started") || !strings.Contains(body, "server_is_overloaded") {
		t.Fatalf("status %d, asked %d: %s", code, o.asked(), body)
	}
	if h, _, held := overloadHold("gpt-5.5"); held && time.Until(h.until) > 2*overloadRest() {
		t.Fatalf("used an error's wait after output: %v", time.Until(h.until))
	}
}
