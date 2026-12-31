package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func copyAgApp(t *testing.T, home, store string) string {
	t.Helper()
	dir := filepath.Join(home, ".gemini", store)
	copyTree(t, "testdata/antigravity-2.30-tools", dir)
	return filepath.Join(dir, "conversations", agAppTools+".db")
}

func changeAgSteps(t *testing.T, path, query string) {
	t.Helper()
	db, err := openSQLite(path, "mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query); err != nil {
		t.Fatal(err)
	}
}

func agAppReply(step int, text string) string {
	return fmt.Sprintf(`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":%q}`, step, text)
}

// Check the conversation itself: the Markdown heading can hold the words
// of the last reply even when the transcript is missing it.
func checkAgAppWords(t *testing.T, s Session, present, absent []string) {
	t.Helper()
	tr, err := TranscriptOf(s)
	if err != nil {
		t.Fatal(err)
	}
	var text, md strings.Builder
	for _, p := range tr.Parts {
		text.WriteString(p.Text + "\n")
	}
	if err := WriteMarkdown(&md, s, "Antigravity"); err != nil {
		t.Fatal(err)
	}
	_, body, _ := strings.Cut(md.String(), "\n---\n")
	check := func(word string, want bool) {
		t.Helper()
		_, found, err := SearchSession(t.Context(), s, NeedleOf(word))
		if err != nil {
			t.Fatal(err)
		}
		seen, exported := strings.Contains(text.String(), word), strings.Contains(body, word)
		if seen != want || found != want || exported != want {
			t.Errorf("%q: transcript=%t search=%t markdown=%t, want all %t", word, seen, found, exported, want)
		}
	}
	for _, word := range present {
		check(word, true)
	}
	for _, word := range absent {
		check(word, false)
	}
}

// #12051, HardToFd: a shorter branch left an extra exchange behind.
// Even at equal length a search still found the overwritten reply.
func TestAntigravityAppRewrite(t *testing.T) {
	for _, name := range []string{"shorter", "equal"} {
		t.Run(name, func(t *testing.T) {
			claude, _ := setup(t)
			db := copyAgApp(t, filepath.Join(filepath.Dir(claude), "home"), "antigravity")
			path := antigravityTranscript(db)
			current, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			old := strings.ReplaceAll(string(current), "a.txt says hi.", "overwrittenreply")
			gone := []string{"overwrittenreply"}
			if name == "shorter" {
				old += `{"step_index":4,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"obsoletequestion"}` + "\n" +
					agAppReply(5, "obsoletetail") + "\n"
				gone = append(gone, "obsoletequestion", "obsoletetail")
			}
			writeLines(t, path, strings.TrimSpace(old))
			s := find(t, List(0), "antigravity", agAppTools)
			checkAgAppWords(t, s, gone, []string{"says hi"})

			// Seed the real App index entry. The old words must still be
			// candidates when searchFound rereads the changed log.
			x := saidTestIndex(t, saidSessions)
			index, err := x.open()
			if err != nil {
				t.Fatal(err)
			}
			x.refresh(index)
			appendText(t, path, string(current))
			ss := saidOf(t, s)
			for _, word := range gone {
				needle := NeedleOf(word)
				hits, err := saidFind(t.Context(), index, saidTerms(needle))
				at, ok := hits[SessionRef(s)]
				if err != nil || !ok {
					t.Fatalf("old index missing %q: %v", word, err)
				}
				if _, found, err := searchFound(t.Context(), index, &ss, s, at, needle, false, t.Context()); err != nil || found {
					t.Errorf("stale index: %q found=%t err=%v", word, found, err)
				}
			}
			if err := x.ready(t.Context(), time.Minute, nil); err != nil {
				t.Fatal(err)
			}
			found, err := x.search(t.Context(), NeedleOf("says hi"), s.Agent, 10)
			if err != nil || len(found.Hits) != 1 || found.Hits[0].Session.ID != s.ID {
				t.Errorf("new reply after refresh: %+v, %v", found.Hits, err)
			}
			for _, word := range gone {
				hits, err := saidFind(t.Context(), index, saidTerms(NeedleOf(word)))
				if _, ok := hits[SessionRef(s)]; err != nil || ok {
					t.Errorf("refreshed index: %q found=%t err=%v", word, ok, err)
				}
			}
			checkAgAppWords(t, s, []string{"read a.txt", "Let me read it.", "Showing lines", "says hi"}, gone)
			wantAgAppTools(t, s)
		})
	}
}

