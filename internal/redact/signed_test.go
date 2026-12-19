package redact

import (
	"fmt"
	"os"
	"path/filepath"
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
	const quoted = `user: "user_id"`
	for _, line := range []string{"user: user_id", "user=user_id", "user = user_id"} {
		checkSigned(t, o, body(quoted, line+"\nowner user_id"),
			body(`user: "`+standInOf("user_id")+`"`, line+"\nowner "+standInOf("user_id")))
	}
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

	// The suffix itself can be the known secret, too.
	clipped.Words = []string{"/home/b"}
	dir = strings.Replace(body, "plain "+value, "/home/b"+value+"/src", 1)
	checkSignedHistory(t, clipped, dir, strings.ReplaceAll(strings.Replace(dir, "/home/b", tag("TERM", "/home/b"), 1), value, f))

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

// A user rule can call a secret USERNAME even with personal data off.
// On the next turn only the known match in plain text supplies its value.
func TestSignedKnownRuleWithoutPersonal(t *testing.T) {
	const value = "v7QkAb12"
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	for _, c := range []struct{ name, body string }{
		{"anthropic", `{"messages":[{"role":"user","content":"plain v7QkAb12"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix","signature":"v7QkAb12"}]}]}`},
		{"gemini", `{"contents":[{"role":"user","parts":[{"text":"plain v7QkAb12"}]},{"role":"model","parts":[{"text":"ref=v7QkAb12_suffix","thought":true,"thoughtSignature":"v7QkAb12"}]}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Secrets: true, Route: c.name, Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
			f := standInOf(value)
			checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, value, f))
			want := strings.Replace(c.body, value, f, 2) // leave the signature untouched
			check := func(action, expected string) {
				t.Helper()
				var hits []Hit
				opts := o
				if action != "" {
					opts.Actions = map[string]string{"USERNAME": action}
				}
				opts.Seen = func(h Hit) { hits = append(hits, h) }
				checkSignedHistory(t, opts, c.body, expected)
				if len(hits) != 1 || hits[0].Kind != "USERNAME" || hits[0].By != ByKnown || hits[0].Action != action {
					t.Fatalf("known rule hits: %+v", hits)
				}
			}
			check("", want)
			check("", want)
			restartRedact(t, dir)
			check("", want)
			check(Warn, c.body)
			check(Block, want)
			off := o
			off.Secrets = false
			checkSignedHistory(t, off, c.body, c.body)
			allowed := o
			allowed.Route = "new"
			allowed.Allow = []string{value}
			checkSignedHistory(t, allowed, c.body, c.body)
			check("", want)
		})
	}
}

// After a restart only the plain turn comes back. When personal data
// is turned on later, the home rule wins over the known secret.
func TestSignedKnownRuleAfterRestart(t *testing.T) {
	const value = "bv7QkAb12"
	const ref = `{"messages":[{"role":"user","content":"ref=bv7QkAb12"}]}`
	const plain = `{"messages":[{"role":"user","content":"plain bv7QkAb12"}]}`
	const request = `{"messages":[{"role":"user","content":"/home/%s/%s"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=%s_suffix","signature":"Eqk1"}]}]}`
	for _, mode := range []string{"mask", Block, Warn, "allow", "clipped"} {
		t.Run(mode, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Secrets: true, Route: "demo", Shape: true, Rules: []Rule{{Kind: "username", Regex: `ref=(bv7QkAb12)`}}}
			f := standInOf(value)
			checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, value, f))
			want := strings.ReplaceAll(plain, value, f)
			switch mode {
			case Block, Warn:
				o.Actions = map[string]string{"USERNAME": mode}
			case "allow":
				o.Allow = []string{value}
			}
			if mode == Warn || mode == "allow" {
				want = plain
			}
			checkSignedHistory(t, o, plain, want)
			restartRedact(t, dir)
			name := value
			if mode == "clipped" {
				// Leave enough bytes for the suffix to be known in its own right.
				o.Words = []string{"plain b"}
				name = value[1:]
				want = strings.Replace(plain, "plain "+value, tag("TERM", "plain b")+standInOf(name), 1)
			}
			checkSignedHistory(t, o, plain, want)

			o.Actions, o.Allow, o.Words = nil, nil, nil
			o.Personal, o.Kinds = true, map[string]bool{"home": true}
			signed := name
			if mode == "mask" || mode == Block {
				signed = f
			}
			for _, leaf := range []string{"src", "docs"} {
				checkSignedHistory(t, o, fmt.Sprintf(request, name, leaf, name),
					fmt.Sprintf(request, standInOf(name), leaf, signed))
			}
		})
	}
}

func TestSignedUserNameInPrompt(t *testing.T) {
	o := Options{Personal: true, Kinds: map[string]bool{"userhost": true}}
	const request = `{"messages":[{"role":"user","content":"%s"},{"role":"assistant","content":[{"type":"thinking","thinking":"%s","signature":"Eqk1"}]}]}`
	for _, label := range []string{"PS1 = ", "Shell prompt = "} {
		prompt := label + "alice@box17:~$"
		masked := label + standInOf("alice") + "@" + tag("HOSTNAME", "box17") + ":~$"
		checkSigned(t, o, fmt.Sprintf(request, prompt, prompt), fmt.Sprintf(request, masked, masked))
		for _, code := range []string{"x = alice", "alice@4.0.0:", label + "alice@4.0.0:~$"} {
			checkSigned(t, o, fmt.Sprintf(request, prompt, code), fmt.Sprintf(request, masked, code))
		}
	}
}

func TestSignedUserNameWithSecretsOff(t *testing.T) {
	Forget()
	defer Forget()
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true},
		Rules: []Rule{{Kind: "username", Regex: `ref=(developer)`}}}
	const ref = `{"messages":[{"role":"user","content":"ref=developer"}]}`
	f := standInOf("developer")
	checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, "developer", f))
	o.Secrets = false
	// The rule alone follows Secrets. Once a home rule also knows the
	// value, the login follows its own switch.
	for i, plain := range []string{"plain developer", "/home/developer/src", "next developer"} {
		body := `{"messages":[{"role":"user","content":"` + plain + `"},{"role":"assistant","content":[{"type":"thinking","thinking":"developer self.developer developer_dir","signature":"Eqk1"}]}]}`
		if i == 0 {
			checkSignedHistory(t, o, body, body)
			continue
		}
		checkSignedHistory(t, o, body, strings.Replace(body, "developer", f, 2))
	}
}

func signedMemoDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	mu.Lock()
	oldKey, oldPath := keyOf, keyPath
	mu.Unlock()
	t.Cleanup(func() {
		FlushSent()
		SetSentPath("")
		Forget()
		mu.Lock()
		keyOf, keyPath = oldKey, oldPath
		mu.Unlock()
	})
	restartRedact(t, dir)
	return dir
}

// The known matcher can have passed over a login (or just its suffix)
// or remembered it before a custom rule masked it as a secret.
func TestSignedUserNameMissingOrigin(t *testing.T) {
	const value = "v7QkAb12"
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	const home = `{"messages":[{"role":"user","content":"/home/v7QkAb12/src"}]}`
	const plain = `{"messages":[{"role":"user","content":"plain v7QkAb12"}]}`
	const request = `{"messages":[{"role":"user","content":"%s"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=%s_suffix","signature":"Eqk1"}]}]}`
	for _, text := range []string{"/home/bv7QkAb12/src", "user = v7QkAb12", "/home/v7QkAb12 (owner)", "plain v7QkAb12"} {
		for _, secret := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/secret=%t", text, secret), func(t *testing.T) {
				dir := signedMemoDir(t)
				o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true, "userhost": true}, Route: "demo-anthropic",
					Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
				f := standInOf(value)
				if !secret || text == "plain "+value {
					checkSignedHistory(t, o, home, strings.ReplaceAll(home, value, f))
				}
				if text == "plain "+value {
					checkSignedHistory(t, o, plain, strings.ReplaceAll(plain, value, f))
				}
				signed := value
				if secret {
					checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, value, f))
					signed = f
				}
				masked := strings.Replace(text, value, f, 1)
				if strings.HasPrefix(text, "/home/b") {
					o.Words = []string{"/home/b"}
					masked = strings.Replace(masked, "/home/b", tag("TERM", "/home/b"), 1)
				}
				body := fmt.Sprintf(request, text, value)
				want := fmt.Sprintf(request, masked, signed)
				checkSignedHistory(t, o, body, want)
				restartRedact(t, dir)
				checkSignedHistory(t, o, body, want)
				if custom, _ := o.knownName(value, 0, value, nil); custom != secret {
					t.Error("replay lost the origin of the complete value")
				}
				if secret && strings.HasPrefix(text, "/home/b") {
					next := fmt.Sprintf(request, "next "+value, value)
					checkSignedHistory(t, o, next, strings.ReplaceAll(next, value, f))
				}
			})
		}
	}
}

func TestSignedUserNameClippedRule(t *testing.T) {
	Forget()
	defer Forget()
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Words: []string{"ref=b"},
		Rules: []Rule{{Kind: "username", Regex: `ref=(bdeveloper)`}}}
	const ref = `{"messages":[{"role":"user","content":"ref=bdeveloper"}]}`
	f := standInOf("developer")
	checkSignedHistory(t, o, ref, strings.Replace(ref, "ref=bdeveloper", tag("TERM", "ref=b")+f, 1))
	// Only bdeveloper matched the secret rule. Don't teach its tail.
	const body = `{"messages":[{"role":"user","content":"/home/developer/src"},{"role":"assistant","content":[{"type":"thinking","thinking":"self.developer","signature":"Eqk1"}]}]}`
	checkSignedHistory(t, o, body, strings.Replace(body, "developer", f, 1))
}

func TestSignedUserNameMixedOrigins(t *testing.T) {
	dir := signedMemoDir(t)
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"userhost": true}, Route: "demo",
		Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	const body = `{"messages":[{"role":"user","content":"user = v7QkAb12\nuser = developer"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix self.developer","signature":"Eqk1"}]}]}`
	f := standInOf("v7QkAb12")
	plain := strings.Replace(body, "developer", standInOf("developer"), 1)
	login := strings.Replace(plain, "v7QkAb12", f, 1)
	want := strings.ReplaceAll(plain, "v7QkAb12", f)
	checkSignedHistory(t, o, body, login)
	// The original and both transformed strings can all have memo
	// entries. An ordinary Secrets-only text can supply one of them.
	Mask("ref="+f+"_suffix self."+standInOf("developer"), Options{Secrets: true, Route: o.Route})
	checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, "v7QkAb12", f))
	checkSignedHistory(t, o, body, want)
	restartRedact(t, dir)
	other := o
	other.Route = "other"
	checkSignedHistory(t, other, body, login)
	other = o
	other.Kinds = map[string]bool{"userhost": true, "home": true}
	checkSignedHistory(t, other, body, login)
	off := o
	off.Secrets = false
	checkSignedHistory(t, off, body, login)
	// The memo covers the enabled kinds. It doesn't bind a known value
	// to the spelling of the rule which first masked it.
	other = o
	for _, rules := range [][]Rule{nil, {{Kind: "other", Regex: "ref=(.+)"}}, {{Kind: "username", Regex: "("}}} {
		other.Rules = rules
		checkSignedHistory(t, other, body, login)
	}
	other.Rules = []Rule{{Kind: "USERNAME", Regex: "token=(.+)"}}
	checkSignedHistory(t, other, body, want)
	other.Rules = nil
	checkSignedHistory(t, other, body, want) // still known in this process
	restartRedact(t, dir)
	checkSignedHistory(t, o, body, want)
	Forget()
	checkSignedHistory(t, o, body, login)
}

