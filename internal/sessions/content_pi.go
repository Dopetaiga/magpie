package sessions

// What was said in a call of a Pi-shaped session file — Step Code's, a
// fork of Pi (facron2004, #8604): the message lines from the reply of the
// call before it are what the call was given (the user's words, a tool's
// result), and its reply line what it said. The line readers carry no byte
// offsets (Call.From, To), so piContent finds the reply by the entry id the
// call's Msg names ("agent:id:time", piCall), as agyContent finds a step.

import (
	"bytes"
	"encoding/json"
	"strings"
)

// piMsgLine is the mark a message line of a Pi-shaped file carries; a
// session's other lines (the header, a model change) say nothing to a call.
var piMsgLine = []byte(`"type":"message"`)

// piContent reads what was said in a call of a Pi-shaped file. add is told
// each part, the input's first, and says whether to read on.
func piContent(c Call, add func(input bool, p Part) bool) error {
	_, id, at, ok := piMsgOf(c.Msg)
	if !ok || c.File == "" {
		return errNoPlace
	}
	// what has gathered since the last reply line: the next reply's input
	var pending []Part
	found := false
	_, err := scanAt(c.File, 0, nil, func(b []byte, start, end int64) bool {
		if !bytes.Contains(b, piMsgLine) {
			return true
		}
		var o struct {
			ID        string `json:"id"`
			Timestamp string `json:"timestamp"`
			Message   struct {
				Role    string          `json:"role"`
				Model   string          `json:"model"`
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(b, &o) != nil {
			return true
		}
		switch {
		case o.ID == id && (at == "" || o.Timestamp == at):
			// the call's own line: what came since the last reply is what
			// it was given. A toolResult line is a call too (a tool that
			// did model work of its own, piCall): the result is its input,
			// and it says nothing of its own.
			// the call is here before it is read: what fills the content
			// first stands, as it does for the other agents' readers
			found = true
			if o.Message.Role != "assistant" {
				for _, p := range pending {
					if !add(true, p) {
						return false
					}
				}
				if !add(true, Part{Role: "tool", Kind: "tool_result", Text: resultText(o.Message.Content)}) {
					return false
				}
				return false
			}
			for _, p := range pending {
				if !add(true, p) {
					return false
				}
			}
			pending = nil
			for _, p := range piReplyParts(o.Message.Content, o.Message.Model) {
				if !add(false, p) {
					return false
				}
			}
			return false
		case o.Message.Role == "assistant":
			// an earlier call's reply: what went before it is not ours
			pending = nil
		case o.Message.Role == "user":
			pending = append(pending, claudeParts(o.Message.Content, "user")...)
		default: // a toolResult
			pending = append(pending, Part{Role: "tool", Kind: "tool_result", Text: resultText(o.Message.Content)})
		}
		return true
	})
	if err != nil {
		return err
	}
	if !found {
		return errNoPlace
	}
	return nil
}

// piMsgOf is a call's Msg ("agent:id:time", piCall) as its id and time: the
// id is eight hex digits and names no colon; the time's own come after.
func piMsgOf(msg string) (agent, id, at string, ok bool) {
	agent, rest, ok := strings.Cut(msg, ":")
	if !ok {
		return "", "", "", false
	}
	id, at, ok = strings.Cut(rest, ":")
	return agent, id, at, ok && id != ""
}

// piReplyParts is an assistant message's content as parts: words, thinking,
// a call of a tool (Pi's ai package writes it "toolCall", pi.go). A message
// whose content is words alone comes as a string.
func piReplyParts(raw json.RawMessage, model string) []Part {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		p := textPart("assistant", text)
		p.Model = model
		return []Part{p}
	}
	var blocks []struct {
		ccBlock
		Arguments json.RawMessage `json:"arguments"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	var parts []Part
	for _, b := range blocks {
		switch b.Type {
		case "text":
			p := textPart("assistant", b.Text)
			p.Model = model
			parts = append(parts, p)
		case "thinking":
			parts = append(parts, Part{Role: "assistant", Kind: "thinking", Text: b.Thinking, Model: model})
		case "toolCall":
			parts = append(parts, Part{Role: "assistant", Kind: "tool_use", Name: b.Name, Text: pretty(b.Arguments), Model: model})
		}
	}
	return parts
}
