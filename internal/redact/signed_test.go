package redact

import (
	"fmt"
	"strings"
	"testing"
)

// Check the bytes going to the vendor before putting anything back. Even
// a word with its first letter masked would survive a round trip (#9912).
func checkSigned(t *testing.T, o Options, body, want string) {
	t.Helper()
	Forget()
	defer Forget()
	got, _ := MaskJSON([]byte(body), o)
	if string(got) != want {
		t.Errorf("sent %s\nwant %s", got, want)
	}
	if back := RestoreJSON(got); string(back) != body {
		t.Errorf("restored %s\nwant %s", back, body)
	}
}

func TestSignedUserName(t *testing.T) {
	o := Options{Personal: true, Kinds: map[string]bool{"home": true}}
	const home = `c:\users\w\.codex`
	const words = "read AGENTS.md as well."
	f := standInOf("w")
	for _, protocol := range []struct{ name, body string }{
		{"anthropic", `{"messages":[{"role":"user","content":%s},{"role":"assistant","content":[{"type":"thinking","thinking":%s,"signature":"wEqk1"}]},{"role":"user","content":"read AGENTS.md as well."}]}`},
		{"gemini", `{"contents":[{"role":"user","parts":[{"text":%s}]},{"role":"model","parts":[{"text":%s,"thought":true,"thoughtSignature":"wCs4B"}]},{"role":"user","parts":[{"text":"read AGENTS.md as well."}]}]}`},
	} {
		t.Run(protocol.name, func(t *testing.T) {
			body := func(dir, text string) string {
				return fmt.Sprintf(protocol.body, jsonString(dir), jsonString(text))
			}
			for _, c := range [][2]string{
				{words, words},
				{"w w@host /opt/w/src well w_dir self.w w.go wörter", f + " " + f + "@host /opt/" + f + "/src well w_dir self.w w.go wörter"},
				{`C:\Users\w (home) /home/w (owner) /Users/w/src`, `C:\Users\` + f + ` (home) /home/` + f + ` (owner) /Users/` + f + `/src`},
				{`C:\Users\w Smith\src C:\Users\will\src /home/w+alt/src`, `C:\Users\w Smith\src C:\Users\will\src /home/w+alt/src`},
			} {
				checkSigned(t, o, body(home, c[0]), body(`c:\users\`+f+`\.codex`, c[1]))
			}
			off := Options{Personal: true, Kinds: map[string]bool{"home": false}}
			checkSigned(t, off, body(home, "w "+words), body(home, "w "+words))
			checkSigned(t, o, body("no name", home), body("no name", home))
			checkSigned(t, o, body("/home/developer/src", "self.developer developer_dir developer@host"),
				body("/home/"+standInOf("developer")+"/src", "self.developer developer_dir "+standInOf("developer")+"@host"))
		})
	}
}

func TestSignedUserNameAndSecret(t *testing.T) {
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}}
	const home = `{"type":"text","text":"/home/buildbot/src"}`
	const tool = `{"type":"tool_use","id":"tool_1","name":"login","input":{"api_key":"buildbot"}}`
	const request = `{"messages":[{"role":"assistant","content":[%s,%s,{"type":"thinking","thinking":"x%sY","signature":"Eqk1"}]}]}`
	key := tag("SECRET", "buildbot")
	dir := strings.Replace(home, "buildbot", standInOf("buildbot"), 1)
	call := strings.Replace(tool, "buildbot", key, 1)
	checkSigned(t, o, fmt.Sprintf(request, home, tool, "buildbot"), fmt.Sprintf(request, dir, call, key))
	checkSigned(t, o, fmt.Sprintf(request, tool, home, "buildbot"), fmt.Sprintf(request, call, dir, key))

	// A user can name a secret rule USERNAME too.
	custom := Options{Secrets: true, Rules: []Rule{{Kind: "username", Regex: `ref=(v7Qk)`}}}
	const ref = `{"messages":[{"role":"user","content":"ref=v7Qk"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7Qk_suffix","signature":"Eqk1"}]}]}`
	checkSigned(t, custom, ref, strings.ReplaceAll(ref, "v7Qk", standInOf("v7Qk")))
}

func TestSignedUserNameOverlaps(t *testing.T) {
	// A shorter word can start with the name or inside it. It still
	// counts where the name is part of another word.
	const request = `{"messages":[{"role":"user","content":"/home/buildbot/src %s"},{"role":"assistant","content":[{"type":"thinking","thinking":"%s","signature":"Eqk1"}]}]}`
	for _, word := range []string{"build", "ildb"} {
		o := Options{Personal: true, Kinds: map[string]bool{"home": true}, Words: []string{word}}
		name, p := standInOf("buildbot"), tag("TERM", word)
		gotWord := strings.Replace("xbuildbotY", word, p, 1)
		want := fmt.Sprintf(strings.Replace(request, "buildbot", name, 1), p, name+" "+gotWord)
		checkSigned(t, o, fmt.Sprintf(request, word, "buildbot xbuildbotY"), want)
	}
	// A word inside the generated placeholder is not another match.
	o := Options{Personal: true, Kinds: map[string]bool{"home": true}, Words: []string{"TERM", "project"}}
	want := strings.Replace(request, "buildbot", standInOf("buildbot"), 1)
	checkSigned(t, o, fmt.Sprintf(request, "TERM project", "project"),
		fmt.Sprintf(want, tag("TERM", "TERM")+" "+tag("TERM", "project"), tag("TERM", "project")))
}

func BenchmarkMaskSignedUserName(b *testing.B) {
	Forget()
	defer Forget()
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "anthropic"}
	body := []byte(strings.ReplaceAll(string(claudeSession(61, 4)), "I should grep for the webhook handler",
		strings.Repeat("I should read AGENTS.md as well, then check /home/w/src and the webhook handler. ", 50)))
	body = []byte(strings.ReplaceAll(string(body), "/home/mrwl/", "/home/w/"))
	MaskJSON(body, o)
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		MaskJSON(body, o)
	}
}
