package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// keyedUpstream answers chat, messages and count_tokens, each reply
// naming the key it came in on, and records the keys it was asked on.
// refuse, when set, answers that key with a 429.
type keyedUpstream struct {
	mu     sync.Mutex
	keys   []string
	refuse map[string]bool
}

func (u *keyedUpstream) asked() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]string(nil), u.keys...)
}

func (u *keyedUpstream) reset() {
	u.mu.Lock()
	u.keys = nil
	u.mu.Unlock()
}

func (u *keyedUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Header.Get("x-api-key")
	if key == "" {
		key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	u.mu.Lock()
	u.keys = append(u.keys, key)
	refused := u.refuse[key]
	u.mu.Unlock()
	if refused {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(429)
		io.WriteString(w, `{"error":{"message":"rate limited","type":"rate_limit_error"}}`)
		return
	}
	stream := strings.Contains(string(body), `"stream":true`)
	text := "from " + key
	switch {
	case strings.HasSuffix(r.URL.Path, "/count_tokens"):
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"input_tokens":5}`)
	case strings.HasSuffix(r.URL.Path, "/messages") && stream:
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sse(
			`event: message_start`+"\n"+`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"usage":{"input_tokens":1,"output_tokens":0}}}`,
			`event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`,
			`event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"`+text+`"}}`,
			`event: content_block_stop`+"\n"+`data: {"type":"content_block_stop","index":0}`,
			`event: message_delta`+"\n"+`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`,
			`event: message_stop`+"\n"+`data: {"type":"message_stop"}`))
	case strings.HasSuffix(r.URL.Path, "/messages"):
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"`+text+`"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`)
	case stream:
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, sse(
			`data: {"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"`+text+`"}}]}`,
			`data: {"id":"c1","object":"chat.completion.chunk","model":"m","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
			`data: [DONE]`))
	default:
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"c1","object":"chat.completion","model":"m","choices":[{"index":0,"message":{"role":"assistant","content":"`+text+`"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
	}
}

// groupAccountsSetup: a relay "relay" with a personal key and a company
// key, speaking chat and messages, and a second provider "other" with
// one key, both serving m.
func groupAccountsSetup(t *testing.T) (relay, other *keyedUpstream) {
	t.Helper()
	fresh(t)
	t.Cleanup(noRests)
	relay, other = &keyedUpstream{}, &keyedUpstream{}
	ru, ou := httptest.NewServer(relay), httptest.NewServer(other)
	t.Cleanup(ru.Close)
	t.Cleanup(ou.Close)
	if err := provider.Save(provider.Provider{ID: "relay", Name: "Relay", Chat: ru.URL + "/v1", Anthropic: ru.URL, Key: "sk-mine",
		Keys: []provider.KeyAccount{{Key: "sk-work"}}, Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(provider.Provider{ID: "other", Name: "Other", Chat: ou.URL + "/v1", Anthropic: ou.URL, Key: "sk-other", Models: []string{"m"}}); err != nil {
		t.Fatal(err)
	}
	return relay, other
}

func askGroup(h http.Handler, secret, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if secret != "" {
		req.Header.Set("Authorization", "Bearer "+secret)
	}
	h.ServeHTTP(rec, req)
	return rec
}

// every route a request through a group can take, each one asked for
// the model given
func groupRoutes(model string) [][2]string {
	return [][2]string{
		{"/v1/chat/completions", `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/chat/completions", `{"model":"` + model + `","stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/responses", `{"model":"` + model + `","input":"hi"}`},
		{"/v1/responses", `{"model":"` + model + `","stream":true,"input":"hi"}`},
		{"/v1/messages", `{"model":"` + model + `","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/messages", `{"model":"` + model + `","max_tokens":10,"stream":true,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/messages/count_tokens", `{"model":"` + model + `","messages":[{"role":"user","content":"hi"}]}`},
	}
}

// A pattern may find every model of a provider but use only one of its
// keys. Check the saved hold and the keys left after the group applies it.
func TestGroupPatternAccounts(t *testing.T) {
	check := func(t *testing.T, account string, want ...string) {
		t.Helper()
		saved, err := provider.StoredGroups()
		if err != nil || len(saved) != 1 {
			t.Fatalf("stored groups: %d, %v", len(saved), err)
		}
		var accounts []string
		if account != "" {
			accounts = []string{account}
		}
		if got := saved[0].Accounts; !slices.Equal(got, accounts) {
			t.Errorf("stored accounts %q, want %q", got, account)
		}
		g, ms, ok := provider.FindGroup("group/work")
		if !ok {
			t.Fatal("no work group")
		}
		pool, _ := planGroupAs(g, ms, provider.Chat, true)
		var got []string
		for _, c := range pool {
			got = append(got, c.p.ID+"/"+c.p.Key)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("group can use %q, want %q", got, want)
		}
	}
	save := func(t *testing.T, restored bool, account string, patterns ...string) string {
		t.Helper()
		g := provider.Group{ID: "work", Name: "Work", Match: patterns, Accounts: []string{account}}
		if restored {
			g.Accounts[0] = " " + strings.ToUpper(account) + " "
			if err := provider.RestoreGroups([]provider.Group{g}); err != nil {
				t.Fatal(err)
			}
		} else if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
		return g.Accounts[0]
	}
	rename := func(t *testing.T, restored bool) {
		relay, _ := groupAccountsSetup(t)
		work := provider.KeyID("sk-work")
		account := save(t, restored, "relay/"+work, "relay/*")
		check(t, account, "relay/sk-work")
		if err := provider.Rename("relay", "office"); err != nil {
			t.Fatal(err)
		}
		check(t, "office/"+work, "office/sk-work")
		rt := groupRoutes("group/work")[0]
		w := askGroup(New().Handler(), "", rt[0], rt[1])
		if got := relay.asked(); w.Code != 200 || !slices.Equal(got, []string{"sk-work"}) {
			t.Errorf("chat returned %d, asked %q, want only sk-work", w.Code, got)
		}
		// A model whose id happens to be a key id can move on its own.
		for _, move := range [][2]string{{"m", work}, {work, "local"}} {
			if _, changed, err := provider.SetModelID("office/"+move[0], move[1]); err != nil || !changed {
				t.Fatalf("moving %q: changed %v, %v", move, changed, err)
			}
		}
		check(t, "office/"+work, "office/sk-work")
	}
	t.Run("rename", func(t *testing.T) { rename(t, false) })
	t.Run("restored rename", func(t *testing.T) { rename(t, true) })
	copies := func(t *testing.T, second string) {
		t.Helper()
		groupAccountsSetup(t)
		p, err := provider.Find("relay")
		if err != nil {
			t.Fatal(err)
		}
		p.ID, p.Name, p.Key = "relay2", "Relay #002", "sk-spare"
		p.Keys = []provider.KeyAccount{{Key: second}}
		if err := provider.Save(*p); err != nil {
			t.Fatal(err)
		}
	}
	fold := func(t *testing.T, restored bool) {
		copies(t, "sk-team")
		team := save(t, restored, "relay2/"+provider.KeyID("sk-team"), "relay/*", "relay2/*")
		check(t, team, "relay/sk-mine", "relay/sk-work", "relay2/sk-team")
		if n, err := provider.FoldCopies(); n != 0 || err != nil {
			t.Errorf("folded %d copies: %v", n, err)
		}
		check(t, team, "relay/sk-mine", "relay/sk-work", "relay2/sk-team")
	}
	t.Run("fold", func(t *testing.T) { fold(t, false) })
	t.Run("restored fold", func(t *testing.T) { fold(t, true) })
	t.Run("same account", func(t *testing.T) {
		copies(t, "sk-work")
		work := provider.KeyID("sk-work")
		g := provider.Group{Name: "Work", Match: []string{"relay/*", "relay2/*"}, Accounts: []string{"relay/" + work, "relay2/" + work}}
		if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
		if n, err := provider.FoldCopies(); n != 1 || err != nil {
			t.Fatalf("folded %d copies: %v", n, err)
		}
		check(t, "relay/"+work, "relay/sk-work")
	})
	// The catalog reads B.AI as b.ai. FoldCopies sees the file as written.
	for _, tc := range []struct {
		name, pattern, account string
		keys                   []string
	}{
		{"stored uppercase scope", "b.ai/*", "", []string{"b.ai/sk-spare", "b.ai/sk-work"}},
		{"stored uppercase hold", "*", "b.ai/" + provider.KeyID("sk-work"), []string{"b.ai/sk-work", "relay/sk-mine"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fresh(t)
			one := provider.Provider{ID: "relay", Name: "Relay #001", Chat: "http://127.0.0.1:1/v1", Key: "sk-mine", Models: []string{"m"}}
			two := one
			two.ID, two.Name, two.Key = "B.AI", "Relay #002", "sk-spare"
			two.Keys = []provider.KeyAccount{{Key: "sk-work"}}
			if err := os.MkdirAll(filepath.Dir(provider.Path()), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(provider.Path(), mustJSON(map[string]any{"providers": []provider.Provider{one, two}}), 0o600); err != nil {
				t.Fatal(err)
			}
			g := provider.Group{Name: "Work", Match: []string{tc.pattern}}
			if tc.account != "" {
				g.Accounts = []string{tc.account}
			}
			if err := provider.SaveGroup(g); err != nil {
				t.Fatal(err)
			}
			check(t, tc.account, tc.keys...)
			if n, err := provider.FoldCopies(); n != 0 || err != nil {
				t.Errorf("folded %d copies: %v", n, err)
			}
			check(t, tc.account, tc.keys...)
		})
	}
}

// A routing group held to some accounts of a provider (duanckham on X: a
// personal GPT account and a company one, a group for each) is served by
// those alone, on every route: chat, responses and messages, streamed or
// not, and count_tokens. The same model through a group without the
// setting is served as before, by the provider's first key.
func TestGroupAccountsHoldEveryRoute(t *testing.T) {
	relay, _ := groupAccountsSetup(t)
	work := "relay/" + provider.KeyID("sk-work")
	if err := provider.SaveGroup(provider.Group{Name: "Work", Members: []string{"relay/m"}, Routing: provider.Ordered, Accounts: []string{work}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{Name: "Mine", Members: []string{"relay/m"}, Routing: provider.Ordered}); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := provider.FindGroup("group/work"); len(g.Accounts) != 1 || g.Accounts[0] != work {
		t.Fatalf("saved accounts %v", g.Accounts)
	}
	h := New().Handler()
	for _, rt := range groupRoutes("group/work") {
		for range 2 {
			relay.reset()
			w := askGroup(h, "", rt[0], rt[1])
			if w.Code != 200 {
				t.Fatalf("%s %s: %d %s", rt[0], rt[1], w.Code, w.Body.String())
			}
			asked := relay.asked()
			if len(asked) == 0 && !strings.HasSuffix(rt[0], "/count_tokens") {
				t.Fatalf("%s %s: no upstream asked", rt[0], rt[1])
			}
			for _, k := range asked {
				if k != "sk-work" {
					t.Fatalf("%s %s: the group spent %s, asked %v", rt[0], rt[1], k, asked)
				}
			}
			if len(asked) > 0 && !strings.HasSuffix(rt[0], "/count_tokens") && !strings.Contains(w.Body.String(), "from sk-work") {
				t.Fatalf("%s %s: answered %s", rt[0], rt[1], w.Body.String())
			}
		}
	}
	// a group without the setting: as before, the provider's first key
	relay.reset()
	if w := askGroup(h, "", "/v1/chat/completions", `{"model":"group/mine","messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-mine") {
		t.Fatalf("an unheld group: %d %s", w.Code, w.Body.String())
	}
	// and the model asked by itself is not held by any group
	relay.reset()
	if w := askGroup(h, "", "/v1/chat/completions", `{"model":"relay/m","messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-mine") {
		t.Fatalf("the bare model: %d %s", w.Code, w.Body.String())
	}
	// the route's left says why the other key was held out, and by whom
	var held *Weighed
	h2 := New()
	relay.reset()
	if w := askGroup(h2.Handler(), "", "/v1/chat/completions", `{"model":"group/work","messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 {
		t.Fatalf("work: %d %s", w.Code, w.Body.String())
	}
	r := h2.trace.routes[len(h2.trace.routes)-1]
	for i := range r.Left {
		if r.Left[i].Held {
			held = &r.Left[i]
		}
	}
	if held == nil || held.HeldBy != "Work" {
		t.Fatalf("route left %+v", r.Left)
	}
}

// A group's allowed account resting or refusing never sends the request
// to an account it excluded: with another member it falls back to that
// member, alone it answers the error a group returns today. A group in
// it holds its own members the same way.
func TestGroupAccountsFallBackWithinTheGroup(t *testing.T) {
	relay, other := groupAccountsSetup(t)
	work := "relay/" + provider.KeyID("sk-work")
	relay.refuse = map[string]bool{"sk-work": true}
	if err := provider.SaveGroup(provider.Group{Name: "Alone", Members: []string{"relay/m"}, Routing: provider.Ordered, Accounts: []string{work}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{Name: "Pair", Members: []string{"relay/m", "other/m"}, Routing: provider.Ordered, Accounts: []string{work}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{Name: "Outer", Members: []string{"group/alone"}, Routing: provider.Ordered}); err != nil {
		t.Fatal(err)
	}
	h := New().Handler()
	chat := func(model string) *httptest.ResponseRecorder {
		return askGroup(h, "", "/v1/chat/completions", `{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
	}
	spent := func(where string) {
		t.Helper()
		for _, k := range relay.asked() {
			if k != "sk-work" {
				t.Fatalf("%s: an excluded account was spent: %v", where, relay.asked())
			}
		}
	}
	// alone: the refusal, twice (the second time the key rests), never
	// the personal key
	for i := range 2 {
		relay.reset()
		w := chat("group/alone")
		if w.Code < 400 {
			t.Fatalf("alone %d: %d %s", i, w.Code, w.Body.String())
		}
		spent("alone")
	}
	// through a group in a group: held the same
	relay.reset()
	if w := chat("group/outer"); w.Code < 400 {
		t.Fatalf("outer: %d %s", w.Code, w.Body.String())
	}
	spent("outer")
	// with another member: that member answers
	noRests()
	relay.reset()
	other.reset()
	if w := chat("group/pair"); w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-other") {
		t.Fatalf("pair: %d %s", w.Code, w.Body.String())
	}
	spent("pair")
	if len(other.asked()) != 1 {
		t.Fatalf("other asked %v", other.asked())
	}
	// the work key back: the pair is served by it, not by other
	relay.refuse = nil
	noRests()
	sticks.Lock()
	sticks.m = map[string]stick{}
	sticks.Unlock()
	relay.reset()
	if w := chat("group/pair"); w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-work") {
		t.Fatalf("pair, work back: %d %s", w.Code, w.Body.String())
	}
}

// A group held to accounts a gateway key may not use is a 403 that names
// the group and its accounts, and reaches no provider; a key and a group
// that share an account are served by it.
func TestGroupAccountsAndAKeysAccounts(t *testing.T) {
	relay, _ := groupAccountsSetup(t)
	work, mine := "relay/"+provider.KeyID("sk-work"), "relay/"+provider.KeyID("sk-mine")
	if err := provider.SaveGroup(provider.Group{Name: "Work", Members: []string{"relay/m"}, Routing: provider.Ordered, Accounts: []string{work}}); err != nil {
		t.Fatal(err)
	}
	keys, secrets := newCaller(t, "Personal")
	if _, err := access.Update("accounts-key", access.Change{Key: keys[0].ID, Accounts: []string{mine}}); err != nil {
		t.Fatal(err)
	}
	h := New().Handler()
	relay.reset()
	w := askGroup(h, secrets[0], "/v1/chat/completions", `{"model":"group/work","messages":[{"role":"user","content":"hi"}]}`)
	var e struct {
		Error struct{ Message, Type string }
	}
	json.Unmarshal(w.Body.Bytes(), &e)
	if w.Code != 403 || !strings.Contains(e.Error.Message, "Work") || !strings.Contains(e.Error.Message, "Routing") {
		t.Fatalf("a key and a group apart: %d %s", w.Code, w.Body.String())
	}
	if len(relay.asked()) != 0 {
		t.Fatalf("held apart, asked %v", relay.asked())
	}
	// both may use the work key
	if _, err := access.Update("accounts-key", access.Change{Key: keys[0].ID, Accounts: []string{mine, work}}); err != nil {
		t.Fatal(err)
	}
	relay.reset()
	if w := askGroup(h, secrets[0], "/v1/chat/completions", `{"model":"group/work","messages":[{"role":"user","content":"hi"}]}`); w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-work") {
		t.Fatalf("a key and a group together: %d %s", w.Code, w.Body.String())
	}
}

// SaveGroup takes an account by its name or id, refuses one the provider
// doesn't have, and a shared group carries no accounts: they are this
// magpie's.
func TestGroupAccountsSaved(t *testing.T) {
	groupAccountsSetup(t)
	if err := provider.SaveGroup(provider.Group{Name: "Bad", Members: []string{"relay/m"}, Accounts: []string{"relay/nobody"}}); err == nil {
		t.Fatal("an account the provider lacks was saved")
	}
	if err := provider.SaveGroup(provider.Group{Name: "Bad", Members: []string{"relay/m"}, Accounts: []string{"nothing"}}); err == nil {
		t.Fatal("an entry with no provider was saved")
	}
	work := "relay/" + provider.KeyID("sk-work")
	if err := provider.SaveGroup(provider.Group{Name: "Work", Members: []string{"relay/m"}, Accounts: []string{work, work}}); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := provider.FindGroup("group/work"); len(g.Accounts) != 1 {
		t.Fatalf("twice saved as %v", g.Accounts)
	}
	text, err := provider.ShareGroup("work")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, provider.KeyID("sk-work")) {
		t.Fatalf("shared with its accounts: %s", text)
	}
	// one shared with accounts in it (by hand, or an older magpie's)
	// is imported without them
	text = strings.Replace(text, `"name":"Work"`, `"name":"Imported","accounts":["`+work+`"]`, 1)
	if !strings.Contains(text, `"accounts"`) {
		t.Fatalf("no accounts put in %s", text)
	}
	if _, err := provider.ImportGroup(text); err != nil {
		t.Fatal(err)
	}
	for _, g := range provider.Groups() {
		if g.Name == "Imported" && len(g.Accounts) != 0 {
			t.Fatalf("imported with accounts %v", g.Accounts)
		}
	}
}

// Two groups in a group with the same model, each held to accounts of
// its own (abcd___1 on Discord: A and B on one provider's model, each
// group's accounts picked apart, the group over them Until used up), are
// two members: once A's accounts are used up, a request goes on to B's.
// Folded into one, the model was asked only where A has it, held to A's
// accounts, and B's were never asked. It holds under every routing, the
// preview names each account under its own group, and two groups held
// to the same accounts are still one member, asked once.
func TestNestedGroupsSameModelOwnAccounts(t *testing.T) {
	relay, _ := groupAccountsSetup(t)
	mine, work := "relay/"+provider.KeyID("sk-mine"), "relay/"+provider.KeyID("sk-work")
	for _, g := range []provider.Group{
		{Name: "A", Members: []string{"relay/m"}, Accounts: []string{mine}},
		{Name: "B", Members: []string{"relay/m"}, Accounts: []string{work}},
		{Name: "C", Members: []string{"relay/m"}, Accounts: []string{mine}},
	} {
		if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	h := New().Handler()
	for _, routing := range []string{provider.Drain, provider.Ordered, "", provider.Rotate, provider.Weighted, provider.LeastUsed, provider.PaceDrain} {
		if err := provider.SaveGroup(provider.Group{ID: "parent", Name: "Parent", Members: []string{"group/a", "group/b"}, Routing: routing}); err != nil {
			t.Fatal(err)
		}
		_, ms, ok := provider.FindGroup("group/parent")
		if !ok || len(ms) != 2 || ms[0].Path[0] != "group/a" || ms[1].Path[0] != "group/b" {
			var paths [][]string
			for _, m := range ms {
				paths = append(paths, m.Path)
			}
			t.Fatalf("%q: members %v, want A's and B's relay/m apart", routing, paths)
		}
		g, _, _ := provider.FindGroup("group/parent")
		// a row's ID is "relay#<the account's id>"
		under := map[string]string{}
		for _, r := range PlanGroup(g).Rows {
			under[strings.Replace(r.ID, "#", "/", 1)] = r.Member
		}
		if len(under) != 2 || under[mine] != "group/a" || under[work] != "group/b" {
			t.Fatalf("%q: the preview has %v, want %s under group/a and %s under group/b", routing, under, mine, work)
		}
		// A's one account used up: B's answers
		relay.refuse = map[string]bool{"sk-mine": true}
		noRests()
		sticks.Lock()
		sticks.m = map[string]stick{}
		sticks.Unlock()
		relay.reset()
		w := askGroup(h, "", "/v1/chat/completions", `{"model":"group/parent","messages":[{"role":"user","content":"hi"}]}`)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "from sk-work") {
			t.Fatalf("%q: A used up: %d %s (asked %v)", routing, w.Code, w.Body.String(), relay.asked())
		}
	}
	// B's account at the spend cap set on it: the preview leaves it out
	// under B, the group it is reached through, not under A
	st := settings.Load()
	st.ModelPrices = map[string]settings.ModelPrice{"relay/m": {Input: new(1.0), Output: new(1.0), CacheRead: new(0.0), CacheWrite: new(0.0)}}
	if err := settings.Save(st); err != nil {
		t.Fatal(err)
	}
	rp, err := provider.Find("relay")
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	rp.KeySpendCaps = map[string]provider.SpendCap{provider.KeyID("sk-work"): {USD: 1, Period: provider.SpendTotal, Since: since}}
	if err := provider.Save(*rp); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{Time: time.Now().Add(-time.Minute), Agent: "codex", Provider: "relay", Model: "m", ProviderKeyID: provider.KeyID("sk-work"), Input: 2e6, Status: 200})
	noRests()
	g, _, _ := provider.FindGroup("group/parent")
	plan := PlanGroup(g)
	out := map[string]string{}
	for _, r := range plan.Out {
		out[strings.Replace(r.ID, "#", "/", 1)] = r.Member
	}
	if out[work] != "group/b" {
		t.Fatalf("B's account at its cap is out under %q, want group/b (out %v, rows %d)", out[work], out, len(plan.Rows))
	}
	// the same accounts through two groups: one member, its second place
	// kept with it
	if err := provider.SaveGroup(provider.Group{ID: "same", Name: "Same", Members: []string{"group/a", "group/c"}, Routing: provider.Ordered}); err != nil {
		t.Fatal(err)
	}
	if _, ms, _ := provider.FindGroup("group/same"); len(ms) != 1 || len(ms[0].Also) != 1 || ms[0].Also[0].Path[0] != "group/c" {
		t.Fatalf("the same accounts twice: %d members, want one with C's place in Also", len(ms))
	}
}

