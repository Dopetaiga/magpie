package gateway

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/access"
	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/usage"
)

// Both direct routes should give the same reason as serve (#9249).
func checkUnticked(t *testing.T, rec *httptest.ResponseRecorder, id string) {
	t.Helper()
	pid, model, _ := strings.Cut(id, "/")
	p, err := provider.Find(pid)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Code != 403 || topGet(rec.Body.Bytes(), "error").Get("type").String() != "permission_error" ||
		errorMessage(t, rec.Body.String()) != untickedError(id, *p, model) {
		t.Errorf("%s: %d %s", id, rec.Code, rec.Body)
	}
}

func TestUntickedNativeConversations(t *testing.T) {
	fresh(t)
	up := newVendorAPI(t)
	base := up.URL + "/api/v3"
	if err := catalog.SaveLive("a", base, []catalog.Model{{ID: "m1"}, {ID: "m5"}}); err != nil {
		t.Fatal(err)
	}
	saveVendor(t, provider.Provider{ID: "a", Name: "A", Key: "ka", Models: []string{"m1"}, Chat: base})
	s := New()
	h := lanGuard(s.Handler())
	const body = `{"model":"m5","messages":[{"role":"user","content":"keep this private"}]}`
	const root = "http://127.0.0.1:3425" + NativePath + "a/"
	const local = "127.0.0.1:50000"
	paths := []string{"chat/completions", "api/v3/chat/completions", "responses", "v1/responses/compact", "messages", "v1/messages/count_tokens"}
	for _, path := range paths {
		rec := nativeDo(h, "POST", root+path, local, body)
		checkUnticked(t, rec, "a/m5")
	}
	if got := up.asked(); len(got) != 0 {
		t.Fatalf("sent unticked to the vendor: %+v", got)
	}
	// As for a disabled model, one local call per refusal and no spend.
	if err := provider.DisableModels("a/m5"); err != nil {
		t.Fatal(err)
	}
	rec := nativeDo(h, "POST", root+"responses", local, body)
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "is disabled in magpie") {
		t.Fatalf("disabled: %d %s", rec.Code, rec.Body)
	}
	calls := s.Recent()
	if rows := usage.Load(time.Time{}); len(calls) != len(paths)+1 || len(rows) != 0 || len(up.asked()) != 0 {
		t.Fatalf("calls %d, usage %+v, upstream %+v", len(calls), rows, up.asked())
	}
	for _, c := range calls {
		if !c.refused || c.Status != 403 || c.Provider != "a" || c.Model != "m5" || c.RequestBody != "" || c.Usage.Input != 0 || c.Usage.Output != 0 {
			t.Fatalf("local refusal: %+v", c)
		}
	}
	if err := provider.SetDisabledModels(nil); err != nil {
		t.Fatal(err)
	}
	if err := provider.SetModels("a", []string{"m1", "m5"}); err != nil {
		t.Fatal(err)
	}
	rec = nativeDo(h, "POST", root+"api/v3/chat/completions", local, body)
	if got := up.asked(); rec.Code != 201 || len(got) != 1 || got[0].uri != "/api/v3/chat/completions" || got[0].body != body {
		t.Fatalf("ticked again: %d, vendor saw %+v", rec.Code, got)
	}
}

