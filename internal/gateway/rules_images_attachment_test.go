package gateway

import (
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// An image that arrives as a file attachment — a Chat file part whose
// data: URL is an image's, Qoder's files part, Responses' input_file —
// carries the image to the model all the same, so the images rule reads
// it as one (#10133): the whole screenshot-heavy session of attachments
// is routed by it, not classified by text alone. A file that is no image
// matches no images rule, as before.
func TestRuleImagesReadsAnAttachment(t *testing.T) {
	const img = `{"model":"group/r","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"look"},` +
		`{"type":"file","file":{"file_data":"data:image/png;base64,aGVsbG8=","filename":"shot.png"}}]}]}`
	s, a, b := ruled(t, provider.Rule{Use: "b/big", Images: true})
	code, out := postAs(t, s, "x", img)
	if r := lastRoute(s); code != 200 || !strings.Contains(out, "from kb") || r.Rule.N != 1 || !r.Rule.Images {
		t.Fatalf("%d %s %+v", code, out, r.Rule)
	}
	if a.n() != 0 || b.n() != 1 {
		t.Fatalf("a %d b %d", a.n(), b.n())
	}
	// a file that is no image is no image to the rule
	const pdf = `{"model":"group/r","messages":[{"role":"user","content":[` +
		`{"type":"text","text":"read"},` +
		`{"type":"file","file":{"file_data":"data:application/pdf;base64,aGVsbG8=","filename":"doc.pdf"}}]}]}`
	if code, out := postAs(t, s, "y", pdf); code != 200 || !strings.Contains(out, "from ka") {
		t.Fatalf("%d %s", code, out)
	}
	if a.n() != 1 || b.n() != 1 {
		t.Fatalf("a %d b %d", a.n(), b.n())
	}
}