// Each new ordinary text has one sentKnown entry. A confirmed secret
// or a fresh known login can need an extra key.
func TestSignedUserNameOriginCost(t *testing.T) {
	Forget()
	defer Forget()
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"userhost": true},
		Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
	size := func() int {
		sentMemo.Lock()
		defer sentMemo.Unlock()
		return len(sentMemo.cur.texts)
	}
	check := func(text string, entries int) {
		t.Helper()
		before := size()
		Mask(text, o)
		if n := size() - before; n != entries {
			t.Errorf("%s added %d entries, want %d", text, n, entries)
		}
	}
	check("user = developer", 1)
	check("plain developer", 2)
	check("plain developer", 0)
	check("ref=v7QkAb12", 1)
	check("user = v7QkAb12", 2)
	check("user = v7QkAb12", 0)
	o.Actions = map[string]string{"USERNAME": Warn}
	check("warn developer", 1)
	o.Actions = nil
	o.Secrets = false
	check("off developer", 1)
	o.Secrets = true
	o.Rules = []Rule{{Kind: "username", Regex: "("}}
	check("invalid developer", 2)
	o.Rules = nil
	check("ordinary developer", 2)
	check("ordinary developer", 0)
	check("user = otherlogin", 1)
	check("user = w", 1)
	o.Actions = map[string]string{"SECRET": Warn}
	check("plain otherlogin", 2)
	o.Actions = nil
	o.Allow = []string{"developer"}
	check("allowed developer", 1)
	o.Allow = nil

	// One clipped range can acquire three distinct origins in turn.
	Forget()
	o.Words = []string{"plain b"}
	o.Rules = []Rule{{Kind: "username", Regex: `ref=(b?v7QkAb12)`}}
	check("user = bv7QkAb12", 1)
	check("plain bv7QkAb12", 2) // fresh known login
	check("ref=bv7QkAb12", 1)
	check("plain bv7QkAb12", 1) // whole name is a secret
	check("ref=v7QkAb12", 1)
	check("plain bv7QkAb12", 1) // suffix itself is a secret
	check("plain bv7QkAb12", 0)

	// An independent tool secret can add one more origin. The signed
	// text here has already gone with exactly the same replacement.
	body := strings.Replace(homeLogin, "/home/buildbot/src", "plain bv7QkAb12", 1)
	body = strings.Replace(body, "buildbot", "v7QkAb12", 1)
	MaskJSON([]byte(body), o)
	MaskJSON([]byte(strings.Replace(toolLogin, "buildbot", "v7QkAb12", 1)), o)
	before := size()
	MaskJSON([]byte(body), o)
	MaskJSON([]byte(body), o)
	if n := size() - before; n != 1 {
		t.Errorf("independent secret added %d entries, want one", n)
	}

	// The home rule wins, but the known login at the same place
	// also needs its origin. Reuse the same signed text to isolate it.
	Forget()
	o = Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
	MaskJSON([]byte(homeLogin), o)
	before = size()
	MaskJSON([]byte(strings.Replace(homeLogin, "src", "docs", 1)), o)
	if n := size() - before; n != 2 {
		t.Errorf("known login added %d entries, want two", n)
	}
	MaskJSON([]byte(toolLogin), o)
	check("/home/buildbot/unsigned", 1)
	MaskJSON([]byte(homeLogin), o)
	before = size()
	MaskJSON([]byte(strings.Replace(homeLogin, "src", "docs", 1)), o)
	if n := size() - before; n != 1 {
		t.Errorf("cached login with a new tool secret added %d entries, want one", n)
	}
}

func TestSignedUserNameOriginEviction(t *testing.T) {
	dir := signedMemoDir(t)
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo",
		Rules: []Rule{{Kind: "username", Regex: `ref=(bv7QkAb12)`}}, Words: []string{"/home/b"}}
	const body = `{"messages":[{"role":"user","content":"/home/bv7QkAb12/src"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix","signature":"Eqk1"}]}]}`
	f := standInOf("v7QkAb12")
	plain := strings.Replace(body, "/home/bv7QkAb12", tag("TERM", "/home/b")+f, 1)
	Mask("ref=bv7QkAb12", o)
	checkSignedHistory(t, o, body, strings.Replace(plain, "v7QkAb12", f, 1))
	restartRedact(t, dir)
	checkSignedHistory(t, o, body, strings.Replace(plain, "v7QkAb12", f, 1))
	if custom, _ := o.knownName("v7QkAb12", 0, "v7QkAb12", nil); custom {
		t.Fatal("learned a fragment as a secret")
	}
	expireSentNames()
	checkSignedHistory(t, o, body, plain)
}

// Let both generations turn over. No separate index holds the proof.
func expireSentNames() {
	sentMemo.Lock()
	for i := range 2 * sentEntries {
		sentAdd(sentKeyOf(i), nil)
	}
	sentMemo.Unlock()
}

const (
	toolLogin     = `{"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"tool_1","name":"login","input":{"api_key":"buildbot"}}]}]}`
	homeLogin     = `{"messages":[{"role":"user","content":"/home/buildbot/src"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=buildbot_suffix","signature":"Eqk1"}]}]}`
	passwordLogin = `{"messages":[{"role":"user","content":"postgres://app:buildbot@db:5432/repo"}]}`
	tokenLogin    = `{"messages":[{"role":"user","content":"ref=buildbot"}]}`
)

// A rule pack can use its own label or share one with a secret rule.
// Turning it off must neither turn a login into a secret nor undo one.
func TestSignedLoginPluginSource(t *testing.T) {
	const cat, value = "plugin:test:badge", "buildbot"
	for _, c := range []struct {
		kind, seed string
	}{
		{"BADGE", ""}, {"PASSWORD", ""}, {"SECRET", ""},
		{"BADGE", tokenLogin}, {"PASSWORD", passwordLogin}, {"SECRET", toolLogin},
	} {
		name := c.kind
		if c.seed != "" {
			name += "+secret"
		}
		t.Run(name, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Personal: true, Secrets: true, Route: "demo",
				Kinds:       map[string]bool{"home": true},
				CatOn:       map[string]bool{cat: true},
				PluginKinds: []PluginKind{{Kind: c.kind, Cat: cat}},
				ExtraModels: []PluginModel{pluginFinds("badge", c.kind, cat, value, 1, nil)},
			}
			if got, _ := Mask("id "+value, o); got != "id "+tag(c.kind, value) {
				t.Fatalf("plugin masked %q", got)
			}
			o.ExtraModels = nil
			if sp := knownSpans(value, o); len(sp) != 1 || !sp[0].plugin() || sp[0].cat != cat {
				t.Fatalf("plugin source: %+v", sp)
			}
			o.CatOn[cat] = false
			if sp := knownSpans(value, o); len(sp) != 0 {
				t.Fatalf("disabled plugin still active: %+v", sp)
			}
			if c.seed != "" {
				if c.seed == tokenLogin {
					o.Rules = []Rule{{Kind: "badge", Regex: `ref=(buildbot)`}}
				}
				checkSignedHistory(t, o, c.seed, strings.Replace(c.seed, value, tag(c.kind, value), 1))
			}
			check := func(body string, protect bool) {
				t.Helper()
				n := 1
				if protect {
					n = 2
				}
				checkSignedHistory(t, o, body, strings.Replace(body, value, standInOf(value), n))
			}
			check(homeLogin, c.seed != "")
			docs := strings.Replace(homeLogin, "src", "docs", 1)
			check(docs, c.seed != "")
			o.PluginKinds[0].Off = true
			o.CatOn[cat] = true
			check(docs, c.seed != "")
			o.Actions = map[string]string{c.kind: Warn}
			// No earlier protected replay for this field. At Warn a
			// masked login wins even if the password sorts first.
			warned := strings.Replace(homeLogin, "src", "warned", 1)
			check(warned, false)
			check(docs, false)
			restartRedact(t, dir)
			check(warned, false)
			check(docs, false)
			o.Actions = nil
			check(docs, c.seed != "")
			o.PluginKinds[0].Off = false
			o.CatOn[cat] = false
			check(docs, c.seed != "")
		})
	}
}