// Give the sign-in and any spares the same list, and keep the OpenAI API,
// ChatGPT turns, compactions and model lists apart by their paths.
func codexWithPicks(t *testing.T, spares ...string) *vendorAPI {
	t.Helper()
	codexSignedIn(t, spares...)
	list := codexPlanList(false)
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), ".codex", "models_cache.json"), []byte(list), 0o600); err != nil {
		t.Fatal(err)
	}
	provider.ForgetAccounts()
	up := newVendorAPI(t)
	up.answer = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		switch r.URL.Path {
		case CodexPath + "/models":
			io.WriteString(w, list)
		case CodexPath + "/responses/compact", "/v1/responses/compact":
			io.WriteString(w, `{"output":[{"type":"compaction","encrypted_content":"gAAAAAx"}]}`)
		case CodexPath + "/responses", "/v1/responses":
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, sse(
				`data: {"type":"response.created","response":{"id":"r1","model":"`+modelOf(body)+`"}}`,
				`data: {"type":"response.output_text.delta","delta":"on it"}`,
				`data: {"type":"response.completed","response":{"id":"r1","usage":{"input_tokens":7,"output_tokens":1}}}`))
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(404)
		}
		return true
	}
	chat, api := provider.CodexBase, codexAPIBase
	provider.CodexBase, codexAPIBase = up.URL+CodexPath, up.URL+"/v1"
	t.Cleanup(func() { provider.CodexBase, codexAPIBase = chat, api })
	forgetCodexLists(t)
	if err := provider.SetModels("codex", []string{"gpt-6-astra"}); err != nil {
		t.Fatal(err)
	}
	return up
}

func TestUntickedCodexTurns(t *testing.T) {
	for _, c := range []struct {
		name, model string
		spares      []string
		routed      bool
	}{
		{"sign-in", "gpt-5.5", nil, false},
		{"spare", "gpt-5.5", []string{"spare@example.com"}, true},
		{"prefixed", "codex/gpt-5.5", nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := codexWithPicks(t, c.spares...)
			s := New()
			rec := codexAsks(s, c.model, "", leadAsk)
			checkUnticked(t, rec, "codex/gpt-5.5")
			if got := up.asked(); len(got) != 0 {
				t.Fatalf("sent unticked: %+v", got)
			}
			rows, calls := usage.Load(time.Time{}), s.Recent()
			if c.routed {
				if len(calls) != 1 || !calls[0].refused || calls[0].Error != "model unticked" || len(rows) != 1 ||
					!rows[0].Rejected || rows[0].Status != 403 || rows[0].UpBytes != 0 ||
					rows[0].Input != 0 || rows[0].Output != 0 || rows[0].OwnCost != nil {
					t.Fatalf("routed: calls %+v, usage %+v", calls, rows)
				}
			} else if len(calls) != 0 || len(rows) != 0 {
				t.Fatalf("direct: calls %+v, usage %+v", calls, rows)
			}
			if err := provider.SetModels("codex", []string{"gpt-6-astra", "gpt-5.5"}); err != nil {
				t.Fatal(err)
			}
			rec = codexAsks(s, c.model, "", leadAsk)
			if got := up.asked(); rec.Code != 200 || len(got) != 1 || got[0].uri != CodexPath+"/responses" || modelOf([]byte(got[0].body)) != "gpt-5.5" {
				t.Fatalf("ticked again: %d %s, upstream %+v", rec.Code, rec.Body, got)
			}
		})
	}
}

const codexTurnURL = "http://127.0.0.1:3425" + CodexPath + "/responses"
const codexCompactURL = codexTurnURL + "/compact"
const compactUnticked = `{"model":"gpt-5.5","input":[` + workerAsk + `]}`

func TestUntickedCodexCompact(t *testing.T) {
	for _, account := range []string{"acct-1", "acct-2"} {
		t.Run(account, func(t *testing.T) {
			up := codexWithPicks(t, "spare@example.com")
			if account == "acct-2" {
				if err := provider.SetLoginOn("codex", "me@example.com", false); err != nil {
					t.Fatal(err)
				}
			}
			s := New()
			h := lanGuard(s.Handler())
			compact := func() *httptest.ResponseRecorder {
				return nativeDo(h, "POST", codexCompactURL, "127.0.0.1:50000", compactUnticked, "Authorization", "Bearer chatgpt-token", "chatgpt-account-id", "acct-1")
			}
			checkUnticked(t, compact(), "codex/gpt-5.5")
			if got := up.asked(); len(got) != 0 || len(s.Recent()) != 0 || len(usage.Load(time.Time{})) != 0 {
				t.Fatalf("refused compact: upstream %+v, calls %+v, usage %+v", got, s.Recent(), usage.Load(time.Time{}))
			}
			if err := provider.SetModels("codex", []string{"gpt-5.5"}); err != nil {
				t.Fatal(err)
			}
			rec := compact()
			if got := up.asked(); rec.Code != 200 || len(got) != 1 || got[0].uri != CodexPath+"/responses/compact" || got[0].header.Get("chatgpt-account-id") != account {
				t.Fatalf("ticked again: %d %s, upstream %+v", rec.Code, rec.Body, got)
			}
		})
	}
}