func TestAntigravityAppRewriteInside(t *testing.T) {
	path := copyAgApp(t, t.TempDir(), "antigravity")
	changeAgSteps(t, path, `WITH RECURSIVE n(idx) AS (VALUES(4) UNION ALL SELECT idx+1 FROM n WHERE idx<186)
		INSERT INTO steps(idx) SELECT idx FROM n`)
	s := Session{Agent: "antigravity", Path: path}
	var lines, want []string
	for i := range 228 {
		word := fmt.Sprintf("original%d", i)
		lines = append(lines, agAppReply(i, word))
		if i < 168 {
			want = append(want, word)
		}
	}
	lines[25], lines[26] = lines[26], lines[25]
	want[25], want[26] = want[26], want[25]
	for i := 168; i <= 186; i++ {
		word := fmt.Sprintf("replacement%d", i)
		lines = append(lines, agAppReply(i, word))
		want = append(want, word)
	}
	writeLines(t, antigravityTranscript(path), lines...)
	checkAgAppWords(t, s, []string{"original167", "replacement168", "replacement186"}, []string{"original168", "original187", "original227"})
	// The new 187 hasn't reached SQLite yet.
	appendText(t, antigravityTranscript(path), agAppReply(187, "newappend")+"\n")
	want = append(want, "newappend")
	checkAgAppWords(t, s, []string{"newappend"}, []string{"original187", "original227"})
	tr, err := TranscriptOf(s)
	if err != nil || len(tr.Parts) != len(want) {
		t.Fatalf("after append: %d parts, %v", len(tr.Parts), err)
	}
	for i, p := range tr.Parts {
		if p.Text != want[i] {
			t.Errorf("part %d: %q, want %q", i, p.Text, want[i])
		}
	}
}

func TestAntigravityAppRewriteStores(t *testing.T) {
	claude, _ := setup(t)
	home := filepath.Join(filepath.Dir(claude), "home")
	stable := copyAgApp(t, home, "antigravity")
	insiders := copyAgApp(t, home, "antigravity-insiders")
	changeAgSteps(t, stable, "INSERT INTO steps(idx) VALUES (26)")
	changeAgSteps(t, insiders, "INSERT INTO steps(idx) VALUES (25)")
	for db, word := range map[string]string{stable: "stablereply", insiders: "insidersreply"} {
		writeLines(t, antigravityTranscript(db), agAppReply(3, "oldreply"), agAppReply(26, "higherstep"),
			agAppReply(25, "lowerstep"), agAppReply(3, word))
	}
	list := List(0)
	checkAgAppWords(t, find(t, list, "antigravity", agAppTools),
		[]string{"stablereply", "higherstep"}, []string{"insidersreply", "lowerstep"})
	checkAgAppWords(t, find(t, list, "antigravity", "insiders-"+agAppTools),
		[]string{"insidersreply", "lowerstep"}, []string{"stablereply", "higherstep"})
}

func TestAntigravityAppRewriteWithoutSteps(t *testing.T) {
	for name, query := range map[string]string{
		"absent":     "",
		"empty":      "DELETE FROM steps",
		"no table":   "DROP TABLE steps",
		"scan error": "DROP TABLE steps; CREATE VIEW steps AS SELECT 3 AS idx UNION ALL SELECT 'bad'",
		"read error": "DROP TABLE steps; CREATE VIEW steps AS SELECT 3 AS idx UNION ALL SELECT abs(-9223372036854775808)",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "conversations", agAppTools+".db")
			if query != "" {
				path = copyAgApp(t, t.TempDir(), "antigravity")
				changeAgSteps(t, path, query)
			}
			writeLines(t, antigravityTranscript(path), agAppReply(2, "hiddenreply"), agAppReply(3, "beforeedit"),
				agAppReply(4, "unconfirmedtail"), `{"step_index":2,"source":"SYSTEM","type":"SYSTEM_MESSAGE"}`,
				agAppReply(3, "afteredit"), `{"step_index":3,"source":"MODEL",`)
			checkAgAppWords(t, Session{Agent: "antigravity", Path: path},
				[]string{"unconfirmedtail", "afteredit"}, []string{"hiddenreply", "beforeedit"})
		})
	}
}