// An independent secret found only by the model still follows its
// score, even after the home rule supplies a stronger known source.
func TestSignedLoginModelScore(t *testing.T) {
	dir := signedMemoDir(t)
	const value = "A7QkAb12"
	o := Options{Route: "demo", Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}}
	noteScores(value, []span{{start: 0, end: len(value), by: ByModel, kind: "SECRET", score: .8}})
	placeholder("SECRET", value)
	body := strings.ReplaceAll(homeLogin, "buildbot", value)
	o.MinScore = .7
	if known := knownSpans(value, o); len(known) != 1 || known[0].origin != knownByModel {
		t.Fatalf("model source: %+v", known)
	}
	checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, standInOf(value)))
	o.MinScore = .9
	checkSignedHistory(t, o, body, strings.Replace(body, value, standInOf(value), 1))
	restartRedact(t, dir)
	checkSignedHistory(t, o, body, strings.Replace(body, value, standInOf(value), 1))
	o.MinScore = .7
	checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, standInOf(value)))
}

// A home rule wins the ordinary match. The first request can still
// see a known password or token at that place. The next one knows
// the login, even though the other placeholders are still live.
func TestSignedLoginSecretKinds(t *testing.T) {
	for _, order := range []string{"p", "t", "pt", "tp", "lpt", "ltp"} {
		t.Run(order, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
			if strings.Contains(order, "t") {
				o.Rules = []Rule{{Kind: "token", Regex: `ref=(buildbot)`}}
			}
			for _, source := range order {
				switch source {
				case 'p':
					checkSignedHistory(t, o, passwordLogin, strings.Replace(passwordLogin, "buildbot", tag("PASSWORD", "buildbot"), 1))
				case 't':
					checkSignedHistory(t, o, tokenLogin, strings.Replace(tokenLogin, "buildbot", tag("TOKEN", "buildbot"), 1))
				case 'l':
					Mask("/home/buildbot/seed", o)
				}
			}
			check := func(leaf string, protect bool) {
				t.Helper()
				body := strings.Replace(homeLogin, "src", leaf, 1)
				n := 1
				if protect {
					n = 2
				}
				var hits []Hit
				o.Seen = func(h Hit) { hits = append(hits, h) }
				checkSignedHistory(t, o, body, strings.Replace(body, "buildbot", standInOf("buildbot"), n))
				// The signed pass can now see a second known finder
				// even when a login won the ordinary match.
				if !protect && len(hits) == 2 && hits[1].By == ByKnown && hits[1].Action == Warn &&
					(hits[1].Kind == "PASSWORD" || hits[1].Kind == "TOKEN") {
					hits = hits[:1]
				}
				if len(hits) != 1 || hits[0].Kind != "USERNAME" || hits[0].By != ByRule {
					t.Fatalf("home match changed: %+v", hits)
				}
			}
			check("src", true)
			check("docs", true)
			mu.Lock()
			reindexKnown()
			mu.Unlock()
			check("dist", true)
			check("docs", true)
			// Sent first without a signature, this field has no saved
			// independent kinds. Its live ones are both set to Warn.
			Mask("/home/buildbot/unsigned", o)
			o.Actions = map[string]string{"PASSWORD": Warn, "TOKEN": Warn}
			check("unsigned", false)
			o.Actions = nil
			check("unsigned", true)
			for i := range 2 {
				if i == 1 {
					restartRedact(t, dir)
					o.Rules = nil // known kinds survive edits to the rules
				}
				for _, leaf := range []string{"src", "docs"} {
					o.Actions = map[string]string{"SECRET": Warn, "TOKEN": Warn}
					check(leaf, strings.Contains(order, "p"))
					o.Actions = map[string]string{"PASSWORD": Warn}
					check(leaf, strings.Contains(order, "t"))
					o.Actions["TOKEN"] = Warn
					check(leaf, false)
					o.Actions = nil
					check(leaf, true)
				}
			}
			o.Secrets = false
			check("docs", false)
			o.Secrets = true
			// A new ordinary field has no origin. Use an alphanumeric
			// continuation so the separate signed lookup cannot match
			// a password or token remembered by the sent cache.
			next := strings.NewReplacer("src", "new", "_suffix", "Suffix").Replace(homeLogin)
			checkSignedHistory(t, o, next, strings.Replace(next, "buildbot", standInOf("buildbot"), 1))
			restartRedact(t, dir)
			check("new", false)
			Forget()
			check("docs", false)
		})
	}
}

// Start with the tool-only record. Each new kind must survive a
// separate flush, including when only a suffix was substituted.
func TestSignedLoginAddsSecretKinds(t *testing.T) {
	dir := signedMemoDir(t)
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true, "userhost": true}, Route: "demo",
		Words: []string{"/home/b"}, Rules: []Rule{{Kind: "token", Regex: `ref=(buildbot)`}}}
	body := strings.Replace(homeLogin, "/home/", "/home/b", 1)
	p := standInOf("buildbot")
	ordinary := strings.Replace(body, "/home/bbuildbot", tag("TERM", "/home/b")+p, 1)
	both := strings.Replace(ordinary, "buildbot", p, 1)
	size := func() int64 {
		t.Helper()
		FlushSent()
		info, err := os.Stat(filepath.Join(dir, "redact-sent"))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	Mask("hostname: buildbot", o)
	Mask("buildbot", Options{Words: []string{"buildbot"}})
	checkSignedHistory(t, o, body, ordinary)
	// Count only the origin, with both forms of the signed text cached.
	Mask("ref="+p+"_suffix", Options{Secrets: true, Route: o.Route})
	for _, c := range []struct {
		prime string
		bytes int64
	}{{toolLogin, 17}, {passwordLogin, 69}, {tokenLogin, 93}} {
		MaskJSON([]byte(c.prime), o)
		before := size()
		checkSignedHistory(t, o, body, both)
		if n := size() - before; n != c.bytes {
			t.Errorf("appended %d bytes, want %d", n, c.bytes)
		}
		checkSignedHistory(t, o, body, both)
		if size() != before+c.bytes {
			t.Error("repeated substitution grew the file")
		}
	}
	restartRedact(t, dir)
	for _, active := range []string{"SECRET", "PASSWORD", "TOKEN"} {
		o.Actions = map[string]string{"SECRET": Warn, "PASSWORD": Warn, "TOKEN": Warn}
		checkSignedHistory(t, o, body, ordinary)
		o.Actions[active] = Block
		checkSignedHistory(t, o, body, both)
		// The replay promoted all the kinds together.
		sentMemo.Lock()
		for i := range sentEntries {
			sentAdd(sentKeyOf(i), nil)
		}
		sentMemo.Unlock()
	}
	expireSentNames()
	checkSignedHistory(t, o, body, ordinary)
}