func TestUntickedCodexCompactKey(t *testing.T) {
	up := codexWithPicks(t, "spare@example.com")
	saveVendor(t, provider.Provider{ID: "other", Name: "Other", Key: "ko", Chat: up.URL + "/v1", Models: []string{"gpt-5.5"}})
	keys, secrets := newCaller(t, "Held")
	if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: []string{"other/gpt-5.5"}}); err != nil {
		t.Fatal(err)
	}
	h := nativeServe(t)
	rec := nativeDo(h, "POST", codexCompactURL, "127.0.0.1:50000", compactUnticked, "Authorization", "Bearer "+secrets[0])
	if rec.Code != 403 || len(up.asked()) != 0 {
		t.Fatalf("held key: %d %s, upstream %+v", rec.Code, rec.Body, up.asked())
	}
	msg := errorMessage(t, rec.Body.String())
	if !strings.HasPrefix(msg, `magpie knows no model "codex/gpt-5.5"`) || !strings.Contains(msg, "other/gpt-5.5") || strings.Contains(msg, "ticked") || strings.Contains(msg, "gpt-6-astra") {
		t.Fatalf("held key told %q", msg)
	}
	// An account restriction is judged before the model pick.
	if _, err := access.Update("accounts-key", access.Change{Key: keys[0].ID, Accounts: []string{"codex/spare@example.com"}}); err != nil {
		t.Fatal(err)
	}
	rec = nativeDo(h, "POST", codexCompactURL, "127.0.0.1:50000", compactUnticked, "Authorization", "Bearer "+secrets[0])
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "may not use") || len(up.asked()) != 0 {
		t.Fatalf("account held: %d %s, upstream %+v", rec.Code, rec.Body, up.asked())
	}
}

// A key held to the lead sees the name Codex sent on resume. The turn
// goes through serve even with one account, the compact stays direct.
func TestUntickedCodexResumeKey(t *testing.T) {
	for _, c := range []struct {
		name   string
		spares []string
	}{
		{"sign-in", nil},
		{"spare", []string{"spare@example.com"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := codexWithPicks(t, c.spares...)
			s := New()
			const lead, spawn = "gpt-6-astra", "gpt-5.5"
			if err := provider.SetModels("codex", []string{lead, spawn}); err != nil {
				t.Fatal(err)
			}
			if rec := codexThreadAsks(s, lead, "root-1", ""); rec.Code != 200 {
				t.Fatalf("lead: %d %s", rec.Code, rec.Body)
			}
			if rec := codexThreadAsks(s, spawn, "worker-1", "root-1"); rec.Code != 200 {
				t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
			}
			if err := provider.SetModels("codex", []string{lead}); err != nil {
				t.Fatal(err)
			}
			keys, secrets := newCaller(t, "Lead", "Worker")
			for i, model := range []string{lead, spawn} {
				if _, err := access.Update("models-key", access.Change{Key: keys[i].ID, Models: []string{"codex/" + model}}); err != nil {
					t.Fatal(err)
				}
			}
			h := lanGuard(s.Handler())
			body := `{"model":"` + lead + `","input":[` + workerAsk + `]}`
			n := len(up.asked())
			for _, url := range []string{codexTurnURL, codexCompactURL} {
				resume := func(secret string) *httptest.ResponseRecorder {
					return nativeDo(h, "POST", url, "127.0.0.1:50000", body,
						"Authorization", "Bearer "+secret, "User-Agent", "codex_cli_rs/0.162.1 (Mac OS 26.2.0; arm64)",
						"session_id", "root-1", "x-openai-subagent", "collab_spawn", "x-codex-parent-thread-id", "root-1",
						"x-codex-turn-metadata", `{"session_id":"root-1","thread_id":"worker-1","parent_thread_id":"root-1"}`)
				}
				calls, rows := len(s.Recent()), len(usage.Load(time.Time{}))
				for range 2 {
					rec := resume(secrets[0])
					got := rec.Body.String()
					if rec.Code != 403 || !strings.HasPrefix(errorMessage(t, got), `magpie knows no model "gpt-6-astra"`) ||
						strings.Contains(got, spawn) || strings.Contains(got, "ticked") {
						t.Errorf("%s: key given the lead: %d %s", url, rec.Code, got)
					}
				}
				checkUnticked(t, resume(secrets[1]), "codex/"+spawn)
				want := 0
				if url == codexTurnURL {
					want = 3
				}
				sent, recorded, added := len(up.asked())-n, len(s.Recent())-calls, len(usage.Load(time.Time{}))-rows
				if sent != 0 || recorded != want || added != want {
					t.Fatalf("%s: upstream %d, calls %d, usage rows %d", url, sent, recorded, added)
				}
			}
		})
	}
}

