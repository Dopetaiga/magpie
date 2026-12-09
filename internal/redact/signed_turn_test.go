package redact

import (
	"strings"
	"testing"
)

// A turn a vendor sealed: the text beside its signed thinking is checked
// against what the vendor wrote too, so masking a value there turns every
// later turn of the session away (anthropic-genai-bridge: "Signed GenAI
// history no longer matches its text Part boundaries", #9566). The turn's
// text goes back as written; a turn without a signature, and a tool's
// result, are masked as before.
func TestSignedTurnTextStaysAsWritten(t *testing.T) {
	o := Options{Secrets: true, Personal: true}
	const email = "rina.k@acme-labs.io"
	signed := `{"messages":[` +
		`{"role":"user","content":"write to her about the launch"},` +
		`{"role":"assistant","content":[` +
		`{"type":"thinking","thinking":"she asked about the launch","signature":"EqMBCkYIBxgC"},` +
		`{"type":"text","text":"I will write to ` + email + ` about the launch."}]},` +
		`{"role":"user","content":"thanks"}]}`
	out, n := MaskJSON([]byte(signed), o)
	if !strings.Contains(string(out), email) {
		t.Fatalf("a signed turn's text was rewritten:\n%s", out)
	}
	if n != 0 {
		t.Fatalf("masked %d values of a signed turn: %s", n, out)
	}
	// Gemini's own shape: the parts beside a thoughtSignature'd one
	parts := `{"contents":[{"role":"user","parts":[{"text":"write to her"}]},` +
		`{"role":"model","parts":[{"text":"I will write to ` + email + `."},{"thoughtSignature":"EqMBCkYIBxgC","text":"about the launch"}]}]}`
	if out, _ := MaskJSON([]byte(parts), o); !strings.Contains(string(out), email) {
		t.Fatalf("a signed turn's part was rewritten:\n%s", out)
	}
	// a turn without a signature is masked as before
	plain := `{"messages":[{"role":"assistant","content":[{"type":"text","text":"I will write to ` + email + ` about the launch."}]}]}`
	if out, n := MaskJSON([]byte(plain), o); strings.Contains(string(out), email) || n != 1 {
		t.Fatalf("an unsigned turn kept the value: %s", out)
	}
	// and a tool's result still is
	tool := `{"messages":[{"role":"user","content":[{"type":"tool_result","content":"her address is ` + email + `"}]}]}`
	if out, n := MaskJSON([]byte(tool), o); strings.Contains(string(out), email) || n != 1 {
		t.Fatalf("a tool's result kept the value: %s", out)
	}
}
