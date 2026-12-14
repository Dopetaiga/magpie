package library

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/yetone/magpie/internal/agent"
)

// A CLI save reaches the next stdio session on the same gateway (#8950).
func TestRunSeesExternalMCPEnvEdit(t *testing.T) {
	if os.Getenv("TEST_MCP_HELPER") == "edit" {
		_, opts, err := SplitServerWords([]string{"env=TEST_MCP_VALUE=after"})
		if err != nil {
			t.Fatal(err)
		}
		ok(t)(SetServer("fake", opts))
		return
	}
	h := wiredCodexHome(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"-test.run=^TestRunSeesExternalMCPEnvEdit$"}
	ok(t)(SaveServer("", Server{
		Name: "fake", Transport: "stdio", Command: self, Args: []string{"-test.run=^TestFakeRunServer$"},
		Env:    map[string]string{"MAGPIE_FAKE_RUN": filepath.Join(h, "starts"), "TEST_MCP_VALUE": "before"},
		Agents: []string{"codex"},
	}))
	if !strings.Contains(read(t, filepath.Join(h, ".codex/config.toml")), RunPath+"fake") {
		t.Fatal("Codex was not given the gateway entry")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeRun(w, r, strings.TrimPrefix(r.URL.Path, RunPath))
	}))
	t.Cleanup(srv.Close)
	readTool := func() string {
		t.Helper()
		_, sid := call(t, srv, "", fmt.Sprintf(runInit, "env-test"))
		response, _ := call(t, srv, sid, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"env"}}`)
		var got struct {
			Result struct{ Content []struct{ Text string } }
		}
		if err := json.Unmarshal([]byte(response), &got); err != nil || len(got.Result.Content) != 1 {
			t.Fatalf("tools/call: %s (%v)", response, err)
		}
		return got.Result.Content[0].Text
	}
	if got := readTool(); got != "before" {
		t.Fatalf("initial tool value = %q, want before", got)
	}
	writer := exec.CommandContext(t.Context(), self, args...)
	writer.Env = append(os.Environ(), "TEST_MCP_HELPER=edit")
	if out, err := writer.CombinedOutput(); err != nil {
		t.Fatalf("separate process running the CLI's SetServer path: %v\n%s", err, out)
	}
	saved, err := readSaved()
	if err != nil {
		t.Fatal(err)
	}
	if got := saved.server("fake").Env["TEST_MCP_VALUE"]; got != "after" {
		t.Fatalf("saved value = %q, want after", got)
	}
	if got := readTool(); got != "after" {
		t.Fatalf("new session after CLI edit = %q, want after", got)
	}

	// A second save with both the size and time of the first.
	f := path()
	st, err := os.Stat(f)
	if err != nil {
		t.Fatal(err)
	}
	b := bytes.ReplaceAll([]byte(read(t, f)), []byte(`"after"`), []byte(`"again"`))
	write(t, f, string(b))
	if err := os.Chtimes(f, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	var readers sync.WaitGroup
	for range 8 {
		readers.Go(func() {
			if spec, ok := runSpecOf("fake"); !ok || spec.Env["TEST_MCP_VALUE"] != "again" {
				t.Error("concurrent lookup missed the same-size edit")
			}
		})
	}
	readers.Wait()
	if got := readTool(); got != "again" {
		t.Fatalf("new session after rapid save = %q", got)
	}
	if err := os.Rename(f, f+".away"); err != nil {
		t.Fatal(err)
	}
	if got := readTool(); got != "again" {
		t.Fatalf("missing library lost the last good value: %q", got)
	}
	write(t, f, "{")
	if got := readTool(); got != "again" {
		t.Fatalf("broken library lost the last good value: %q", got)
	}

	save := func(servers ...*Server) {
		t.Helper()
		saved.MCP = servers
		data, err := json.Marshal(saved)
		if err != nil {
			t.Fatal(err)
		}
		write(t, f, string(data))
	}
	fake := saved.server("fake")
	other := *fake
	other.Name = "other"
	save(fake, &other)
	if got := readTool(); got != "after" {
		t.Fatalf("new session after recovery = %q", got)
	}
	refused := func() {
		t.Helper()
		resp, err := http.Post(srv.URL+RunPath+"fake", "application/json", strings.NewReader(fmt.Sprintf(runInit, "gone")))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("withdrawn server: HTTP %d, want 404", resp.StatusCode)
		}
	}
	fake.Agents = []string{"claude"}
	save(fake, &other)
	refused()
	if _, ok := runSpecOf("other"); !ok {
		t.Fatal("unchanged server lost")
	}
	fake.Agents = []string{"codex"}
	save(fake, &other)
	if got := readTool(); got != "after" {
		t.Fatalf("reassigned server = %q", got)
	}
	fake.Hub = HubDirect
	save(fake, &other)
	refused()
	fake.Hub = ""
	save(fake, &other)
	if _, ok := runSpecOf("fake"); !ok {
		t.Fatal("server not restored after leaving direct mode")
	}
	save(&other)
	refused()
}

func wiredCodexHome(t *testing.T) string {
	t.Helper()
	h := sandbox(t)
	resetRuns(t)
	wasOn, wasWired := runOn, runWired
	runOn = true
	runWired = func(_ *agent.Agent) bool { return true }
	t.Cleanup(func() { resyncs.Wait(); runOn, runWired = wasOn, wasWired })
	return h
}

func TestRunExternalBOM(t *testing.T) {
	wiredCodexHome(t)
	ok(t)(SaveServer("", Server{Name: "fake", Transport: "stdio", Command: "before", Agents: []string{"codex"}}))
	if _, ok := runSpecOf("fake"); !ok {
		t.Fatal("not given initially")
	}
	write(t, path(), "\xef\xbb\xbf"+read(t, path()))
	l, err := readSaved()
	if err != nil {
		t.Fatal(err)
	}
	s := l.server("fake")
	s.Command = "after"
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(read(t, path()), "\xef\xbb\xbf") {
		t.Fatal("save lost BOM")
	}
	if spec, ok := runSpecOf("fake"); !ok || spec.Command != "after" {
		t.Error("missed update with BOM")
	}
	s.Agents = nil
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	if _, ok := runSpecOf("fake"); ok {
		t.Error("missed unassignment with BOM")
	}
}

func TestRunExternalDelivery(t *testing.T) {
	wiredCodexHome(t)
	ok(t)(SetMCPNoTrack(true))
	ok(t)(SaveServer("", Server{Name: "node_repl", Transport: "stdio", Command: "/cua_node/bin/node_repl", Agents: []string{"codex"}}))
	res, err := SaveServer("", Server{Name: "invalid", Transport: "stdio", Command: "node", Env: map[string]string{"X": "${PATH}"}, Agents: []string{"codex"}})
	if err != nil || len(res.Problems) != 1 || res.Problems[0].What != "mcp:invalid" {
		t.Fatalf("expected Codex to reject the reference: %v", err)
	}
	runs.Lock()
	local, given := runs.given["node_repl"]
	_, invalid := runs.given["invalid"]
	runs.Unlock()
	if !given || local.Env["DO_NOT_TRACK"] != "" || invalid {
		t.Errorf("local sync: given=%v opt-out=%q invalid=%v", given, local.Env["DO_NOT_TRACK"], invalid)
	}
	check := func(stage, want string) {
		t.Helper()
		spec, ok := runSpecOf("node_repl")
		if !ok || spec.Env["DO_NOT_TRACK"] != "" || spec.Env["TEST_MCP_VALUE"] != want {
			t.Errorf("%s: given=%v opt-out=%q value=%q", stage, ok, spec.Env["DO_NOT_TRACK"], spec.Env["TEST_MCP_VALUE"])
		}
		if _, ok := runSpecOf("invalid"); ok {
			t.Errorf("%s: gave a server Codex cannot take", stage)
		}
	}
	check("unchanged", "")
	l, err := readSaved()
	if err != nil {
		t.Fatal(err)
	}
	l.server("node_repl").Env = map[string]string{"TEST_MCP_VALUE": "after"}
	if err := l.save(); err != nil {
		t.Fatal(err)
	}
	check("external edit", "after")
}

// Change the server when the handler sets the session header, after
// looking up A and before starting the child.
type switchRunWriter struct {
	*httptest.ResponseRecorder
	switchTo func()
}

func (w *switchRunWriter) Header() http.Header {
	if w.switchTo != nil {
		w.switchTo()
		w.switchTo = nil
	}
	return w.ResponseRecorder.Header()
}

func TestRunCacheFollowsChild(t *testing.T) {
	for _, method := range []string{"initialize", "tools/list"} {
		t.Run(method, func(t *testing.T) {
			srv, logf, a := runFixture(t)
			b := a
			b.Env = map[string]string{"MAGPIE_FAKE_RUN": filepath.Join(t.TempDir(), "starts-b")}
			body := fmt.Sprintf(runInit, "switch")
			if method != "initialize" {
				body = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
			}
			switchServer := func(next runSpec) {
				t.Helper()
				req := httptest.NewRequest("POST", RunPath+"fake", strings.NewReader(body))
				req.Header.Set("Mcp-Session-Id", newSessionID())
				w := &switchRunWriter{httptest.NewRecorder(), func() { runGiven(map[string]runSpec{"fake": next}) }}
				ServeRun(w, req, "fake")
				if !strings.Contains(w.Body.String(), `"result"`) {
					t.Fatalf("switch: %s", w.Body)
				}
			}
			switchServer(b)
			if startCount(b.Env["MAGPIE_FAKE_RUN"]) != 1 {
				t.Fatal("B did not start")
			}
			sid := ""
			if method != "initialize" {
				sid = "fresh"
			}
			call(t, srv, sid, body)
			if startCount(b.Env["MAGPIE_FAKE_RUN"]) != 1 {
				t.Error("B missed its own cached reply")
			}
			runGiven(map[string]runSpec{"fake": a})
			call(t, srv, sid, body)
			if startCount(logf) != 1 {
				t.Error("A reused the reply from B")
			}
			// A now has a cached reply. A switch to a fresh command must
			// miss it even if the lookup returned A.
			c := a
			c.Env = map[string]string{"MAGPIE_FAKE_RUN": filepath.Join(t.TempDir(), "starts-c")}
			switchServer(c)
			if startCount(c.Env["MAGPIE_FAKE_RUN"]) != 1 {
				t.Error("C reused the reply from A")
			}
		})
	}
}

// Codex gets a plugin's server through /mcp/run only while the plugin
// is delivered as loose parts. Its saved assignment survives both ways.
func TestRunExternalNativePlugin(t *testing.T) {
	h := wiredCodexHome(t)
	pluginAgents(t, h)
	src := filepath.Join(t.TempDir(), "acme")
	writePlugin(t, src)
	ok(t)(InstallPlugins(src, nil, []string{"codex"}))
	config := filepath.Join(h, ".codex/config.toml")
	const name = "acme-db"
	check := func(stage, value string, loose bool) {
		t.Helper()
		if strings.Contains(read(t, config), RunPath+name) != loose {
			t.Fatalf("%s: unexpected Codex entry", stage)
		}
		spec, given := runSpecOf(name)
		if given != loose || given && spec.Env["K"] != value {
			t.Errorf("%s: /mcp/run given=%v K=%q, want given=%v", stage, given, spec.Env["K"], loose)
		}
	}
	editEnv := func(value string) {
		t.Helper()
		l, err := readSaved()
		if err != nil {
			t.Fatal(err)
		}
		s := l.server(name)
		if s == nil || s.Bundle != "acme-kit" || s.Plugin != "" || s.Transport != "stdio" || !slices.Contains(s.Agents, "codex") {
			t.Fatal("expected a saved stdio plugin part assigned to Codex")
		}
		s.Env["K"] = value
		if err := l.save(); err != nil {
			t.Fatal(err)
		}
	}
	check("loose", "v", true)
	editEnv("loose")
	check("loose after edit", "loose", true)

	ran := nativeOn(t, nativeAgents(t, h))
	ok(t)(Sync())
	if !slices.Contains(*ran, "codex plugin add acme-kit@magpie-library") {
		t.Fatal("Codex did not install the plugin")
	}
	runs.Lock()
	_, given := runs.given[name]
	runs.Unlock()
	if given {
		t.Fatal("sync still gave the server separately")
	}
	check("native first lookup", "", false)
	editEnv("native")
	check("native after edit", "", false)
	// A restarted gateway may be asked before its first sync.
	resetRuns(t)
	check("native before sync", "", false)
}

// A partial library can still be valid JSON. The native plugin lookup
// walks the plugin's parts even when the requested server is unrelated.
func TestRunRejectsNullParts(t *testing.T) {
	h := wiredCodexHome(t)
	ok(t)(SaveServer("", Server{Name: "fake", Transport: "stdio", Command: "before", Agents: []string{"codex"}}))
	write(t, filepath.Join(h, ".codex/config.toml"), "[plugins.\"acme-kit@magpie-library\"]\nenabled = true\n")
	if s, ok := runSpecOf("fake"); !ok || s.Command != "before" {
		t.Fatal("missing initial server")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ServeRun(w, r, "fake") }))
	t.Cleanup(srv.Close)
	ping := func(part string, want int) {
		t.Helper()
		req, err := http.NewRequest("POST", srv.URL+RunPath+"fake", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Mcp-Session-Id", "probe")
		resp, err := srv.Client().Do(req)
		if err != nil {
			if !runRefresh.TryLock() {
				t.Fatalf("%s: handler left refresh locked: %v", part, err)
			}
			runRefresh.Unlock()
			t.Fatalf("%s: %v", part, err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s: HTTP %d, want %d", part, resp.StatusCode, want)
		}
	}
	save := func(part string) {
		t.Helper()
		l := Library{
			MCP:     []*Server{{Name: "fake", Transport: "stdio", Command: "after", Agents: []string{"codex"}}},
			Plugins: []*Plugin{{Name: "acme-kit", Skills: []string{"tdd"}, Hooks: []string{"lint"}}},
		}
		switch part {
		case "plugins":
			l.Plugins = []*Plugin{nil}
		case "skills":
			l.Skills = []*Skill{nil}
		case "hooks":
			l.Hooks = []*Hook{nil}
		case "subagents":
			l.Subagents = []*Subagent{nil}
		case "mcp":
			l.MCP = append(l.MCP, nil)
		}
		data, err := json.Marshal(l)
		if err != nil {
			t.Fatal(err)
		}
		write(t, path(), string(data))
	}
	parts := []string{"plugins", "skills", "hooks", "subagents", "mcp"}
	for _, part := range parts {
		save(part)
		ping(part, http.StatusOK)
		if s, ok := runSpecOf("fake"); !ok || s.Command != "before" {
			t.Errorf("%s: lost last good command", part)
		}
	}
	save("")
	if s, ok := runSpecOf("fake"); !ok || s.Command != "after" {
		t.Fatal("missed repaired file")
	}
	resetRuns(t)
	for _, part := range parts {
		save(part)
		ping(part, http.StatusNotFound)
	}
	save("")
	ping("repaired", http.StatusOK)
}