// Codex can name the lead on a compact while the thread remembers a
// different model. Only a key that may see that model gets its details.
func TestUntickedNativeResumeMessage(t *testing.T) {
	fresh(t)
	p := provider.Provider{ID: "a", Name: "Private vendor", Key: "ka", Chat: "https://a.invalid/v1", Models: []string{"lead"}}
	if err := catalog.SaveLive(p.ID, p.Chat, []catalog.Model{{ID: "lead"}, {ID: "worker"}}); err != nil {
		t.Fatal(err)
	}
	saveVendor(t, p)
	who := access.Identity{KeyID: "held", Models: []string{"a/lead"}}
	r := (&http.Request{}).WithContext(access.WithIdentity(t.Context(), who))
	// serve separates an effort from the restored id before the refusal.
	const target = "a/worker:high"
	id, _ := askedAt(target)
	turn := withCodexResume(r, "lead", target)
	if got := toldOff(turn, id, "private"); got != unknownModel(r, "lead", "") {
		t.Errorf("restored with effort: %q", got)
	}
	if got := toldOff(turn, "a/other", "private"); got != unknownModel(r, "a/other", "") {
		t.Errorf("unrelated target: %q", got)
	}
	r = withCodexResume(r, "lead", "a/worker")
	msg, off := nativeUnticked(r, p.ID, "worker")
	if !off || msg != unknownModel(r, "lead", "") || strings.Contains(msg, "worker") || strings.Contains(msg, p.Name) || strings.Contains(msg, "ticked") {
		t.Errorf("key given the lead: off=%v, %q", off, msg)
	}
	who.Models = []string{"a/worker"}
	r = r.WithContext(access.WithIdentity(r.Context(), who))
	msg, off = nativeUnticked(r, p.ID, "worker")
	if !off || msg != untickedError("a/worker", p, "worker") {
		t.Errorf("key given the worker: off=%v, %q", off, msg)
	}
}

func TestUntickedCodexCompactChecksWriterFirst(t *testing.T) {
	up := codexWithPicks(t, "spare@example.com")
	nativeOn(t, "codex")
	if err := provider.SetAccountCap("codex", "spare@example.com", 90); err != nil {
		t.Fatal(err)
	}
	capUsage(t, map[string]float64{"spare@example.com": 95})
	h := nativeServe(t)
	prefixed := strings.Replace(compactUnticked, "gpt-5.5", "codex/gpt-5.5", 1)
	if rec := nativeDo(h, "POST", codexCompactURL, "127.0.0.1:50000", prefixed); rec.Code != 400 || !strings.Contains(rec.Body.String(), "not supported") {
		t.Fatalf("prefixed compact: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		user string
		code int
		why  string
	}{
		{"gone@example.com", 400, "no longer signed in"},
		{"spare@example.com", 429, "90% cap"},
	} {
		wroteCheckpoint("gAAAAB-sealed", sealedBy(c.user))
		body := `{"model":"gpt-5.5","input":[{"type":"compaction","encrypted_content":"gAAAAB-sealed"}]}`
		rec := nativeDo(h, "POST", codexCompactURL, "127.0.0.1:50000", body, "Authorization", "Bearer chatgpt-token")
		if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.why) || len(up.asked()) != 0 {
			t.Fatalf("%s: %d %s, upstream %+v", c.user, rec.Code, rec.Body, up.asked())
		}
	}
}

