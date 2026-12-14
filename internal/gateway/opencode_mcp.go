package gateway

import (
	"encoding/json"
	"fmt"

	"github.com/tidwall/gjson"
)

// OpenCode Go refuses a whole history for one MCP connector block, even
// when it was another group member that called the tool (#9469). Tell Go
// what happened in place, keeping the original bytes for other attempts.
func describeMCPHistory(body []byte) []byte {
	// A JSON escape can hide any letter or underscore in the block type.
	if !bodyHas(body, "mcp_tool_") && !bodyHas(body, `\u`) {
		return body
	}
	messages := topView(body, "messages")
	if !messages.IsArray() {
		return body
	}
	var out []byte
	start := 0
	messages.ForEach(func(_, m gjson.Result) bool {
		content := m.Get("content")
		if !content.IsArray() {
			return true
		}
		content.ForEach(func(_, b gjson.Result) bool {
			var text string
			switch b.Get("type").Str {
			case "mcp_tool_use":
				text = fmt.Sprintf("MCP call %s to %s/%s with input %s", b.Get("id").Str, b.Get("server_name").Str, b.Get("name").Str, b.Get("input").Raw)
			case "mcp_tool_result":
				status := "result"
				if b.Get("is_error").Bool() {
					status = "error"
				}
				text = fmt.Sprintf("MCP %s for %s: %s", status, b.Get("tool_use_id").Str, b.Get("content").String())
			default:
				return true
			}
			if !at(body, b) {
				return true
			}
			if out == nil {
				out = make([]byte, 0, len(body))
			}
			out = append(out, body[start:b.Index]...)
			block, _ := json.Marshal(aBlock{Type: "text", Text: text})
			out = append(out, block...)
			start = b.Index + len(b.Raw)
			return true
		})
		return true
	})
	if out == nil {
		return body
	}
	return append(out, body[start:]...)
}
