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
	checkSignedHistory(t, o, body, want)
}

func checkSignedHistory(t *testing.T, o Options, body, want string) {
	t.Helper()
	got, _ := MaskJSON([]byte(body), o)
	if string(got) != want {
		t.Errorf("sent %s\nwant %s", got, want)
	}
	if back := RestoreJSON(got); string(back) != body {
		t.Errorf("restored %s\nwant %s", back, body)
	}
}

// A word can cover just the start of the name. The part masked after
// the word belongs to that name, even though it starts inside a word.
func TestSignedUserNameAfterMaskedWord(t *testing.T) {
	o := Options{Personal: true, Kinds: map[string]bool{"home": true}, Words: []string{"/home/b"}}
	const request = `{"messages":[{"role":"user","content":"%s"},{"role":"assistant","content":[{"type":"thinking","thinking":"%s","signature":"Eqk1"}]}]}`
	const path = "/home/buildbot/src"
	want := tag("TERM", "/home/b") + standInOf("uildbot") + "/src"
	for _, rest := range []string{"", " rebuildbot uildbot_suffix"} {
		checkSigned(t, o, fmt.Sprintf(request, path, path+rest), fmt.Sprintf(request, want, want+rest))
	}
	// The same word overlaps a different, longer login.
	checkSigned(t, o, fmt.Sprintf(request, path, "/home/buildbot2/src"),
		fmt.Sprintf(request, want, tag("TERM", "/home/b")+"uildbot2/src"))
}

func TestSignedUserNameOnLoginLine(t *testing.T) {
	o := Options{Personal: true, Kinds: map[string]bool{"userhost": true}}
	body := func(plain, signed string) string {
		return `{"messages":[{"role":"user","content":` + jsonString(plain) +
			`},{"role":"assistant","content":[{"type":"thinking","thinking":` + jsonString(signed) + `,"signature":"Eqk1"}]}]}`
	}
	const login = "user = john_doe"
	masked := "user = " + standInOf("john_doe")
	checkSigned(t, o, body(login, login), body(masked, masked))
	const code = "x = john_doe\nuser = current_user\nuser = jane_doe"
	checkSigned(t, o, body(login+"\n"+`user: "current_user"`, login+"\n"+code),
		body(masked+"\n"+`user: "`+standInOf("current_user")+`"`, masked+"\n"+code))
}

// A custom secret rule may give a value the same kind and stand-in as a
// home folder. The next request only sees it as a known value.
func TestSignedUserNameKnownFromSecretRule(t *testing.T) {
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true},
		Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
	const value = "v7QkAb12"
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	const home = `{"messages":[{"role":"user","content":"/home/v7QkAb12/src"}]}`
	const body = `{"messages":[{"role":"user","content":"plain v7QkAb12"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix","signature":"Eqk1"}]}]}`
	f := standInOf(value)
	defer Forget()
	for _, history := range [][]string{{ref}, {home, ref}, {ref, home}} {
		Forget()
		for _, first := range history {
			checkSignedHistory(t, o, first, strings.ReplaceAll(first, value, f))
		}
		checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, f))
		mu.Lock()
		reindexKnown()
		mu.Unlock()
		checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, f))
	}

	// In a home folder the built-in rule wins a tie with the known
	// match. The value is still the secret that the rule masked.
	dir := strings.Replace(body, "plain "+value, "/home/"+value+"/src", 1)
	checkSignedHistory(t, o, dir, strings.ReplaceAll(dir, value, f))

	// A word can cut the known match too. Its origin belongs to the
	// whole value, before pastUsers took the suffix.
	clipped := o
	clipped.Words = []string{"plain v"}
	both := strings.ReplaceAll(body, "ref=", "plain ")
	checkSignedHistory(t, clipped, both, strings.ReplaceAll(both, "plain "+value, tag("TERM", "plain v")+standInOf(value[1:])))

	// After forgetting the rule's match, only the login is known.
	// Previewing the rule must not teach it again.
	Forget()
	checkSignedHistory(t, o, home, strings.ReplaceAll(home, value, f))
	Preview("ref="+value, o)
	checkSignedHistory(t, o, body, strings.Replace(body, value, f, 1))

	const login = `{"messages":[{"role":"user","content":"/home/developer/src"}]}`
	const use = `{"messages":[{"role":"user","content":"plain developer"},{"role":"assistant","content":[{"type":"thinking","thinking":"developer self.developer developer_dir","signature":"Eqk1"}]}]}`
	checkSignedHistory(t, o, login, strings.ReplaceAll(login, "developer", standInOf("developer")))
	checkSignedHistory(t, o, use, strings.Replace(use, "developer", standInOf("developer"), 2))
}

func TestSignedValuesIgnoreEmptyMatch(t *testing.T) {
	seen := make(signedValues)
	seen.add("", "empty", false, "")
	seen.add("w", "login", true, "")
	seen.add("demo", "value", false, "")
	if got := replacerOf(seen)("well w demo"); got != "well login value" {
		t.Fatalf("empty match changed replacements: %q", got)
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
