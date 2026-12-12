package gateway

import (
	"strings"
	"testing"

	"github.com/tidwall/gjson"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

const (
	responsesWAV = `{"type":"input_audio","audio_url":"data:audio/wav;base64,` + wavData + `"}`
	responsesMP3 = `{"type":"input_audio","input_audio":{"data":"SUQzBAAAAAAA","format":"mp3"}}`
)

// Both recordings used to disappear from a successful Responses turn
// on its way to Gemini (#9897).
func TestResponsesAudioReachesGemini(t *testing.T) {
	fresh(t)
	noVision(t)
	gem, up := videoUp(t)
	saveVideoProvider(t, provider.Provider{ID: "gem", Name: "Gem", Gemini: up.URL + "/v1beta", Key: "k", Models: []string{"v", "t", "u"}}, up.URL+"/v1beta")
	body := `{"model":"gem/v","input":[{"type":"message","role":"user","content":[
		{"type":"input_text","text":"Compare"},` + responsesWAV + `,
		{"type":"input_audio","audio_url":"` + up.URL + `/ignored.wav","input_audio":{"data":"AAAA"}},
		{"type":"input_image","image_url":"data:image/png;base64,iVBORw0KGgo="},` + responsesMP3 + `,
		{"type":"input_file","filename":"notes.pdf","file_data":"data:application/pdf;base64,` + pdfB64 + `"},
		{"type":"input_text","text":"in order"}]}]}`
	const want = `[{"role":"user","parts":[
		{"text":"Compare"},{"inlineData":{"mimeType":"audio/wav","data":"` + wavData + `"}},
		{"inlineData":{"mimeType":"image/png","data":"iVBORw0KGgo="}},
		{"inlineData":{"mimeType":"audio/mp3","data":"SUQzBAAAAAAA"}},
		{"inlineData":{"mimeType":"application/pdf","data":"` + pdfB64 + `"}},{"text":"in order"}]}]`
	rec := serveVideo(New(), "/v1/responses", body)
	bodies, _ := gem.sent()
	if rec.Code != 200 || len(bodies) != 1 {
		t.Fatalf("%d %s; upstream %v", rec.Code, rec.Body, bodies)
	}
	sameJSON(t, []byte(gjson.Get(bodies[0], "contents").Raw), want)

	r, err := parseResponses([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	vertex, err := buildVertex(r, "gemini-2.5-flash")
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, []byte(gjson.GetBytes(vertex, "contents").Raw), want)
}

// Check the encoders on the same role-only message. A native Responses
// relay to Codex does not exercise the translated Responses builder.
func TestResponsesAudioEncoders(t *testing.T) {
	astraBackend(t)
	codex, err := provider.Find("codex")
	if err != nil {
		t.Fatal(err)
	}
	_, up := videoUp(t)
	anth := provider.Provider{ID: "anth", Name: "Anth", Anthropic: up.URL, Key: "k", Models: []string{"a", "t"}}
	if err := provider.Save(anth); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive("anth", up.URL, []catalog.Model{
		{ID: "a", InputModalities: []string{"text", "audio"}, OutputModalities: []string{"text"}},
		{ID: "t", InputModalities: []string{"text"}, OutputModalities: []string{"text"}},
	}); err != nil {
		t.Fatal(err)
	}
	plugin := provider.PluginForTest("anth", "agy-cli")
	const body = `{"model":"m","input":[{"role":"user","content":[
		{"type":"input_text","text":"Listen"},` + responsesWAV + `,` + responsesMP3 + `]}]}`
	r, err := parseResponses([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	sent := func(p provider.Provider, proto provider.Protocol, model string) string {
		t.Helper()
		b, err := buildFor(p, proto, r, model)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	messages := sent(plugin, provider.Anthropic, "a")
	blocks := gjson.Get(messages, "messages.0.content").Array()
	if len(blocks) != 3 || blocks[0].Get("text").Str != "Listen" ||
		blocks[1].Get("type").Str != "audio" || blocks[2].Get("type").Str != "audio" {
		t.Errorf("plugin Messages: %s", messages)
	} else {
		sameJSON(t, []byte(blocks[1].Get("source").Raw), `{"type":"base64","media_type":"audio/wav","data":"`+wavData+`"}`)
		sameJSON(t, []byte(blocks[2].Get("source").Raw), `{"type":"base64","media_type":"audio/mp3","data":"SUQzBAAAAAAA"}`)
	}
	responses := sent(*codex, provider.Responses, "gpt-6.3-astra")
	sameJSON(t, []byte(gjson.Get(responses, "input.0.content").Raw), `[
		{"type":"input_text","text":"Listen"},`+responsesWAV+`,
		{"type":"input_audio","audio_url":"data:audio/mp3;base64,SUQzBAAAAAAA"}]`)
	for name, b := range map[string]string{
		"chat":                 sent(anth, provider.Chat, "a"),
		"messages":             sent(anth, provider.Anthropic, "a"),
		"plugin without audio": sent(plugin, provider.Anthropic, "t"),
		"responses":            sent(*codex, provider.Responses, "gpt-5.5"),
	} {
		if !strings.Contains(b, "Listen") || strings.Count(b, "[attachment audio/wav]") != 1 ||
			strings.Count(b, "[attachment audio/mp3]") != 1 || strings.Contains(b, wavData) || strings.Contains(b, "SUQzBAAAAAAA") {
			t.Errorf("%s: want only the attachment text for each recording, got %s", name, b)
		}
	}
}

func TestResponsesAudioSources(t *testing.T) {
	for _, tc := range []struct{ fields, mime, data string }{
		{`"audio_url":"data:audio/ogg;base64,T2dnUw==","input_audio":{"data":"AAAA"}`, "audio/ogg", "T2dnUw=="},
		{`"audio_url":"data:audio/wav;base64,opaque!"`, "audio/wav", "opaque!"},
		{`"audio_url":"data:audio/pcm;rate=24000;base64,AAAA"`, "audio/pcm;rate=24000", "AAAA"},
		{`"audio_url":null,"file_id":null,"input_audio":{"data":"UklGRg=="}`, "audio/wav", "UklGRg=="},
		{`"input_audio":{"data":"data:audio/flac;base64,ZkxhQw==","format":"wav"}`, "audio/flac", "ZkxhQw=="},
		{`"input_audio":{"data":"-_8","format":"MPEG"}`, "audio/mp3", "+/8="},
		{`"input_audio":{"data":"//uQZA==","format":"mp3"}`, "audio/mp3", "//uQZA=="},
		{`"input_audio":{"data":"//localhost/clip"}`, "audio/wav", "//localhost/clip"},
		{`"input_audio":{"data":"opaque!","format":"audio/aac"}`, "audio/aac", "opaque!"},
		{`"audio_url":"","input_audio":{"data":"AAAA"}`, "", ""},
		{`"audio_url":{},"input_audio":{"data":"AAAA"}`, "", ""},
		{`"audio_url":"https://example.invalid/a.wav","input_audio":{"data":"AAAA"}`, "", ""},
		{`"audio_url":"AAAA"`, "", ""},
		{`"audio_url":"data:audio/wav;base64,"`, "", ""},
		{`"audio_url":"data:audio/wav;base64,=="`, "", ""},
		{`"audio_url":"data:audio/wav;base64, =\r\n= ","input_audio":{"data":"AAAA"}`, "", ""},
		{`"audio_url":"data:audio/wav;base64,data:audio/wav;base64,AAAA"`, "", ""},
		{`"audio_url":"data:audio/wav,AAAA"`, "", ""},
		{`"audio_url":"data:audio/;base64,AAAA"`, "", ""},
		{`"audio_url":"data:audio/*;base64,AAAA"`, "", ""},
		{`"audio_url":"data:image/png;base64,AAAA"`, "", ""},
		{`"file_id":"file-1"`, "", ""},
		{`"file_id":"file-1","input_audio":{"data":"AAAA"}`, "", ""},
		{`"file_id":"","input_audio":{"data":"AAAA"}`, "", ""},
		{`"input_audio":{"data":"https://example.invalid/a.wav"}`, "", ""},
		{`"input_audio":{"data":"//example.invalid/a.wav"}`, "", ""},
		{`"input_audio":{"data":"//localhost/audio;v=1"}`, "", ""},
		{`"input_audio":{"data":"//localhost/audio=v1"}`, "", ""},
		{`"input_audio":{"data":"data:text/plain;base64,AAAA","format":"wav"}`, "", ""},
		{`"input_audio":{"data":"AAAA","format":"image/png"}`, "", ""},
		{`"input_audio":{"data":"AAAA","format":42}`, "", ""},
		{`"input_audio":{"data":123}`, "", ""},
		{`"input_audio":{"data":""}`, "", ""},
		{`"input_audio":{"data":"="}`, "", ""},
		{`"input_audio":{"data":"===="}`, "", ""},
		{`"input_audio":{"data":"\t= \n=\u00a0="}`, "", ""},
		{`"input_audio":[]`, "", ""},
	} {
		part := `{"type":"input_audio",` + tc.fields + `}`
		raw := []byte(`{"input":[{"role":"user","content":[` + part + `]}]}`)
		wantTurn := 0
		if tc.data != "" {
			wantTurn = 1
		}
		if got := readFacts(provider.Responses, raw).turn; got != wantTurn {
			t.Errorf("%s: audio alone counts as %d turns, want %d", tc.fields, got, wantTurn)
		}
		r, err := parseResponses([]byte(`{"input":[{"role":"user","content":[
			{"type":"input_text","text":"before"},` + part + `,{"type":"input_text","text":"after"}]}]}`))
		if err != nil || len(r.Messages) != 1 {
			t.Fatalf("%s: %+v (%v)", tc.fields, r, err)
		}
		got := r.Messages[0].Parts
		if len(got) != 2+wantTurn || got[0].Text != "before" || got[len(got)-1].Text != "after" ||
			tc.data != "" && (got[1].Kind != File || got[1].MediaType != tc.mime || got[1].Data != tc.data || got[1].URL != "") {
			t.Errorf("%s: got %+v, want %q %q between the words", tc.fields, got, tc.mime, tc.data)
		}
	}
}

// A file_id is still a reference on an input_file beside a recording.
func TestResponsesAudioKeepsFileReferences(t *testing.T) {
	r, err := parseResponses([]byte(`{"input":[{"role":"user","content":[
		{"type":"input_file","file_id":"file-1","filename":"one.pdf"},` + responsesWAV + `,
		{"type":"input_file","file":{"file_id":"file-2","filename":"two.pdf"}}]}]}`))
	if err != nil || len(r.Messages) != 1 {
		t.Fatalf("%+v (%v)", r, err)
	}
	p := r.Messages[0].Parts
	if len(p) != 3 || p[0].URL != "file-1" || p[1].Data != wavData || p[2].URL != "file-2" {
		t.Fatalf("file references around the recording: %+v", p)
	}
}

func TestResponsesAudioOnlyFromUserMessages(t *testing.T) {
	const content = `[{"type":"input_text","text":"keep"},` + responsesWAV + `,` + responsesMP3 + `]`
	for _, item := range []string{
		`"role":"assistant"`, `"role":"developer"`, `"role":"system"`, `"role":"tool"`,
		`"type":"message"`, `"type":"agent_message","role":"user"`,
	} {
		r, err := readResponsesFor([]byte(`{"input":[{`+item+`,"content":`+content+`}]}`), false, true)
		if err != nil || len(r.Messages) != 1 || len(r.Messages[0].Parts) != 1 || r.Messages[0].Parts[0].Text != "keep" {
			t.Errorf("%s: %+v (%v)", item, r, err)
		}
		alone := []byte(`{"input":[{` + item + `,"content":[` + responsesWAV + `]}]}`)
		if got := readFacts(provider.Responses, alone).turn; got != 0 {
			t.Errorf("%s: audio alone started %d user turns", item, got)
		}
	}
	// toolOutput already reads nested Chat audio, but not audio_url.
	r, err := parseResponses([]byte(`{"input":[
		{"type":"function_call","call_id":"call_1","name":"record","arguments":"{}"},
		{"type":"function_call_output","call_id":"call_1","output":` + content + `}]}`))
	if err != nil || len(r.Messages) != 2 || len(r.Messages[1].Parts) != 1 {
		t.Fatalf("%+v (%v)", r, err)
	}
	p := r.Messages[1].Parts[0]
	if p.Kind != ToolResult || p.CallID != "call_1" || p.Text != "keep\n[attachment audio/mp3]" ||
		len(p.Audio) != 1 || p.Audio[0].Data != "SUQzBAAAAAAA" {
		t.Fatalf("tool result: %+v", p)
	}
}
