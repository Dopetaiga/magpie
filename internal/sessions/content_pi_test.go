package sessions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A Step Code call keeps what was said in it (#8604, facron2004): the
// user's words and a tool's result for its input, its reply — a call of a
// tool, thinking, words — for its output, read from its session file by the
// entry id its Msg names. Before, the request detail said magpie read no
// session file of Step Code's.
func TestStepCodeCallContent(t *testing.T) {
	manageSetup(t)
	home, _ := os.UserHomeDir()
	stepcodeSetup(t, filepath.Join(home, ".stepcode", "agent"), false)

	var calls []Call
	for _, c := range Calls(time.Time{}) {
		if c.Agent == "stepcode" && c.Session == stepLead {
			calls = append(calls, c)
		}
	}
	if len(calls) != 3 {
		t.Fatalf("the lead's calls: %d, want 3", len(calls))
	}
	if !HasContent("stepcode") {
		t.Fatal("no content for Step Code")
	}
	for _, c := range calls {
		if c.File == "" || c.Msg == "" {
			t.Fatalf("a call with no place: %+v", c)
		}
	}

	// a call whose entry is gone — an id no line names — is no place, not
	// an empty read (content_agy_test.go, content_test.go's own)
	lost := calls[0]
	lost.Msg = "stepcode:00000000:" + lost.Time.Format(time.RFC3339Nano)
	if _, err := ContentOf(lost); err == nil {
		t.Fatal("a call of an id no line names read as found")
	}

	// the lead's three calls: its own whose reply calls a tool, its
	// subagent's (the subagent's file holds it, its user line the task),
	// and its own after the tool's result came back
	toolCall, subagent, after := false, false, false
	for _, c := range calls {
		content, err := ContentOf(c)
		if err != nil {
			t.Fatalf("%s: %v", c.Msg, err)
		}
		switch {
		case len(content.Output) == 1 && content.Output[0].Kind == "tool_use":
			toolCall = true
			if len(content.Input) != 1 || content.Input[0].Kind != "text" || content.Input[0].Text != "delegate this to a subagent" {
				t.Fatalf("the tool call's input: %+v", content.Input)
			}
			if p := content.Output[0]; p.Role != "assistant" || p.Name == "" || !strings.Contains(p.Text, "explore") {
				t.Fatalf("the tool call: %+v", p)
			}
		case len(content.Input) == 1 && content.Input[0].Kind == "text" && strings.HasPrefix(content.Input[0].Text, "child task:"):
			// the subagent's call, read for the lead's session: its own
			// user line is what it was given
			subagent = true
			if len(content.Output) != 1 || content.Output[0].Kind != "text" || content.Output[0].Text == "" {
				t.Fatalf("the subagent's reply: %+v", content)
			}
		case len(content.Input) == 1 && content.Input[0].Kind == "tool_result":
			// the reply that read the tool's result: the result in, words out
			after = true
			if len(content.Output) != 1 || content.Output[0].Kind != "text" || content.Output[0].Text == "" {
				t.Fatalf("after a tool's result: %+v", content)
			}
		default:
			t.Fatalf("%s: %+v", c.Msg, content)
		}
	}
	if !toolCall || !subagent || !after {
		t.Fatalf("the lead's replies: toolCall %t, subagent %t, after a result %t", toolCall, subagent, after)
	}
}
