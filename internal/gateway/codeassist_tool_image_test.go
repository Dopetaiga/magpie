package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/yetone/magpie/internal/provider"
)

// A tool's picture leaves the turn its response is in, on Vertex AI and
// the Gemini API alike: a turn mixing a functionResponse with inlineData
// is turned away ("Requests ending with a model turn are not supported",
// #9551), and the picture goes in the user turn after the responses, as
// the one a client sent after the tool ran is answered 200 with the
// images still in the history. Before, only Vertex's requests were
// split: a custom Gemini relay's (/v1beta) had the images beside the
// response.
func TestGeminiRelayToolImageLeavesTheResponseTurn(t *testing.T) {
	fresh(t)
	var raw []byte
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1}}`+"\n\n")
	}))
	t.Cleanup(up.Close)
	p := provider.Provider{ID: "relay", Name: "Relay", Key: "k", Models: []string{"gemini-4-neon"}, Gemini: up.URL + "/v1beta"}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	s := New()
	const img = "data:image/png;base64,iVBORw0KGgo="
	ask := `{"model":"relay/gemini-4-neon","input":[` +
		`{"role":"user","content":"look"},` +
		`{"type":"function_call","call_id":"c1","name":"shot","arguments":"{}"},` +
		`{"type":"custom_tool_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"` + img + `"}]}]}`
	if code, body := postJSON(t, s, "/v1/responses", ask); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Contents []struct {
			Role  string           `json:"role"`
			Parts []map[string]any `json:"parts"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	responses, images := 0, 0
	for i, c := range got.Contents {
		hasRes, hasImg := false, false
		for _, part := range c.Parts {
			if part["functionResponse"] != nil {
				hasRes = true
			}
			if part["inlineData"] != nil {
				hasImg = true
			}
		}
		if hasRes {
			responses++
			if hasImg {
				t.Fatalf("contents[%d] (%s) mixes a functionResponse with inlineData:\n%s", i, c.Role, raw)
			}
		}
		if hasImg {
			images++
			if hasRes {
				t.Fatalf("contents[%d] (%s) mixes inlineData with a functionResponse:\n%s", i, c.Role, raw)
			}
			if responses == 0 {
				t.Fatalf("contents[%d] carries the image before any functionResponse:\n%s", i, raw)
			}
		}
	}
	if responses != 1 || images != 1 {
		t.Fatalf("%d functionResponses and %d images reached the relay:\n%s", responses, images, raw)
	}
}
