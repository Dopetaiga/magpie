package gateway

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// mcpTurns is a Claude Code conversation after one call of its MCP
// connector: the call and its result are mcp_tool_use and
// mcp_tool_result blocks, which the history keeps for good (#9469).
const mcpTurns = `[` +
	`{"role":"user","content":"hi"},` +
	`{"role":"assistant","content":[{"type":"text","text":"fetch"},` +
	`{"type":"mcp_tool_use","id":"mcptu_1","name":"webReader","server_name":"web-reader","input":{"url":"https://example.com"}}]},` +
	`{"role":"user","content":[{"type":"mcp_tool_result","tool_use_id":"mcptu_1","content":[{"type":"text","text":"Example Domain"}]}]},` +
	`{"role":"user","content":"summarize"}]`

const mcpHistory = `{"model":"m1","max_tokens":32,"messages":` + mcpTurns + `}`

// A relay that speaks Anthropic but not the MCP connector's blocks turns
// every turn of such a session away (OpenCode Go: 400 "content type
// mcp_tool_use requires a native Anthropic Messages target"), so the
// session is dead from the first remote-MCP call on. The relay tells the
// blocks in words instead: the call naming its server, tool and
// arguments, the result carrying what it answered.
func TestAnthropicPassthroughTellsMCPBlocksInWords(t *testing.T) {
	f := &fake{t: t, ctype: "application/json", reply: `{"id":"msg","type":"message","content":[]}`}
	f.refuse = func(b []byte) (int, string) {
		if bytes.Contains(b, []byte(`"type":"mcp_tool_use"}`)) || bytes.Contains(b, []byte(`"type":"mcp_tool_result"`)) {
			return 400, `{"type":"error","error":{"type":"invalid_request_error","message":"messages[1].content[1].type: content type mcp_tool_use requires a native Anthropic Messages target"}}`
		}
		return 0, ""
	}
	setup(t, provider.Anthropic, f)
	code, body := post(t, "/v1/messages", mcpHistory)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if bytes.Contains(f.got, []byte(`"type":"mcp_tool_use"}`)) || bytes.Contains(f.got, []byte(`"type":"mcp_tool_result"`)) {
		t.Fatalf("the MCP blocks went to the relay as themselves:\n%s", f.got)
	}
	for _, want := range []string{"web-reader", "webReader", "https://example.com", "Example Domain"} {
		if !bytes.Contains(f.got, []byte(want)) {
			t.Fatalf("%q is gone from what the relay was sent:\n%s", want, f.got)
		}
	}
}

// Anthropic's own API takes the connector's blocks: a history that holds
// them goes to it as it came.
func TestAnthropicPassthroughKeepsMCPBlocksForAnthropic(t *testing.T) {
	s, up := fasted(t)
	postFrom(t, s, "opencode", "/v1/messages", `{"model":"an/claude-opus-5-5","max_tokens":32,"messages":`+mcpTurns+`}`)
	host, _, _, body := up.last(t)
	if host != "api.anthropic.com" {
		t.Fatalf("sent to %s", host)
	}
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 4 {
		t.Fatalf("messages: %v", msgs)
	}
	blocks, _ := msgs[1].(map[string]any)["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("the assistant turn: %v", blocks)
	}
	call, _ := blocks[1].(map[string]any)
	if call["type"] != "mcp_tool_use" || call["id"] != "mcptu_1" || call["server_name"] != "web-reader" {
		t.Fatalf("the call was not kept as it came: %v", call)
	}
	result, _ := msgs[2].(map[string]any)["content"].([]any)
	if len(result) != 1 || result[0].(map[string]any)["type"] != "mcp_tool_result" {
		t.Fatalf("the result was not kept as it came: %v", result)
	}
}

// counted as the turn will be sent: the count of such a history, at the
// relay that turns the blocks away, is of the words too
func TestCountTokensTellsMCPBlocksInWords(t *testing.T) {
	f := &fake{t: t, ctype: "application/json", reply: `{"input_tokens":12}`}
	f.refuse = func(b []byte) (int, string) {
		if bytes.Contains(b, []byte(`"type":"mcp_tool_use"}`)) || bytes.Contains(b, []byte(`"type":"mcp_tool_result"`)) {
			return 400, `{"type":"error","error":{"type":"invalid_request_error","message":"content type mcp_tool_use requires a native Anthropic Messages target"}}`
		}
		return 0, ""
	}
	setup(t, provider.Anthropic, f)
	code, body := post(t, "/v1/messages/count_tokens", mcpHistory)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if f.calls != 1 || bytes.Contains(f.got, []byte(`"type":"mcp_tool_use"}`)) {
		t.Fatalf("%d calls, sent:\n%s", f.calls, f.got)
	}
}

// TestMCPBlocksOutLeavesOtherBodiesAsTheyCame holds that a body without
// the blocks comes back byte for byte: none at all, the block's name in
// words alone, and a history whose messages say their content as strings.
func TestMCPBlocksOutLeavesOtherBodiesAsTheyCame(t *testing.T) {
	for _, in := range []string{
		`{"model":"m1","max_tokens":5,"messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"m1","max_tokens":5,"messages":[{"role":"user","content":"the mcp_tool_use block is Anthropic's"}]}`,
		`{"model":"m1","max_tokens":5,"messages":[{"role":"user","content":"mcp_tool_use"},{"role":"assistant","content":"mcp_tool_result"}]}`,
	} {
		if out := mcpBlocksOut([]byte(in)); !bytes.Equal(out, []byte(in)) {
			t.Fatalf("%s was rewritten:\n%s", in, out)
		}
	}
}

func TestMCPBlocksOutTellsThemInWords(t *testing.T) {
	in := []byte(`{"model":"m1","messages":[` +
		`{"role":"assistant","content":[{"type":"mcp_tool_use","id":"mcptu_2","name":"draw","input":{"prompt":"a cat"}}]},` +
		`{"role":"user","content":[{"type":"mcp_tool_result","tool_use_id":"mcptu_2","content":"a drawing"},{"type":"text","text":"go on"}]},` +
		`{"role":"assistant","content":[{"type":"mcp_tool_use","id":"mcptu_3","name":"ping","server_name":"net","input":null}]},` +
		`{"role":"user","content":[{"type":"mcp_tool_result","tool_use_id":"mcptu_3"}]}]}`)
	out := mcpBlocksOut(in)
	var got struct {
		Messages []struct {
			Content []map[string]any `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
	if len(got.Messages) != 4 {
		t.Fatalf("%d messages left:\n%s", len(got.Messages), out)
	}
	if text := got.Messages[0].Content; len(text) != 1 || text[0]["text"] != "[An MCP tool call was made here (id mcptu_2, draw, arguments {\"prompt\":\"a cat\"}).]" {
		t.Fatalf("the call in words: %v", text)
	}
	if text := got.Messages[1].Content; len(text) != 2 || text[0]["text"] != "[The MCP tool mcptu_2 answered: a drawing]" || text[1]["text"] != "go on" {
		t.Fatalf("the result in words, the text beside it kept: %v", text)
	}
	if text := got.Messages[2].Content; len(text) != 1 || text[0]["text"] != "[An MCP tool call was made here (id mcptu_3, net/ping, arguments {}).]" {
		t.Fatalf("a call's server named with it: %v", text)
	}
	if text := got.Messages[3].Content; len(text) != 1 || text[0]["text"] != "[The MCP tool mcptu_3 answered.]" {
		t.Fatalf("a result that says nothing: %v", text)
	}
}
