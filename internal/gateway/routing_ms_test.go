package gateway

import (
	"net/http"
	"testing"
	"time"
)

// A vendor that names the wait in its own milliseconds header — DuMate's
// Guard-Retry-After-Ms (#9250), which resets its window on every refused
// ask — says it as Retry-After-Ms does: the seat rests the window out,
// not on the ladder whose cap sits under it. One named Retry-After-Ms
// exactly keeps its place over the others.
func TestRetryAfterMsUnderAnyName(t *testing.T) {
	now := time.Now()
	h := http.Header{}
	h.Set("Guard-Retry-After-Ms", "2339318")
	if got := retryAfterSaid(h, now); got != 2339318*time.Millisecond {
		t.Fatalf("a Guard-Retry-After-Ms: %v", got)
	}
	h = http.Header{}
	h.Set("X-Retry-After-Ms", "45000")
	if got := retryAfterSaid(h, now); got != 45*time.Second {
		t.Fatalf("an X-Retry-After-Ms: %v", got)
	}
	// the exact name stands over a longer one of another kind: the
	// vendor's own header is its word
	h = http.Header{}
	h.Set("Retry-After-Ms", "60000")
	h.Set("Guard-Retry-After-Ms", "2339318")
	if got := retryAfterSaid(h, now); got != time.Minute {
		t.Fatalf("Retry-After-Ms beside another: %v", got)
	}
	// and a plain Retry-After still answers when no milliseconds header
	// names anything
	h = http.Header{}
	h.Set("Retry-After", "90")
	if got := retryAfterSaid(h, now); got != 90*time.Second {
		t.Fatalf("a plain Retry-After: %v", got)
	}
	// a seat refused with the vendor's window named rests past the
	// rate ladder's cap, so the next ask lands after the window
	s := &Server{}
	h = http.Header{}
	h.Set("Guard-Retry-After-Ms", "2339318")
	r := s.restAfter(candidate{rest: "t#guard"}, 429, h, []byte("user_rate_limit_exceeded"))
	if r.Until.Sub(now) < 30*time.Minute {
		t.Fatalf("a seat whose vendor names 39 minutes: %v (%s)", r.Until.Sub(now), r.By)
	}
}