func TestSignedToolSecretAcrossNames(t *testing.T) {
	for _, scenario := range []string{"host", "cut", "login"} {
		t.Run(scenario, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
			if scenario == "host" {
				o.Kinds["userhost"] = true
			}
			if scenario == "cut" {
				o.Words = []string{"/home/b"}
			}
			checkSignedHistory(t, o, toolLogin, strings.ReplaceAll(toolLogin, "buildbot", tag("SECRET", "buildbot")))
			if scenario == "host" {
				const host = `{"messages":[{"role":"user","content":"hostname: buildbot"}]}`
				checkSignedHistory(t, o, host, strings.Replace(host, "buildbot", tag("HOSTNAME", "buildbot"), 1))
			}
			check := func(leaf string, both bool) {
				t.Helper()
				body := strings.Replace(homeLogin, "src", leaf, 1)
				want := body
				if scenario == "cut" {
					body = strings.Replace(body, "/home/", "/home/b", 1)
					want = strings.Replace(want, "/home/", tag("TERM", "/home/b"), 1)
				}
				n := 1
				if both {
					n = 2
				}
				checkSignedHistory(t, o, body, strings.Replace(want, "buildbot", standInOf("buildbot"), n))
			}
			check("src", true)
			check("docs", true)
			check("docs", true)
			if scenario == "host" {
				mu.Lock()
				reindexKnown()
				mu.Unlock()
				check("dist", true)
			}
			restartRedact(t, dir)
			check("docs", true)
			check("new", false)
			o.Route = "other"
			check("docs", false)
			o.Route = "demo"
			o.Kinds["ip"] = true
			check("docs", false)
			delete(o.Kinds, "ip")
			o.Secrets = false
			check("docs", false)
			o.Secrets = true
			o.Actions = map[string]string{"SECRET": Warn}
			check("docs", false)
			o.Actions = nil
			check("docs", true)
			if scenario == "cut" {
				// Same ordinary text, different cut. The shorter tail
				// isn't the protected key.
				o.Words = []string{"/home/bb"}
				body := strings.Replace(homeLogin, "/home/buildbot/src", "/home/bbuildbot/docs", 1)
				body = strings.Replace(body, "ref=buildbot", "ref=uildbot", 1)
				want := strings.Replace(body, "/home/bbuildbot", tag("TERM", "/home/bb")+standInOf("uildbot"), 1)
				checkSignedHistory(t, o, body, want)
				o.Words = []string{"/home/b"}
			}
			if scenario == "login" {
				expireSentNames()
				check("docs", false)
			}
			Forget()
			check("docs", false)
		})
	}
}

// Older versions saved this same match for a login alone and for a
// login after a tool secret. Preserve the old substitution for this
// replay alone. It must not teach the next turn a secret.
func TestSignedToolSecretLegacyLogin(t *testing.T) {
	dir := signedMemoDir(t)
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
	sentSpans(sentKnown, "/home/buildbot/docs", o, func() []span {
		return []span{{start: 6, end: 14, kind: "USERNAME", by: ByKnown}}
	})
	restartRedact(t, dir)
	docs := strings.Replace(homeLogin, "src", "docs", 1)
	login := standInOf("buildbot")
	checkSignedHistory(t, o, docs, strings.ReplaceAll(docs, "buildbot", login))
	if custom, secrets := o.knownName("buildbot", 0, "buildbot", nil); custom || len(secrets) != 0 {
		t.Fatal("learned a secret from an ambiguous login")
	}
	checkSignedHistory(t, o, homeLogin, strings.Replace(homeLogin, "buildbot", login, 1))
	o.Actions = map[string]string{"SECRET": Warn}
	checkSignedHistory(t, o, docs, strings.Replace(docs, "buildbot", login, 1))
	o.Actions = nil
	o.Secrets = false
	checkSignedHistory(t, o, docs, strings.Replace(docs, "buildbot", login, 1))
	o.Secrets = true
	// The saved buildbot match doesn't vouch for the shorter suffix.
	o.Words = []string{"/home/b"}
	cut := strings.Replace(docs, "ref=buildbot", "ref=uildbot", 1)
	checkSignedHistory(t, o, cut, strings.Replace(cut, "/home/buildbot", tag("TERM", "/home/b")+standInOf("uildbot"), 1))
	o.Words = nil

	// A fresh known login and a short one share a request with the
	// ambiguous one. Only the latter may repeat inside another word.
	Mask("/home/developer/seed", o)
	const mixed = `{"messages":[{"role":"user","content":"/home/buildbot/docs"},{"role":"user","content":"plain developer"},{"role":"user","content":"/home/w/src"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=buildbot_suffix developer self.developer developer_dir read AGENTS.md as well.","signature":"Eqk1"}]}]}`
	want := strings.ReplaceAll(mixed, "buildbot", login)
	want = strings.Replace(want, "developer", standInOf("developer"), 2)
	want = strings.Replace(want, "/home/w/", "/home/"+standInOf("w")+"/", 1)
	checkSignedHistory(t, o, mixed, want)
	restartRedact(t, dir)
	checkSignedHistory(t, o, mixed, want)
	checkSignedHistory(t, o, toolLogin, strings.Replace(toolLogin, "buildbot", tag("SECRET", "buildbot"), 1))
	checkSignedHistory(t, o, docs, strings.ReplaceAll(docs, "buildbot", login))
	restartRedact(t, dir)
	checkSignedHistory(t, o, docs, strings.ReplaceAll(docs, "buildbot", login))
}

