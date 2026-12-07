package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
)

// A strict Messages upstream that takes no thinking field refuses the ask
// magpie's own injection makes with words that name no thinking at all —
// "Unsupported Messages request" (#9342) — so no matcher read it as one
// about thinking, and the turn was lost instead of asked again as the
// client sent it. Such a refusal is learned like the spoken ones: the ask
// goes again without the field, and from then on the model takes the
// field only once magpie has heard otherwise.
func TestStrictUpstreamFirstAskGoesAsSent(t *testing.T) {
	fresh(t)
	var mu sync.Mutex
	var sent []string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
		if gjson.Get(string(b), "thinking.type").Str == "disabled" || strings.Contains(string(b), `"thinking":{"type":"disabled"}`) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"Unsupported Messages request"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(up.Close)
	if err := provider.Save(provider.Provider{ID: "bailu", Name: "Bailu", Key: "k",
		Anthropic: up.URL, Models: []string{"bailu-2.8"}}); err != nil {
		t.Fatal(err)
	}
	s := New()
	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/messages", strings.NewReader(
			`{"model":"bailu/bailu-2.8","max_tokens":32,"messages":[{"role":"user","content":"ping"}]}`)))
		return rec
	}
	rec := post()
	if rec.Code != 200 {
		t.Fatalf("the first ask failed as it did: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	n := len(sent)
	first, again := sent[0], sent[1]
	mu.Unlock()
	if n != 2 {
		t.Fatalf("asks: %d", n)
	}
	if gjson.Get(first, "thinking").Raw == "" {
		t.Errorf("the first ask went as the client sent it, without the field magpie adds: %s", first)
	}
	if gjson.Get(again, "thinking").Exists() {
		t.Errorf("the ask after the refusal carried the field again: %s", again)
	}

	// and from then on the field is left off from the start: one ask, as
	// the client sent it
	rec = post()
	if rec.Code != 200 {
		t.Fatalf("the ask after the mark: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(sent) != 3 {
		t.Fatalf("asks after the mark: %d", len(sent))
	}
	if gjson.Get(sent[2], "thinking").Exists() {
		t.Errorf("the field magpie knows the model takes none of was sent again: %s", sent[2])
	}
}
