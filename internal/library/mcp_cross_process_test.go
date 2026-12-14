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
	h := sandbox(t)
	resetRuns(t)
	wasOn, wasWired := runOn, runWired
	runOn = true
	runWired = func(_ *agent.Agent) bool { return true }
	t.Cleanup(func() { resyncs.Wait(); runOn, runWired = wasOn, wasWired })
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
