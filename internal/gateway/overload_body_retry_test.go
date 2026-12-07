package gateway

import (
	"net/http"
	"testing"

	"github.com/yetone/magpie/internal/provider"
	"time"
)

// A 529 the ChatGPT backend carries in its stream names its wait in the
// error's own headers field — "retry-after": "353" — which no response
// header carries (#9332). The overloaded rest reads that as the vendor's
// word, as a response header's would be read, so the seat sits the wait
// out instead of stepping back on every cooldown; a refusal that names
// no wait rests as briefly as before.
func TestOverloadRestReadsTheCarriedRetryAfter(t *testing.T) {
	now := time.Now()
	s := &Server{}
	body := []byte(`{"message":"Our servers are currently overloaded. Please try again later.","type":"service_unavailable_error","code":"server_is_overloaded","headers":{"retry-after":"353","retry-after-ms":"353000"}}`)
	r := s.restAfter(candidate{p: provider.Provider{ID: "opool", Name: "OPool"}, model: "gpt-6.2-sol", rest: "opool#u"}, 529, http.Header{}, body)
	if d := r.Until.Sub(now); d < 5*time.Minute {
		t.Fatalf("the vendor's 353s was heard as %v (%s)", d, r.By)
	}
	// milliseconds spelling too
	body = []byte(`{"code":"server_is_overloaded","headers":{"retry-after-ms":"240000"}}`)
	r = s.restAfter(candidate{p: provider.Provider{ID: "opool", Name: "OPool"}, model: "gpt-6.2-sol", rest: "opool#u"}, 529, http.Header{}, body)
	if d := r.Until.Sub(now); d < 2*time.Minute {
		t.Fatalf("the vendor's 240000ms was heard as %v (%s)", d, r.By)
	}
	// and one that says nothing of a wait rests as it did
	r = s.restAfter(candidate{p: provider.Provider{ID: "opool", Name: "OPool"}, model: "gpt-6.2-sol", rest: "opool#v"}, 529, http.Header{}, []byte(`{"code":"server_is_overloaded"}`))
	if d := r.Until.Sub(now); d > time.Minute {
		t.Fatalf("a bare overload rested %v (%s)", d, r.By)
	}
}
