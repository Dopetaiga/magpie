package gateway

import (
	"bytes"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// serverSearch is a Responses turn whose tool search the upstream ran
// itself (execution server, or none): its items name themselves with id
// and carry no call_id (#9599).
const serverSearch = `{"model":"m1","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}},{"type":"tool_search"}],"input":[` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"weather in Tokyo"}]},` +
	`{"type":"tool_search_call","id":"tsc_1","execution":"server","status":"completed","arguments":{"paths":["get_weather"]}},` +
	`{"type":"tool_search_output","id":"tso_1","execution":"server","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}]},` +
	`{"type":"message","role":"user","content":[{"type":"input_text","text":"now ask it"}]}]}`

// A server-hosted search's items are the upstream's own shape already:
// rewritten into function_call with the call_id it never had, every turn
// that replays them is turned away. They go as they came; a client search
// beside them keeps its conversion.
func TestServerToolSearchGoesAsItCame(t *testing.T) {
	f := &fake{t: t, ctype: "application/json", reply: `{"id":"r1","object":"response","status":"completed","model":"m1","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}`}
	f.refuse = func(b []byte) (int, string) {
		if bytes.Contains(b, []byte(`"call_id":null`)) {
			return 400, `{"error":{"message":"Invalid 'call_id': null","type":"invalid_request_error"}}`
		}
		return 0, ""
	}
	setup(t, provider.Responses, f)
	code, body := post(t, "/v1/responses", serverSearch)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if bytes.Contains(f.got, []byte(`"call_id":null`)) {
		t.Fatalf("a server-hosted item went out with call_id null:\n%s", f.got)
	}
	for _, want := range []string{`"type":"tool_search_call"`, `"id":"tsc_1"`, `"type":"tool_search_output"`} {
		if !bytes.Contains(f.got, []byte(want)) {
			t.Fatalf("%q is gone from what the relay was sent:\n%s", want, f.got)
		}
	}

	// a client-executed search beside it: its call and its result are
	// the function's now, the server's items as they came
	client := `{"model":"m1","tools":[{"type":"tool_search","execution":"client","parameters":{"type":"object"}}],"input":[` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"find weather tools"}]},` +
		`{"type":"tool_search_call","call_id":"c1","arguments":{"paths":["get_weather"]}},` +
		`{"type":"tool_search_output","call_id":"c1","tools":[{"type":"function","name":"get_weather","parameters":{"type":"object"}}]},` +
		`{"type":"tool_search_call","id":"tsc_2","execution":"server","arguments":{"paths":["get_weather"]}},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"go on"}]}]}`
	if code, body := post(t, "/v1/responses", client); code != 200 {
		t.Fatalf("client search: %d %s", code, body)
	}
	if !bytes.Contains(f.got, []byte(`"call_id":"c1","name":"tool_search"`)) || !bytes.Contains(f.got, []byte(`"type":"function_call"`)) {
		t.Fatalf("the client's call wasn't converted:\n%s", f.got)
	}
	if !bytes.Contains(f.got, []byte(`"id":"tsc_2","type":"tool_search_call"`)) && !bytes.Contains(f.got, []byte(`"type":"tool_search_call","id":"tsc_2"`)) {
		t.Fatalf("the server's call was rewritten too:\n%s", f.got)
	}
}