// A known login can first travel without any signed text or with
// independent secrets set to Warn. Neither makes it an old secret.
func TestSignedLoginBeforeReplay(t *testing.T) {
	const plain = `{"messages":[{"role":"user","content":"/home/developer/docs"}]}`
	const body = `{"messages":[{"role":"user","content":"/home/developer/docs"},{"role":"assistant","content":[{"type":"thinking","thinking":"developer self.developer developer_dir","signature":"Eqk1"}]}]}`
	for _, first := range []string{"unsigned", "signed", "secret warn", "login warn", "allowed"} {
		t.Run(first, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
			Mask("/home/developer/src", o)
			p := standInOf("developer")
			want := strings.Replace(body, "developer", p, 2)
			switch first {
			case "unsigned":
				checkSignedHistory(t, o, plain, strings.Replace(plain, "developer", p, 1))
			case "signed", "secret warn":
				if first == "secret warn" {
					o.Actions = map[string]string{"SECRET": Warn}
				}
				checkSignedHistory(t, o, body, want)
			case "login warn", "allowed":
				if first == "login warn" {
					o.Actions = map[string]string{"USERNAME": Warn}
				} else {
					o.Allow = []string{"developer"}
				}
				checkSignedHistory(t, o, body, body)
				// Removing Allow reuses the ambiguous known match.
				// Changing the action makes a fresh known lookup.
				if first == "allowed" {
					want = strings.ReplaceAll(body, "developer", p)
				}
			}
			o.Actions, o.Allow = nil, nil
			checkSignedHistory(t, o, body, want)
			restartRedact(t, dir)
			checkSignedHistory(t, o, body, want)
			next := strings.Replace(body, "docs", "dist", 1)
			checkSignedHistory(t, o, next, strings.Replace(next, "developer", p, 2))
		})
	}
}

// The same value has three live replacements. Whichever arrived first,
// losing either personal placeholder must not lose the secret.
func TestSignedToolSecretOrder(t *testing.T) {
	defer Forget()
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true, "userhost": true}, Route: "demo"}
	const value = "buildbot"
	key, host, login := tag("SECRET", value), tag("HOSTNAME", value), standInOf(value)
	for i, order := range []string{"khl", "klh", "hkl", "hlk", "lkh", "lhk"} {
		Forget()
		for _, which := range order {
			switch which {
			case 'k':
				checkSignedHistory(t, o, toolLogin, strings.ReplaceAll(toolLogin, value, key))
			case 'h':
				Mask("hostname: "+value, o)
			case 'l':
				Mask("/home/"+value+"/seed", o)
			}
		}
		for _, p := range []string{key, host, login} {
			if v, ok := Value(p); !ok || v != value {
				t.Fatalf("%s missing %s", order, p)
			}
		}
		checkSignedHistory(t, o, homeLogin, strings.ReplaceAll(homeLogin, value, login))
		mu.Lock()
		reindexKnown()
		mu.Unlock()
		docs := strings.Replace(homeLogin, "src", "docs", 1)
		checkSignedHistory(t, o, docs, strings.ReplaceAll(docs, value, login))
		remove := []string{key, host, login}[i%3]
		mu.Lock()
		delete(values, remove)
		delete(used, remove)
		delete(shapes, remove)
		reindexKnown()
		mu.Unlock()
		want := 2
		if remove == key {
			want = 1
		}
		dist := strings.Replace(homeLogin, "src", "dist", 1)
		checkSignedHistory(t, o, dist, strings.Replace(dist, value, login, want))
	}
}

func TestSignedToolSecretShape(t *testing.T) {
	defer Forget()
	const value = "v7QkAb12"
	tool := strings.ReplaceAll(toolLogin, "buildbot", value)
	body := strings.ReplaceAll(homeLogin, "buildbot", value)
	for _, taken := range []bool{false, true} {
		Forget()
		o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo", Shape: true}
		key, ok := shapeOf("SECRET", value)
		if !ok {
			t.Fatal("expected a shaped secret")
		}
		if taken {
			mu.Lock()
			values[key], shapes[key] = "unrelated", "SECRET"
			addKnown(key, "unrelated")
			mu.Unlock()
			key = tag("SECRET", value)
		}
		checkSignedHistory(t, o, body, strings.Replace(body, value, standInOf(value), 1))
		checkSignedHistory(t, o, tool, strings.Replace(tool, value, key, 1))
		o.Shape = false
		checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, standInOf(value)))
	}
}

// With Shape the password starts with a capital and wins over the
// lowercase login. Warn on the password must leave a custom rule's
// protection in place, but a home login alone has no such protection.
func TestSignedCustomNameBehindShapedPassword(t *testing.T) {
	const value = "A7QkAb12"
	for _, order := range []string{"cp", "pc", "lp", "pl"} {
		t.Run(order, func(t *testing.T) {
			signedMemoDir(t)
			o := Options{Route: "demo", Personal: true, Secrets: true, Shape: true, Kinds: map[string]bool{"home": true},
				Rules: []Rule{{Kind: "username", Regex: `ref=(A7QkAb12)`}}}
			login := standInOf(value)
			password, ok := shapeOf("PASSWORD", value)
			if !ok || password >= login {
				t.Fatal("expected the shaped password to win")
			}
			warm := func(source, replacement string) {
				t.Helper()
				body := strings.Replace(source, "buildbot", value, 1)
				checkSignedHistory(t, o, body, strings.Replace(body, value, replacement, 1))
			}
			for _, source := range order {
				switch source {
				case 'c':
					warm(tokenLogin, login)
				case 'p':
					warm(passwordLogin, password)
				case 'l':
					warm(`{"messages":[{"role":"user","content":"/home/buildbot/seed"}]}`, login)
				}
			}
			o.Actions = map[string]string{"PASSWORD": Warn}
			check := func(leaf string, protect bool) {
				t.Helper()
				body := strings.NewReplacer("buildbot", value, "src", leaf).Replace(homeLogin)
				n := 1
				if protect {
					n = 2
				}
				var hits []Hit
				opts := o
				opts.Seen = func(h Hit) { hits = append(hits, h) }
				checkSignedHistory(t, opts, body, strings.Replace(body, value, login, n))
				// The active login outranks a password set to Warn.
				origin := knownByRule
				if protect {
					origin = knownByYours
				}
				if known := knownSpans(value, o); len(known) != 1 || known[0].kind != "USERNAME" || known[0].origin != origin {
					t.Fatalf("known winner changed: %+v", known)
				}
				// Only an unmasked occurrence reaches the signed
				// pass's separate lookup of known secrets.
				if !protect {
					if len(hits) != 2 || hits[1].Kind != "PASSWORD" || hits[1].By != ByKnown || hits[1].Action != Warn {
						t.Fatalf("missing password warning: %+v", hits)
					}
					hits = hits[:1]
				}
				if len(hits) != 1 || hits[0].Kind != "USERNAME" || hits[0].By != ByRule {
					t.Fatalf("unexpected hits: %+v", hits)
				}
			}
			custom := strings.Contains(order, "c")
			check("src", custom)
			mu.Lock()
			reindexKnown()
			mu.Unlock()
			check("docs", custom)
			if !custom {
				// A rule can claim an existing stand-in after both
				// placeholders and the ordinary match are known.
				warm(tokenLogin, login)
			}
			check("src", true)
			check("dist", true)
			o.Secrets = false
			body := strings.ReplaceAll(homeLogin, "buildbot", value)
			checkSignedHistory(t, o, body, strings.Replace(body, value, login, 1))
		})
	}
}