// A vendor uses the same slug for other jobs too. Only a conversation POST
// with a model we could already read is subject to its chat picks.
func TestUntickedNativeLeavesOtherRequests(t *testing.T) {
	fresh(t)
	up := newVendorAPI(t)
	base := up.URL + "/api/v3"
	was := isArk
	isArk = func(p provider.Provider) bool { return p.ID == "ark" }
	t.Cleanup(func() { isArk = was })
	for _, id := range []string{"ark", "other"} {
		if err := catalog.SaveLive(id, base, []catalog.Model{{ID: "m1"}, {ID: "m5"}}); err != nil {
			t.Fatal(err)
		}
		saveVendor(t, provider.Provider{ID: id, Name: id, Key: id, Chat: base})
	}
	if err := provider.SetModels("ark", []string{"m1"}); err != nil {
		t.Fatal(err)
	}
	const body = `{"model":"m5"}`
	const root = "http://127.0.0.1:3425" + NativePath
	const local = "127.0.0.1:50000"
	h := nativeServe(t)
	checkUnticked(t, nativeDo(h, "POST", root+"ark/api/v3/chat/completions", local, body), "ark/m5")
	keys, secrets := newCaller(t, "Held")
	if _, err := access.Update("models-key", access.Change{Key: keys[0].ID, Models: []string{"other/m5"}}); err != nil {
		t.Fatal(err)
	}
	rec := nativeDo(h, "POST", root+"ark/responses", local, body, "Authorization", "Bearer "+secrets[0])
	if rec.Code != 403 || !strings.Contains(rec.Body.String(), "is held to") || len(up.asked()) != 0 {
		t.Fatalf("held: %d %s, upstream %+v", rec.Code, rec.Body, up.asked())
	}
	for _, c := range []struct{ method, path, body string }{
		{"POST", "other/chat/completions", body},
		{"POST", "ark/v1/responses", `{"model":"not-listed"}`},
		{"POST", "ark/v1/messages", `{"payload":{"model":"m5"}}`},
		{"POST", "ark/messages", `{"model":["m5"]}`},
		{"POST", "ark/messages", `{"model":"m5"`},
		{"POST", "ark/v1/files", body},
		{"POST", "ark/v1/images/generations", body},
		{"POST", "ark/images/generations", body},
		{"POST", "ark/contents/generations/tasks", body},
		{"POST", "ark/v1/mychat/completions", body},
		{"POST", "ark/v1/myresponses", body},
		{"POST", "ark/v1/responses/compact/jobs", body},
		{"POST", "ark/v1/mymessages/count_tokens", body},
		{"PATCH", "ark/v1/messages", body},
	} {
		n := len(up.asked())
		rec := nativeDo(h, c.method, root+c.path, local, c.body)
		if got := up.asked(); rec.Code != 201 || len(got) != n+1 {
			t.Fatalf("%s %s: %d %s, upstream %+v", c.method, c.path, rec.Code, rec.Body, got)
		}
	}
}

