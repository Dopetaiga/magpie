package gateway

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/yetone/magpie/internal/provider"
)

// The MCP connector's blocks, mcp_tool_use and mcp_tool_result, are
// Anthropic's own API's to take, and Claude Code writes them into the
// history once it has called a remote MCP server through it, where they
// stay for good. A relay that speaks Anthropic but not the connector's
// blocks turns every turn of the session after that away for them
// (opencode-go: 400 "content type mcp_tool_use requires a native
// Anthropic Messages target", #9469). The relay is sent the blocks as
// words instead, in the imageOverCap manner: the call naming its id,
// server, tool and arguments, the result carrying what it answered, so
// the session goes on and the model still reads what happened. A target
// that takes the blocks — Anthropic's own API — keeps them as they came.

// mcpBlock is either of the MCP connector's blocks of a Messages
// request's history.
type mcpBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Server    string          `json:"server_name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

// mcpBlocksOut is a Messages request, relayed as the client wrote it,
// with its MCP connector blocks told in words. A body with none comes
// back byte for byte.
func mcpBlocksOut(body []byte) []byte {
	if !bodyHas(body, `"mcp_tool_use"`) && !bodyHas(body, `"mcp_tool_result"`) {
		return body
	}
	mcp := func(bl mcpBlock) bool { return bl.Type == "mcp_tool_use" || bl.Type == "mcp_tool_result" }
	var msgs []json.RawMessage
	raw, found, ok := topMember(body, "messages")
	if !ok || !found || decodeJSONView(raw, &msgs) != nil {
		return body
	}
	contents := make([][]json.RawMessage, len(msgs))
	seen := false
	for i, m := range msgs {
		var msg struct {
			Content json.RawMessage `json:"content"`
		}
		if decodeJSONView(m, &msg) != nil || decodeJSONView(msg.Content, &contents[i]) != nil {
			contents[i] = nil
			continue
		}
		for _, b := range contents[i] {
			var bl mcpBlock
			if decodeJSONView(b, &bl) == nil && mcp(bl) {
				seen = true
				break
			}
		}
	}
	if !seen {
		return body
	}
	out := make([]json.RawMessage, 0, len(msgs))
	for i, m := range msgs {
		if contents[i] == nil {
			out = append(out, m)
			continue
		}
		kept := make([]json.RawMessage, 0, len(contents[i]))
		changed := false
		for _, b := range contents[i] {
			var bl mcpBlock
			if decodeJSONView(b, &bl) != nil || !mcp(bl) {
				kept = append(kept, b)
				continue
			}
			changed = true
			if bl.Type == "mcp_tool_use" {
				kept = append(kept, textBlock(provider.Anthropic, mcpCallWords(bl)))
				continue
			}
			kept = append(kept, textBlock(provider.Anthropic, mcpResultWords(bl)))
		}
		if !changed {
			out = append(out, m)
			continue
		}
		var whole map[string]json.RawMessage
		if decodeJSON(m, &whole) != nil {
			return body
		}
		whole["content"], _ = marshalPlain(kept)
		nm, err := marshalPlain(whole)
		if err != nil {
			return body
		}
		out = append(out, nm)
	}
	arr, err := marshalPlain(out)
	if err != nil {
		return body
	}
	return withTopValue(body, "messages", arr)
}

// mcpCallWords is an mcp_tool_use block in words: its id, its server and
// tool, and the arguments as the client sent them, compacted.
func mcpCallWords(bl mcpBlock) string {
	args := "{}"
	if len(bl.Input) > 0 {
		var b bytes.Buffer
		if json.Compact(&b, bl.Input) == nil && b.Len() > 0 && !bytes.Equal(b.Bytes(), []byte("null")) {
			args = b.String()
		}
	}
	parts := make([]string, 0, 3)
	if bl.ID != "" {
		parts = append(parts, "id "+bl.ID)
	}
	who := bl.Name
	if bl.Server != "" {
		who = bl.Server + "/" + bl.Name
	}
	parts = append(parts, who, "arguments "+args)
	return "[An MCP tool call was made here (" + strings.Join(parts, ", ") + ").]"
}

// mcpResultWords is an mcp_tool_result block in words: its text, or a
// note that it answered when its content carries no text of its own.
func mcpResultWords(bl mcpBlock) string {
	id := bl.ToolUseID
	if id == "" {
		id = bl.ID
	}
	tool := "The MCP tool "
	if id != "" {
		tool += id + " "
	}
	var s string
	if decodeJSONView(bl.Content, &s) == nil {
		if strings.TrimSpace(s) != "" {
			return "[" + tool + "answered: " + s + "]"
		}
		return "[" + tool + "answered.]"
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if decodeJSONView(bl.Content, &parts) == nil {
		texts := make([]string, 0, len(parts))
		for _, p := range parts {
			if p.Type == "text" && p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		if len(texts) > 0 {
			return "[" + tool + "answered: " + strings.Join(texts, "\n") + "]"
		}
	}
	return "[" + tool + "answered.]"
}