func TestSignedCustomNameEviction(t *testing.T) {
	Forget()
	defer Forget()
	o := Options{Route: "demo", Personal: true, Secrets: true, Shape: true, Kinds: map[string]bool{"home": true},
		Rules: []Rule{{Kind: "username", Regex: `ref=([AB]7QkAb12)`}}}
	const lost, kept = "A7QkAb12", "B7QkAb12"
	for _, v := range []string{lost, kept} {
		Mask("ref="+v, o)
		Mask("postgres://app:"+v+"@db:5432/repo", o)
	}
	o.Actions = map[string]string{"PASSWORD": Warn}
	for _, v := range []string{lost, kept} {
		body := strings.ReplaceAll(homeLogin, "buildbot", v)
		checkSignedHistory(t, o, body, strings.ReplaceAll(body, v, standInOf(v)))
	}
	// Keep one password and the other login through a real eviction.
	for i := 0; len(values) < maxValues; i++ {
		placeholder("TERM", fmt.Sprint(i))
	}
	shaped("PASSWORD", lost)
	userStandIn(kept, false)
	placeholder("TERM", "make room")
	for _, v := range []string{lost, kept} {
		login := standInOf(v)
		password, _ := shapeOf("PASSWORD", v)
		_, hasLogin := Value(login)
		_, hasPassword := Value(password)
		if hasLogin != (v == kept) || hasPassword != (v == lost) {
			t.Fatalf("unexpected survivors for %s: login %t, password %t", v, hasLogin, hasPassword)
		}
		n := 1
		if v == kept {
			n = 2
		}
		// A new directory has no saved origin. Making the same
		// stand-in again must not bring back the old custom mark.
		for _, leaf := range []string{"docs", "dist"} {
			body := strings.NewReplacer("buildbot", v, "src", leaf).Replace(homeLogin)
			checkSignedHistory(t, o, body, strings.Replace(body, v, login, n))
		}
	}
}

func TestSignedUserNameKnownFromTool(t *testing.T) {
	dir := signedMemoDir(t)
	o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo"}
	const tool, body = toolLogin, homeLogin
	key := tag("SECRET", "buildbot")
	login := standInOf("buildbot")
	check := func(leaf string, both bool) {
		t.Helper()
		request := strings.Replace(body, "src", leaf, 1)
		want := strings.Replace(request, "buildbot", login, 1)
		if both {
			want = strings.ReplaceAll(request, "buildbot", login)
		}
		var hits []Hit
		o.Seen = func(h Hit) { hits = append(hits, h) }
		checkSignedHistory(t, o, request, want)
		if len(hits) != 1 || hits[0].By != ByRule || hits[0].Kind != "USERNAME" || hits[0].Placeholder != login {
			t.Errorf("home no longer won the tie: %+v", hits)
		}
		if custom, _ := o.knownName("buildbot", 0, "buildbot", nil); custom {
			t.Fatal("tool secret learned as a custom rule")
		}
	}
	checkSignedHistory(t, o, tool, strings.ReplaceAll(tool, "buildbot", key))
	for _, leaf := range []string{"src", "docs", "dist", "docs", "src"} {
		check(leaf, true)
	}
	restartRedact(t, dir)
	check("src", true) // saved known SECRET

	// The login can already be the known value, even in this text.
	Forget()
	check("src", false)
	check("docs", false)
	checkSignedHistory(t, o, tool, strings.ReplaceAll(tool, "buildbot", key))
	check("src", true)
	check("docs", true)
	mu.Lock()
	reindexKnown()
	mu.Unlock()
	check("dist", true)
	if sp := knownSpans("plain buildbot", o); len(sp) != 1 || sp[0].kind != "USERNAME" {
		t.Fatalf("changed the global winner: %+v", sp)
	}
	o.Secrets = false
	check("off", false)
	o.Secrets = true
	o.Actions = map[string]string{"SECRET": Warn}
	check("warn", false)
	o.Actions = nil
	// A rule of the same name must not turn this login into a legacy
	// hit when the user switches the independent secret to Warn.
	o.Rules = []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}
	check("rule", true)
	o.Actions = map[string]string{"SECRET": Warn}
	check("rule", false)
	o.Actions, o.Rules = nil, nil
	o.Allow = []string{"buildbot"}
	allowed := strings.Replace(body, "src", "allowed", 1)
	checkSignedHistory(t, o, allowed, allowed)
	o.Allow = nil
	// As in makeRoom, the secret's placeholder leaves but the login stays.
	mu.Lock()
	delete(values, key)
	delete(used, key)
	reindexKnown()
	mu.Unlock()
	check("later", false)
	checkSignedHistory(t, o, tool, strings.ReplaceAll(tool, "buildbot", key))
	check("later", true)
	Forget()
	check("src", false)
}

// The same known USERNAME in the same text can have come from a secret
// rule or from a home folder. The turn that taught it needn't be replayed.
func TestSignedUserNameAfterRestart(t *testing.T) {
	const value = "v7QkAb12"
	const plain = "plain " + value
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	const home = `{"messages":[{"role":"user","content":"/home/v7QkAb12/src"}]}`
	const body = `{"messages":[{"role":"user","content":"plain v7QkAb12"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix","signature":"Eqk1"}]}]}`
	for _, c := range []struct {
		name, first string
		masks       int
	}{
		{"custom", ref, 2},
		{"home", home, 1},
		{"legacy", "", 2},
		{"legacy without rule", "", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := signedMemoDir(t)
			o := Options{Personal: true, Secrets: true, Kinds: map[string]bool{"home": true}, Route: "demo-anthropic",
				Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
			f := standInOf(value)
			want := strings.Replace(body, value, f, c.masks)
			if c.first != "" {
				checkSignedHistory(t, o, c.first, strings.ReplaceAll(c.first, value, f))
				checkSignedHistory(t, o, body, want)
			} else {
				// What an older magpie wrote, without the rule's origin.
				if c.name == "legacy without rule" {
					o.Rules = nil
				}
				sentSpans(sentKnown, plain, o, func() []span {
					return []span{{start: len("plain "), end: len(plain), kind: "USERNAME", by: ByKnown}}
				})
			}
			restartRedact(t, dir)
			known := sentSpans(sentKnown, plain, o, func() []span {
				t.Fatal("lost the original known match")
				return nil
			})
			if len(known) != 1 || known[0].by != ByKnown || known[0].score != 0 {
				t.Fatalf("changed the known match: %+v", known)
			}
			var hits []Hit
			o.Seen = func(h Hit) { hits = append(hits, h) }
			checkSignedHistory(t, o, body, want)
			if len(hits) != 1 || hits[0].By != ByKnown || hits[0].Kind != "USERNAME" {
				t.Errorf("replayed hits %+v", hits)
			}
			if custom, _ := o.knownName(value, 0, value, nil); custom != (c.first == ref) {
				t.Error("only a confirmed secret should be learned again")
			}
			if c.first != "" {
				// The replay has made the value known again. New text
				// on the next turn must see the same origin.
				checkSignedHistory(t, o, strings.Replace(body, "plain ", "next ", 1),
					strings.Replace(want, "plain ", "next ", 1))
			}
			hits = nil
			o.Actions = map[string]string{"USERNAME": Warn}
			checkSignedHistory(t, o, body, body)
			if len(hits) != 1 || hits[0].By != ByKnown || hits[0].Action != Warn {
				t.Errorf("warned hits %+v", hits)
			}
			o.Actions = nil
			Forget()
			checkSignedHistory(t, o, body, body)
		})
	}
}

