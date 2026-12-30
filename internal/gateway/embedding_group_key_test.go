package gateway

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/budget"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// The group's model is on the embedding list, outside the chat picks.
func listedLibrary(t *testing.T) (*Server, *library) {
	t.Helper()
	s, l := shelved(t)
	p, err := provider.Find("lib")
	if err != nil {
		t.Fatal(err)
	}
	p.Models = []string{"chat-model"}
	if err := provider.Save(*p); err != nil {
		t.Fatal(err)
	}
	if err := catalog.SaveLive(p.ID, p.Chat, []catalog.Model{{ID: "embed-1", Serves: catalog.ServesEmbedding}}); err != nil {
		t.Fatal(err)
	}
	return s, l
}

// #11793: adding a group for one key must not take another key's
// embedding model of that name away, whether one provider serves it or two.
func TestBareEmbeddingKeepsTheKeysModel(t *testing.T) {
	const path = "/v1/embeddings"
	const id = "bge-m3"
	const group = "group/" + id
	const auto = "group/auto-embedding:" + id
	for _, tc := range []struct {
		name      string
		models    []string
		wantGroup string
	}{
		{"direct", []string{"one/bge-m3"}, ""},
		{"select none", []string{"one/bge-m3"}, ""},
		{"automatic", []string{"one/bge-m3", "two/bge-m3"}, auto},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, manual := listedLibrary(t)
			other := &library{}
			up := httptest.NewServer(other)
			t.Cleanup(up.Close)
			for _, ref := range tc.models {
				pid, _, _ := strings.Cut(ref, "/")
				p := provider.Provider{ID: pid, Name: pid, Chat: up.URL + "/v1", Key: "key", NoModels: tc.name == "select none"}
				p.Keys = []provider.KeyAccount{{Key: "elsewhere", Off: true}}
				if err := provider.Save(p); err != nil {
					t.Fatal(err)
				}
				if err := catalog.SaveLive(pid, p.Chat, []catalog.Model{{ID: id, Serves: catalog.ServesEmbedding}}); err != nil {
					t.Fatal(err)
				}
			}
			keys, secrets := newCaller(t, "Other", "Capped")
			if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: tc.models}); err != nil {
				t.Fatal(err)
			}
			h := s.Handler()
			ask := func() {
				t.Helper()
				before := s.Trace(context.Background(), 0, 0).Seq
				n := len(other.got(path))
				w := keyCall(h, secrets[0], path, `{"model":"bge-m3","input":"hi"}`)
				sent := other.got(path)[n:]
				if w.Code != 200 || len(sent) != 1 || !strings.Contains(sent[0], `"model":"bge-m3"`) || len(manual.got(path)) != 0 {
					t.Fatalf("bare id: %d %s, sent %v, group got %v", w.Code, w.Body.String(), sent, manual.got(path))
				}
				routes := s.Trace(context.Background(), before, 0).Routes
				if len(routes) != 1 || routes[0].Model != id || routes[0].CallerKey != keys[0].ID {
					t.Fatalf("missing route for %s and its key", id)
				}
				var got string
				if g := routes[0].Group; g != nil {
					got = "group/" + g.ID
				}
				if got != tc.wantGroup {
					t.Errorf("routed through %q, want %q", got, tc.wantGroup)
				}
			}
			ask()
			g := provider.Group{ID: id, Members: []string{"lib/embed-1"}}
			if err := provider.SaveGroup(g); err != nil {
				t.Fatal(err)
			}
			if w := keyCall(h, secrets[0], path, `{"model":"group/bge-m3","input":"hi"}`); w.Code != 403 {
				t.Fatal(w.Code, w.Body.String())
			}
			ask()

			// A group bound to a different key also leaves this route
			// alone. Its account list cannot restrict the other route.
			g.Keys = []string{keys[1].ID}
			g.Accounts = []string{"one/" + provider.KeyID("elsewhere")}
			if err := provider.SaveGroup(g); err != nil {
				t.Fatal(err)
			}
			if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: append([]string{group}, tc.models...)}); err != nil {
				t.Fatal(err)
			}
			ask()

			// A key given both gets the group. Spending the limit on
			// its only member must not switch the key to another model.
			budget.Forget()
			t.Cleanup(budget.Forget)
			pinLimitClock(t)
			if _, err := access.Update("models-key", access.Change{Key: keys[1].ID, Models: append([]string{group}, tc.models...)}); err != nil {
				t.Fatal(err)
			}
			setLimit(t, keys[1].ID, &access.Limit{Period: "day", Tokens: 5, Models: []string{"lib/embed-1"}})
			body := `{"model":"bge-m3","input":"hi"}`
			if w := keyCall(h, secrets[1], path, body); w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			spentSaid(t, keyCall(h, secrets[1], path, body), "lib/embed-1")
			if sent := manual.got(path); len(sent) != 1 || !strings.Contains(sent[0], `"model":"embed-1"`) || len(other.got(path)) != 3 {
				t.Fatalf("group got %v, other got %v", sent, other.got(path))
			}
			if err := provider.DisableModels(tc.models...); err != nil {
				t.Fatal(err)
			}
			if w := keyCall(h, secrets[0], path, body); w.Code != 403 || len(other.got(path)) != 3 || len(manual.got(path)) != 1 {
				t.Fatalf("disabled alternative: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// An accounts-only key may use a group only if given every member's
// provider. Filtering out the chat member first would grant it the group.
func TestBareEmbeddingChecksTheWholeGroup(t *testing.T) {
	s, l := listedLibrary(t)
	chat := &library{}
	up := httptest.NewServer(chat)
	t.Cleanup(up.Close)
	if err := provider.Save(provider.Provider{ID: "talk", Name: "Talk", Chat: up.URL + "/v1", Key: "key", Models: []string{"chat-model", "vectors", "rerank-1"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(provider.Group{ID: "vectors", Members: []string{"talk/chat-model", "lib/embed-1"}, Routing: provider.Ordered}); err != nil {
		t.Fatal(err)
	}
	keys, secrets := newCaller(t, "Restricted")
	lib := "lib/" + provider.KeyID("key")
	h := s.Handler()
	allow := func(accounts ...string) {
		t.Helper()
		if _, err := access.Update("accounts-key", access.Change{Key: keys[0].ID, Accounts: accounts}); err != nil {
			t.Fatal(err)
		}
	}
	allow(lib)
	for _, id := range []string{"group/vectors", "vectors"} {
		w := keyCall(h, secrets[0], "/v1/embeddings", `{"model":"`+id+`","input":"hi"}`)
		if w.Code != 403 || len(l.got("/v1/embeddings")) != 0 {
			t.Errorf("%s: %d %s", id, w.Code, w.Body.String())
		}
	}
	allow(lib, "talk/"+provider.KeyID("key"))
	if w := keyCall(h, secrets[0], "/v1/embeddings", `{"model":"vectors","input":"hi"}`); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}

	// A bare name Resolve knows as a chat or rerank model alone is
	// no alternative for a key without the embedding group.
	if err := provider.SaveGroup(provider.Group{ID: "rerank-1", Members: []string{"lib/embed-1"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: []string{"talk/*"}}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"vectors", "rerank-1"} {
		if w := keyCall(h, secrets[0], "/v1/embeddings", `{"model":"`+id+`","input":"hi"}`); w.Code != 403 {
			t.Errorf("%s: %d %s", id, w.Code, w.Body.String())
		}
	}
	if len(l.got("/v1/embeddings")) != 1 || len(chat.got("/v1/embeddings")) != 0 {
		t.Fatalf("lib got %v, talk got %v", l.got("/v1/embeddings"), chat.got("/v1/embeddings"))
	}
}

// The key names the model by its local id. Which API it serves goes by
// the model the vendor will be asked for, even with the list off.
func TestBareEmbeddingRenamedModel(t *testing.T) {
	const path = "/v1/embeddings"
	for _, tc := range []struct {
		own, local, serves string
		listed, embeds     bool
	}{
		{"embed-1", "vectors", "", false, true},
		{"chat-model", "bge-m3", "", false, false},
		{"rerank-1", "bge-m3", "", false, false},
		{"opaque", "vectors", catalog.ServesEmbedding, true, true},
		{"chat-listed", "bge-m3", "", true, false},
		{"rank-listed", "bge-m3", catalog.ServesRerank, true, false},
	} {
		t.Run(tc.own, func(t *testing.T) {
			s, manual := listedLibrary(t)
			shop := &library{}
			up := httptest.NewServer(shop)
			t.Cleanup(up.Close)
			p := provider.Provider{ID: "shop", Name: "Shop", Chat: up.URL + "/v1", Key: "key", Models: []string{tc.own}, ListOff: !tc.listed}
			if err := provider.Save(p); err != nil {
				t.Fatal(err)
			}
			if tc.listed {
				if err := catalog.SaveLive(p.ID, p.Chat, []catalog.Model{{ID: tc.own, Serves: tc.serves}}); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := provider.SetModelID("shop/"+tc.own, tc.local); err != nil {
				t.Fatal(err)
			}
			keys, secrets := newCaller(t, "Capped")
			ref := "shop/" + tc.local
			if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: []string{ref}}); err != nil {
				t.Fatal(err)
			}
			if tc.embeds {
				budget.Forget()
				t.Cleanup(budget.Forget)
				pinLimitClock(t)
				setLimit(t, keys[0].ID, &access.Limit{Period: "day", Tokens: 10, Models: []string{ref}})
			}
			h := s.Handler()
			ask := func(id string) *httptest.ResponseRecorder {
				return keyCall(h, secrets[0], path, `{"model":"`+id+`","input":"hi"}`)
			}
			before := ask(tc.local)
			n := len(shop.got(path))
			t.Logf("without group: %d, shop got %v", before.Code, shop.got(path))
			if tc.embeds && (before.Code != 200 || n != 1 || !strings.Contains(shop.got(path)[0], `"model":"`+tc.own+`"`)) {
				t.Fatal(before.Code, before.Body.String())
			}
			if err := provider.SaveGroup(provider.Group{ID: tc.local, Members: []string{"lib/embed-1"}}); err != nil {
				t.Fatal(err)
			}
			if w := ask("group/" + tc.local); w.Code != 403 {
				t.Fatal(w.Code, w.Body.String())
			}
			w := ask(tc.local)
			sent := shop.got(path)[n:]
			t.Logf("with group: %d, shop got %v", w.Code, sent)
			if tc.embeds {
				if w.Code != 200 || len(sent) != 1 || !strings.Contains(sent[0], `"model":"`+tc.own+`"`) {
					t.Fatalf("renamed embedding: %d %s, sent %v", w.Code, w.Body.String(), sent)
				}
				spentSaid(t, ask(tc.local), ref)
				if len(shop.got(path)) != n+1 {
					t.Fatal("spent model asked again")
				}
			} else if w.Code != 403 || len(sent) != 0 {
				t.Errorf("wrong kind: %d %s, sent %v", w.Code, w.Body.String(), sent)
			}
			if sent := manual.got(path); len(sent) != 0 {
				t.Errorf("group got %v", sent)
			}
		})
	}
}

// A key given only the chat account cannot use the mixed group. The
// chat model's spent limit has nothing to do with the refusal.
func TestBareEmbeddingDeniedMixedGroup(t *testing.T) {
	s, l := listedLibrary(t)
	budget.Forget()
	t.Cleanup(budget.Forget)
	pinLimitClock(t)
	talk := &fake{t: t, ctype: "application/json", reply: usedReply("talk")}
	up := httptest.NewServer(talk)
	t.Cleanup(up.Close)
	if err := provider.Save(provider.Provider{ID: "talk", Name: "Talk", Chat: up.URL + "/v1", Key: "key", Models: []string{"chat-model"}}); err != nil {
		t.Fatal(err)
	}
	keys, secrets := newCaller(t, "Capped", "Other")
	if _, err := access.Update("accounts-key", access.Change{Key: keys[0].ID, Accounts: []string{"talk/" + provider.KeyID("key")}}); err != nil {
		t.Fatal(err)
	}
	setLimit(t, keys[0].ID, &access.Limit{Period: "day", Tokens: 350, Models: []string{"talk/chat-model"}})
	h := s.Handler()
	chat := func() *httptest.ResponseRecorder {
		return keyCall(h, secrets[0], "/v1/chat/completions", `{"model":"talk/chat-model","messages":[{"role":"user","content":"hi"}]}`)
	}
	if w := chat(); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	spentSaid(t, chat(), "talk/chat-model")
	ask := func(id string) *httptest.ResponseRecorder {
		w := keyCall(h, secrets[0], "/v1/embeddings", `{"model":"`+id+`","input":"hi"}`)
		t.Logf("%s: %d, retry %q", id, w.Code, w.Header().Get("Retry-After"))
		return w
	}
	g := provider.Group{ID: "mixed-vec", Members: []string{"talk/chat-model", "lib/embed-1"}}
	if w := ask(g.ID); w.Code != 404 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, bound := range []bool{false, true} {
		if bound {
			g.Keys = []string{keys[1].ID}
		}
		if err := provider.SaveGroup(g); err != nil {
			t.Fatal(err)
		}
		if w := ask(g.Ref()); w.Code != 403 && w.Code != 429 {
			t.Fatalf("explicit group: %d %s", w.Code, w.Body.String())
		}
		w := ask(g.ID)
		if w.Code != 403 || w.Header().Get("Retry-After") != "" || strings.Contains(w.Body.String(), "bound to other gateway keys") != bound {
			t.Errorf("bound %t: %d %s", bound, w.Code, w.Body.String())
		}
	}
	if talk.calls != 1 || len(l.got("/v1/embeddings")) != 0 {
		t.Fatalf("talk got %d calls, lib got %v", talk.calls, l.got("/v1/embeddings"))
	}
}
