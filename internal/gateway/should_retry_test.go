package gateway

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
)

// A vendor's X-Should-Retry: false — the word magpie sends its own
// clients — is read coming back: its 503 is not asked again in the
// patience's rounds, and the client gets the structured 503 at once
// (#10388). A 503 that says nothing of the kind keeps the rounds, as the
// patience's own tests hold.
func TestShouldRetryFalseEndsTheRounds(t *testing.T) {
	scaled(t, 2*time.Second)
	u := &busyUpstream{replies: []busyReply{{code: 503, shouldRetryFalse: true, body: `{"error":{"message":"overloaded"}}`}}}
	_ = busyProviderWaiting(t, u, 30)
	code, body := post(t, "/v1/chat/completions", singleAsk(false))
	if u.asked() > 2 {
		t.Fatalf("%d asks with X-Should-Retry: false, want the first and at most the same-one retry", u.asked())
	}
	if code != 503 || !strings.Contains(body, "overloaded") {
		t.Fatalf("%d %s", code, body)
	}
}

// noteBusy itself: a candidate whose refusal said not to retry isn't
// added to the replan's list; one that said nothing is.
func TestNoteBusyReadsShouldRetry(t *testing.T) {
	c := candidate{p: provider.Provider{ID: "lan"}, model: "m"}
	h := http.Header{}
	h.Set("X-Should-Retry", "false")
	if list := noteBusy(nil, c, h); len(list) != 0 {
		t.Fatalf("a don't-retry was noted: %v", list)
	}
	if list := noteBusy(nil, c, http.Header{}); len(list) != 1 {
		t.Fatalf("a plain busy wasn't noted: %v", list)
	}
	h.Set("X-Should-Retry", "true")
	if list := noteBusy(nil, c, h); len(list) != 1 {
		t.Fatalf("a may-retry wasn't noted: %v", list)
	}
}