// If the made-up name is taken, the placeholder that wins the collision
// must carry the origin, and the other name must keep its boundaries.
func TestSignedUserNameCollision(t *testing.T) {
	Forget()
	defer Forget()
	const value, other = "v7QkAb12", "developer"
	f := standInOf(value)
	mu.Lock()
	values[f], shapes[f] = other, "USERNAME"
	addKnown(f, other)
	mu.Unlock()
	o := Options{Personal: true, Secrets: true, Shape: true, Kinds: map[string]bool{"home": true},
		Rules: []Rule{{Kind: "username", Regex: `ref=(v7QkAb12)`}}}
	const ref = `{"messages":[{"role":"user","content":"ref=v7QkAb12"}]}`
	const body = `{"messages":[{"role":"user","content":"plain v7QkAb12"},{"role":"assistant","content":[{"type":"thinking","thinking":"ref=v7QkAb12_suffix","signature":"Eqk1"}]}]}`
	p := tag("USERNAME", value)
	checkSignedHistory(t, o, ref, strings.ReplaceAll(ref, value, p))
	checkSignedHistory(t, o, body, strings.ReplaceAll(body, value, p))
	if custom, _ := o.knownName(other, 0, other, nil); custom {
		t.Fatal("collision marked another login as a secret")
	}
}

// The signed pass looks up only secrets. Its warnings still name
// the finder of a known value.
func TestSignedKnownFinder(t *testing.T) {
	Forget()
	defer Forget()
	var hits []Hit
	o := Options{Secrets: true, Actions: map[string]string{"SECRET": Warn},
		Seen: func(h Hit) { hits = append(hits, h) }}
	const text = "developer"
	sentSpans(sentKnown, text, o, func() []span {
		return []span{{start: 0, end: len(text), kind: "SECRET", by: ByKnown}}
	})
	const body = `{"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"developer","signature":"Eqk1"}]}]}`
	checkSignedHistory(t, o, body, body)
	if len(hits) != 1 || hits[0].By != ByKnown || hits[0].Action != Warn {
		t.Errorf("signed hits %+v", hits)
	}
}

func TestSignedValuesIgnoreEmptyMatch(t *testing.T) {
	seen := make(signedValues)
	seen.add("", "empty")
	seen.addName("", "empty", "", true)
	seen.addName("w", "login", "", false)
	seen.add("demo", "value")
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
	key := tag("SECRET", "buildbot")
	login := standInOf("buildbot")
	dir := strings.Replace(home, "buildbot", login, 1)
	call := strings.Replace(tool, "buildbot", key, 1)
	// The second send knows the tool key already. The signed word
	// must still use the key's placeholder and the paths the login's.
	check := func(t *testing.T, body, want string) {
		t.Helper()
		Forget()
		defer Forget()
		for range 2 {
			checkSignedHistory(t, o, body, want)
		}
	}
	const thinking = `{"type":"thinking","thinking":"x%sY","signature":"Eqk1"}`
	t.Run("separate turn", func(t *testing.T) {
		const request = `{"messages":[{"role":"assistant","content":[%s,%s]},` +
			`{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool_1","content":"ok"}]},` +
			`{"role":"assistant","content":[` + thinking + `]}]}`
		check(t, fmt.Sprintf(request, home, tool, "buildbot"), fmt.Sprintf(request, dir, call, key))
		check(t, fmt.Sprintf(request, tool, home, "buildbot"), fmt.Sprintf(request, call, dir, key))
	})
	t.Run("same turn", func(t *testing.T) {
		// The user supplies the login even when text beside signed
		// thinking only repeats what the vendor saw.
		const request = `{"messages":[{"role":"user","content":"/home/%s/work"},` +
			`{"role":"assistant","content":[%s,%s,` + thinking + `]}]}`
		check(t, fmt.Sprintf(request, "buildbot", home, tool, "buildbot"), fmt.Sprintf(request, login, dir, call, key))
		check(t, fmt.Sprintf(request, "buildbot", tool, home, "buildbot"), fmt.Sprintf(request, login, call, dir, key))
	})
	t.Run("signed path", func(t *testing.T) {
		const request = `{"messages":[{"role":"user","content":"/home/%s/work"},` +
			`{"role":"assistant","content":[%s,{"type":"thinking","thinking":"x%sY /home/%s/src","signature":"Eqk1"}]}]}`
		check(t, fmt.Sprintf(request, "buildbot", tool, "buildbot", "buildbot"), fmt.Sprintf(request, login, call, key, login))
	})
	t.Run("known rule", func(t *testing.T) {
		Forget()
		defer Forget()
		opts := Options{Secrets: true, Rules: []Rule{{Kind: "username", Regex: `ref=(buildbot)`}}}
		checkSignedHistory(t, opts, tokenLogin, strings.ReplaceAll(tokenLogin, "buildbot", login))
		const request = `{"messages":[{"role":"user","content":"plain %s"},` +
			`{"role":"assistant","content":[%s,` + thinking + `]}]}`
		body := fmt.Sprintf(request, "buildbot", tool, "buildbot")
		for range 2 {
			checkSignedHistory(t, opts, body, fmt.Sprintf(request, login, call, key))
		}
	})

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
