package sessions

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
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

func extendAgSteps(t *testing.T, path string, last int) {
	t.Helper()
	changeAgSteps(t, path, fmt.Sprintf(`WITH RECURSIVE n(idx) AS (VALUES(4) UNION ALL SELECT idx+1 FROM n WHERE idx<%d)
		INSERT INTO steps(idx) SELECT idx FROM n`, last))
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
	extendAgSteps(t, path, 186)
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

// A new step can reach the log before a lower one in the same edit, and
// before SQLite records it. It can even reuse a number from the old tail.
func TestAntigravityAppRewriteInterleaved(t *testing.T) {
	replies := func(first, last int, word string) []string {
		var lines []string
		for i := first; i <= last; i++ {
			lines = append(lines, agAppReply(i, fmt.Sprintf("%s%d", word, i)))
		}
		return lines
	}
	for _, tc := range []struct {
		name            string
		old, live, size int
		edit            []string
		present, absent []string
	}{
		{
			"new step", 25, 25, 28,
			[]string{agAppReply(24, "newstart"),
				`{"step_index":26,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"freshsix"}`,
				agAppReply(25, "lateanswer"), agAppReply(27, "freshseven")},
			[]string{"freshsix", "freshseven", "lateanswer"}, []string{"oldstep24", "oldstep25"},
		},
		{
			"reused step", 227, 186, 189,
			append(replies(168, 185, "newstep"), agAppReply(187, "freshreply"),
				agAppReply(186, "lateanswer"), agAppReply(188, "nextreply")),
			[]string{"freshreply", "nextreply", "lateanswer", "oldstep167"},
			[]string{"oldstep187", "oldstep188", "oldstep189", "oldstep227"},
		},
		{
			"lowest step arrives late", 29, 25, 27,
			[]string{agAppReply(25, "newstart"), agAppReply(26, "earlyreply"), agAppReply(24, "lateanswer")},
			[]string{"newstart", "earlyreply", "lateanswer"}, []string{"oldstep26", "oldstep27", "oldstep29"},
		},
		{
			"two edits", 9, 6, 7,
			append(replies(4, 8, "middle"), replies(5, 6, "newstep")...),
			[]string{"middle4", "newstep5", "newstep6"}, []string{"middle7", "middle8", "oldstep9"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claude, _ := setup(t)
			db := copyAgApp(t, filepath.Join(filepath.Dir(claude), "home"), "antigravity")
			extendAgSteps(t, db, tc.live)
			lines := append(replies(0, tc.old, "oldstep"), tc.edit...)
			writeLines(t, antigravityTranscript(db), lines...)
			s := find(t, List(0), "antigravity", agAppTools)
			checkAgAppWords(t, s, tc.present, tc.absent)
			tr, err := TranscriptOf(s)
			if err != nil || len(tr.Parts) != tc.size {
				t.Errorf("got %d parts, want %d: %v", len(tr.Parts), tc.size, err)
			}

			x := saidTestIndex(t, saidSessions)
			if err := x.ready(t.Context(), time.Minute, nil); err != nil {
				t.Fatal(err)
			}
			checkIndex := func(word string, typed, want bool) {
				t.Helper()
				found, err := x.searchPick(t.Context(), NeedleOf(word), saidPick{agent: s.Agent, typed: typed}, 10)
				var matches []string
				if want {
					matches = []string{SessionRef(s)}
				}
				if got := saidAgents(found); err != nil || !slices.Equal(got, matches) {
					t.Errorf("index %q typed=%t: got %v, want %v: %v", word, typed, got, matches, err)
				}
			}
			for _, word := range tc.present {
				checkIndex(word, false, true)
			}
			for _, word := range tc.absent {
				checkIndex(word, false, false)
			}
			if tc.name == "new step" {
				for word, want := range map[string]bool{"freshsix": true, "freshseven": false} {
					if _, found, err := SearchSessionTyped(t.Context(), s, NeedleOf(word)); err != nil || found != want {
						t.Errorf("typed %q: found=%t, want %t: %v", word, found, want, err)
					}
					checkIndex(word, true, want)
				}
			}
		})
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
