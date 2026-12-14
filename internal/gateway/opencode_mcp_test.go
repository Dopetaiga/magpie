package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/provider"
)

// Another member used webReader. The client has no MCP server of its own (#9469).
const readerHistory = `{"model":"go/deepseek-v4.1-flash","max_tokens":64,"messages":[
 {"role":"user","content":"read"},
 {"role":"assistant","content":[{"type":"text","text":"before"},{"type":"mcp_tool_use","id":"mcptu_1","server_name":"web_reader","name":"webReader","input":{"url":"https://example.com"}},{"type":"mcp_tool_result","tool_use_id":"mcptu_1","content":[{"type":"text","text":"Example Domain"}]},{"type":"text","text":"after"}]},
 {"role":"user","content":"continue"}]}`

func TestOpenCodeGoMCPHistory(t *testing.T) {
	for _, tc := range []struct{ name, endpoint, path string }{
		{"turn", provider.OpenCodeGoAnthropic, "/v1/messages"},
		{"count", provider.OpenCodeGoAnthropic, "/v1/messages/count_tokens"},
		{"compact", provider.OpenCodeGoAnthropic, "/v1/messages"},
		{"native", "https://api.anthropic.com", "/v1/messages"},
		{"zen", "https://opencode.ai/inference/anthropic", "/v1/messages"},
		{"other", "https://opencode.ai.example.org/inference/go/anthropic", "/v1/messages"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			goTarget := tc.endpoint == provider.OpenCodeGoAnthropic
			chat := provider.OpenCodeGoChat
			if goTarget {
				chat = "https://example.org/v1"
			}
			if err := provider.Save(provider.Provider{ID: "go", Name: "Split", Chat: chat, Anthropic: tc.endpoint, Key: "test", Models: []string{"deepseek-v4.1-flash"}}); err != nil {
				t.Fatal(err)
			}
			if tc.name == "compact" {
				if err := provider.Save(provider.Provider{ID: "glm", Name: "GLM", Anthropic: "https://example.org", Key: "test", Models: []string{"glm-5.4"}}); err != nil {
					t.Fatal(err)
				}
				if err := provider.SaveGroup(provider.Group{Name: "Mixed", Routing: provider.Ordered,
					Members: []string{"glm/glm-5.4", "go/deepseek-v4.1-flash"},
					Rules:   []provider.Rule{{Use: "go/deepseek-v4.1-flash", Compact: true}}}); err != nil {
					t.Fatal(err)
				}
			}
			s := New()
			var got string
			s.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != tc.endpoint+tc.path {
					t.Errorf("sent to %s", r.URL)
				}
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				got = string(provider.OpenCodePlain(r.Header, b))
				code, reply := 200, `{"id":"msg","type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`
				if countsTokens(tc.path) {
					reply = `{"input_tokens":123}`
				}
				if goTarget && strings.Contains(got, "mcp_tool_") {
					code, reply = 400, `{"type":"error","error":{"type":"invalid_request_error","message":"content type mcp_tool_use requires a native Anthropic Messages target"}}`
				}
				return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(reply))}, nil
			})}
			body := readerHistory
			if tc.name == "compact" {
				body = strings.Replace(body, "go/deepseek-v4.1-flash", "group/mixed", 1)
				body = strings.Replace(body, "continue", "Your task is to create a detailed summary of the conversation so far, paying close attention to the user's explicit requests", 1)
			}
			if countsTokens(tc.path) {
				rec := httptest.NewRecorder()
				s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", tc.path, strings.NewReader(body)))
				if rec.Code != 200 || gjson.Get(rec.Body.String(), "input_tokens").Int() != 123 {
					t.Fatalf("count: %d %s", rec.Code, rec.Body)
				}
			} else if route := postFrom(t, s, "claude", tc.path, body); tc.name == "compact" && (route.Kind != KindCompact || route.Rule == nil || !route.Rule.Compact) {
				t.Fatalf("kind %s, rule %+v", route.Kind, route.Rule)
			}
			blocks := gjson.Get(got, "messages.1.content")
			if !goTarget {
				if blocks.Raw != gjson.Get(body, "messages.1.content").Raw {
					t.Fatalf("changed history: %s", got)
				}
				return
			}
			if blocks.Get("0.text").Str != "before" || blocks.Get("3.text").Str != "after" || blocks.Get("1.type").Str != "text" || blocks.Get("2.type").Str != "text" {
				t.Fatalf("blocks: %s", blocks)
			}
			for _, want := range []string{"web_reader", "webReader", "https://example.com", "Example Domain"} {
				if strings.Count(blocks.Raw, want) != 1 {
					t.Errorf("want %s once in %s", want, blocks)
				}
			}
		})
	}
}

func TestOpenCodeGoMCPRetryAtZen(t *testing.T) {
	defer provider.OpenCodeGzipForTests(true)()
	const model = "deepseek-v4.1-flash-free"
	s, asked, _ := zenKeyServer(t, []string{model}, func(string) (int, string) { return 200, "from zen" })
	p, err := provider.Find("go")
	if err != nil {
		t.Fatal(err)
	}
	body := strings.Replace(readerHistory, "go/deepseek-v4.1-flash", model, 1)
	res, err := s.forward(t.Context(), *p, provider.Anthropic, model, "/v1/messages", []byte(body), http.Header{})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	a := asked()
	if len(a) != 2 || strings.Contains(a[0].body, "mcp_tool_") || gjson.Get(a[1].body, "messages.1.content").Raw != gjson.Get(body, "messages.1.content").Raw {
		t.Fatalf("Go then Zen: %v", askedWhere(a))
	}
}

func TestOpenCodeGoMCPEscapedTypes(t *testing.T) {
	escaped := strings.ReplaceAll(readerHistory, "mcp_tool_", `mcp\u005ftool_`)
	got := describeMCPHistory([]byte(escaped))
	if string(got) != string(describeMCPHistory([]byte(readerHistory))) {
		t.Errorf("escaped call and result differ from their literal forms: %s", got)
	}
	const text = `{"messages":[{"role":"user","content":[{"type":"text", "text":"mcp\u005ftool_use and mcp\u005ftool_result"}]}]}`
	if got := describeMCPHistory([]byte(text)); string(got) != text {
		t.Errorf("ordinary text changed: %s", got)
	}
}

func TestOpenCodeGoMCPBlocks(t *testing.T) {
	const ordinary = `{"role":"assistant","content":[{"type":"text", "text":"mcp_tool_use"},{"type":"tool_use","id":"a","name":"local","input":{"type":"mcp_tool_result"}}]}, {"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"ok"}]}`
	plain := `{"messages":[` + ordinary + `]}`
	if got := describeMCPHistory([]byte(plain)); string(got) != plain {
		t.Fatalf("ordinary history changed: %s", got)
	}
	for _, tc := range []struct{ content, want string }{
		{`""`, ""}, {`[]`, "[]"}, {`"hello"`, "hello"}, {`[{"type":"text","text":"one"},{"value":2}]`, `[{"type":"text","text":"one"},{"value":2}]`},
	} {
		prefix := `{"messages":[` + ordinary + `,{"role":"user","content":[`
		body := prefix + `{"type":"mcp_tool_result","tool_use_id":"b","is_error":true,"content":` + tc.content + `}]}]}`
		b := []byte(body)
		got := describeMCPHistory(b)
		if string(b) != body || !strings.HasPrefix(string(got), prefix) || gjson.GetBytes(got, "messages.2.content.0.text").Str != "MCP error for b: "+tc.want {
			t.Fatalf("result %s: %s", tc.content, got)
		}
	}
}