// A group held to some accounts of a provider previews only those accounts
// under Advanced → Routing (abcd___1 on Discord): PlanGroup has no live
// request carrying heldByGroup, so top-level Group.Accounts must hold in
// planGroupAs, across every routing, without leaking excluded accounts into
// Rows or Out, and intersecting with a nested group's own hold.
func TestPlanGroupHoldsToOwnAccounts(t *testing.T) {
	groupAccountsSetup(t)
	mine, work := "relay/"+provider.KeyID("sk-mine"), "relay/"+provider.KeyID("sk-work")
	for _, routing := range []string{"", provider.Ordered, provider.Drain, provider.Rotate, provider.Weighted} {
		g := provider.Group{ID: "own-" + routing, Name: "A", Members: []string{"relay/m"}, Routing: routing, Accounts: []string{mine}}
		plan := PlanGroup(g)
		if len(plan.Rows) != 1 || strings.Replace(plan.Rows[0].ID, "#", "/", 1) != mine {
			t.Fatalf("%q: rows %+v, want only %s", routing, plan.Rows, mine)
		}
		if len(plan.Out) != 0 {
			t.Fatalf("%q: excluded account leaked into Out: %+v", routing, plan.Out)
		}
	}
	// an excluded account at a spend cap stays omitted from Out too, while
	// the group's own capped account still shows in Out
	st := settings.Load()
	st.ModelPrices = map[string]settings.ModelPrice{"relay/m": {Input: new(1.0), Output: new(1.0), CacheRead: new(0.0), CacheWrite: new(0.0)}}
	if err := settings.Save(st); err != nil {
		t.Fatal(err)
	}
	rp, err := provider.Find("relay")
	if err != nil {
		t.Fatal(err)
	}
	since := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	rp.KeySpendCaps = map[string]provider.SpendCap{provider.KeyID("sk-work"): {USD: 1, Period: provider.SpendTotal, Since: since}}
	if err := provider.Save(*rp); err != nil {
		t.Fatal(err)
	}
	usage.Append(usage.Record{Time: time.Now().Add(-time.Minute), Agent: "codex", Provider: "relay", Model: "m", ProviderKeyID: provider.KeyID("sk-work"), Input: 2e6, Status: 200})
	plan := PlanGroup(provider.Group{ID: "a", Name: "A", Members: []string{"relay/m"}, Accounts: []string{mine}})
	if len(plan.Rows) != 1 || strings.Replace(plan.Rows[0].ID, "#", "/", 1) != mine || len(plan.Out) != 0 {
		t.Fatalf("capped excluded account: rows %+v out %+v, want only %s in rows", plan.Rows, plan.Out, mine)
	}
	// outer Group.Accounts intersects with a nested group's Accounts
	if err := provider.SaveGroup(provider.Group{ID: "sub", Name: "Sub", Members: []string{"relay/m"}, Accounts: []string{work}}); err != nil {
		t.Fatal(err)
	}
	both := PlanGroup(provider.Group{ID: "outer", Name: "Outer", Members: []string{"group/sub"}, Accounts: []string{mine}})
	if len(both.Rows) != 0 || len(both.Out) != 0 {
		t.Fatalf("disjoint outer/inner accounts: rows %+v out %+v, want empty", both.Rows, both.Out)
	}
}