func TestUntickedCodexDestinations(t *testing.T) {
	up := codexWithPicks(t)
	s := New()
	if code, has := codexListAsk(s.Handler()); code != 200 || has["gpt-5.5"] || !has["gpt-6-astra"] {
		t.Fatalf("list: %d %v", code, has)
	}
	h := lanGuard(s.Handler())
	const local = "127.0.0.1:50000"
	for _, url := range []string{codexTurnURL, codexCompactURL} {
		checkUnticked(t, nativeDo(h, "POST", url, local, compactUnticked, "Authorization", "Bearer chatgpt-token", "chatgpt-account-id", "another"), "codex/gpt-5.5")
	}
	if got := up.asked(); len(got) != 1 || got[0].method != "GET" || !strings.HasPrefix(got[0].uri, CodexPath+"/models?") {
		t.Fatalf("wanted only the list, got %+v", got)
	}
	for _, url := range []string{codexTurnURL, codexCompactURL} {
		rec := nativeDo(h, "POST", url, local, compactUnticked, "Authorization", "Bearer sk-test")
		if rec.Code != 200 {
			t.Fatalf("OpenAI API: %d %s", rec.Code, rec.Body)
		}
	}
	if got := up.asked(); len(got) != 3 || got[1].uri != "/v1/responses" || got[2].uri != "/v1/responses/compact" {
		t.Fatalf("OpenAI API calls: %+v", got)
	}
	if rec := codexAsks(s, "gpt-not-listed", "", leadAsk); rec.Code != 200 || len(up.asked()) != 4 {
		t.Fatalf("no box: %d %s, upstream %+v", rec.Code, rec.Body, up.asked())
	}
	if err := provider.DisableModels("codex/gpt-5.5"); err != nil {
		t.Fatal(err)
	}
	if rec := codexAsks(s, "gpt-5.5", "", leadAsk); rec.Code != 403 || !strings.Contains(rec.Body.String(), "is disabled in magpie") || len(up.asked()) != 4 {
		t.Fatalf("disabled: %d %s, upstream %+v", rec.Code, rec.Body, up.asked())
	}
}

// With no codex provider, even the qualified id may be another
// provider's bare model, with a checkbox of its own.
func TestUntickedCodexNamesake(t *testing.T) {
	fresh(t)
	up := newRelayUp(t)
	other := newVendorAPI(t)
	base := other.URL + "/v1"
	if err := catalog.SaveLive("other", base, []catalog.Model{{ID: "m1"}, {ID: "codex/gpt-5.5"}}); err != nil {
		t.Fatal(err)
	}
	saveVendor(t, provider.Provider{ID: "other", Name: "Other", Key: "ko", Chat: base, Models: []string{"m1"}})
	if p, _, ok := provider.Unticked("codex/gpt-5.5"); !ok || p.ID != "other" {
		t.Fatalf("expected the other provider's unticked model, got %q, %v", p.ID, ok)
	}
	rec := codexAsks(New(), "gpt-5.5", "", leadAsk)
	if rec.Code != 200 || len(up.sent()) != 1 || len(other.asked()) != 0 {
		t.Fatalf("%d %s, ChatGPT %+v, other %+v", rec.Code, rec.Body, up.sent(), other.asked())
	}
}

func TestUntickedCodexMaskRoute(t *testing.T) {
	up := codexWithPicks(t)
	local := fakeServing(t)
	p, err := provider.Find("fake")
	if err != nil {
		t.Fatal(err)
	}
	p.Unredacted = true
	saveVendor(t, *p)
	cfg := settings.Load()
	cfg.Redact, cfg.RedactWords, cfg.RedactRouteTo = true, []string{routeWord}, "fake/m2"
	if err := settings.Save(cfg); err != nil {
		t.Fatal(err)
	}
	rec := codexAsks(New(), "gpt-5.5", "", strings.Replace(workerAsk, "go on", routeWord, 1))
	if got, _ := local.seen(); rec.Code != 200 || got != "m2" || len(up.asked()) != 0 {
		t.Fatalf("%d %s, local %q, ChatGPT %+v", rec.Code, rec.Body, got, up.asked())
	}
}

func TestUntickedCodexSubagent(t *testing.T) {
	up := codexWithPicks(t)
	s := New()
	if err := provider.SetCodexSubagentModel("codex/gpt-9"); err != nil {
		t.Fatal(err)
	}
	// The move couldn't be made. The model asked for still has to be ticked.
	checkUnticked(t, codexAsks(s, "gpt-5.5", "collab_spawn", plainTask), "codex/gpt-5.5")
	if len(up.asked()) != 0 {
		t.Fatalf("kept: %+v", up.asked())
	}
	// The user then puts subagents on the lead's model. On resume the
	// spawn model is restored first and the explicit move takes it back
	// to the name on the wire.
	if err := provider.SetModels("codex", nil); err != nil {
		t.Fatal(err)
	}
	if rec := codexThreadAsks(s, "gpt-5.5", "root-1", ""); rec.Code != 200 {
		t.Fatalf("lead: %d %s", rec.Code, rec.Body)
	}
	if rec := codexThreadAsks(s, "gpt-6-astra", "worker-2", "root-1"); rec.Code != 200 {
		t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
	}
	if err := provider.SetModels("codex", []string{"gpt-6-astra"}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SetCodexSubagentModel(provider.CodexSubagentLead); err != nil {
		t.Fatal(err)
	}
	rec := codexThreadAsks(s, "gpt-5.5", "worker-2", "root-1")
	if got := up.asked(); rec.Code != 200 || len(got) != 3 || modelOf([]byte(got[2].body)) != "gpt-5.5" {
		t.Fatalf("moved: %d %s, upstream %+v", rec.Code, rec.Body, got)
	}
}

// Codex resumes a subagent on the lead's model. The gateway remembers
// the spawn model even if the first request for it was refused.
func TestUntickedCodexResume(t *testing.T) {
	for _, c := range []struct {
		name    string
		spares  []string
		allowed bool
	}{
		{"sign-in/refused", nil, false},
		{"sign-in/unticked-later", nil, true},
		{"spare/refused", []string{"spare@example.com"}, false},
		{"spare/unticked-later", []string{"spare@example.com"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			up := codexWithPicks(t, c.spares...)
			s := New()
			const lead, spawn = "gpt-6-astra", "gpt-5.5"
			pick := func(models ...string) {
				t.Helper()
				if err := provider.SetModels("codex", models); err != nil {
					t.Fatal(err)
				}
			}
			if rec := codexThreadAsks(s, lead, "root-1", ""); rec.Code != 200 {
				t.Fatalf("lead: %d %s", rec.Code, rec.Body)
			}
			worker := func(model string) *httptest.ResponseRecorder {
				return codexThreadAsks(s, model, "worker-1", "root-1")
			}
			refused := func(model string) {
				t.Helper()
				n, calls, rows := len(up.asked()), len(s.Recent()), len(usage.Load(time.Time{}))
				checkUnticked(t, worker(model), "codex/"+spawn)
				if got := up.asked(); len(got) != n {
					t.Fatalf("sent unticked: %+v", got[n:])
				}
				if len(c.spares) == 0 && (len(s.Recent()) != calls || len(usage.Load(time.Time{})) != rows) {
					t.Fatalf("direct refusal recorded: calls %+v, usage %+v", s.Recent(), usage.Load(time.Time{}))
				}
			}
			if c.allowed {
				pick(lead, spawn)
				if rec := worker(spawn); rec.Code != 200 {
					t.Fatalf("spawn: %d %s", rec.Code, rec.Body)
				}
				pick(lead)
			} else {
				refused(spawn)
			}
			refused(lead)
			// A configured move that couldn't be made keeps the restored model.
			if err := provider.SetCodexSubagentModel("codex/gpt-9"); err != nil {
				t.Fatal(err)
			}
			refused(lead)
			pick(lead, spawn)
			n := len(up.asked())
			rec := worker(lead)
			if got := up.asked(); rec.Code != 200 || len(got) != n+1 || got[n].uri != CodexPath+"/responses" || modelOf([]byte(got[n].body)) != spawn {
				t.Fatalf("ticked again: %d %s, upstream %+v", rec.Code, rec.Body, got)
			}
		})
	}
}
