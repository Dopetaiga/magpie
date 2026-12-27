package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/filememo"
	"github.com/yetone/magpie/internal/plugin"
	"github.com/yetone/magpie/internal/settings"
)

// Force a timeout on a paused build without bounding the test by the
// clock. The pauses end before the clock settings are restored.
func holdForRecovery(t *testing.T) func() {
	t.Helper()
	wait, keep := heldWait, heldFor
	heldWait, heldFor = 0, time.Hour
	release := Hold()
	dropHeld()
	t.Cleanup(func() {
		release()
		dropHeld()
		heldWait, heldFor = wait, keep
	})
	return release
}

func stallProviderList(t *testing.T) (finish, release func()) {
	t.Helper()
	release = holdForRecovery(t)
	return pauseListBuild(t, "first"), release
}

func pauseListBuild(t *testing.T, id string) func() {
	t.Helper()
	resume, done := heldBuilding(t, "all", []Provider{{ID: id}})
	finish := sync.OnceFunc(func() { resume(); <-done })
	t.Cleanup(finish)
	return finish
}

func readListOrBuild(id string) string {
	return heldOf("all", func() []Provider { return []Provider{{ID: id}} })[0].ID
}

func listInFlight() *heldCall {
	held.Lock()
	defer held.Unlock()
	return heldFlight["all"]
}

// Make the next stamp look at the files again without expiring a list
// that has only just finished building.
func expireStamp() {
	held.Lock()
	held.stampAt = time.Now().Add(-heldFor)
	held.Unlock()
}

// Expire what this request held, leaving kept and builds in progress
// alone. Setting heldFor to zero can arm a sweep that drops the next
// test's newly built list.
func expireHeldList() {
	held.Lock()
	held.built = nil
	heldSeq.Add(1)
	held.stampAt = time.Time{}
	held.Unlock()
}

// Two looks start together. The first finishes before the second
// stats the providers' file, which has since been replaced.
func TestHeldListOverlappingFileChecks(t *testing.T) {
	unprefixedHome(t, Provider{ID: "kc", Models: []string{"k3.1-pro"}})
	stallProviderList(t)
	held.Lock()
	gen, look := held.gen, held.look
	held.Unlock()
	before := StampNow()
	if err := os.WriteFile(Path(), []byte(`{"providers":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	after, share := checkListFiles().stamp(gen, look)
	if !share || after == before || after.roots[0] != stampOf(Path()) || StampNow() != after {
		t.Error("the later reader took the earlier file's stamp")
	}
	if listInFlight() != nil {
		t.Error("still waiting on the list from before the write")
	}
}

func hasKimiEntry(es []Entry) bool {
	return slices.ContainsFunc(es, func(e Entry) bool { return e.ID == "kc/k3.1-pro" })
}

// Write as another process would, without notifying this one. Rename the
// original back so that its size and modification time match exactly.
func swapListFile(t *testing.T, f file) func() {
	t.Helper()
	b, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	path := Path()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".saved", path); err != nil {
			t.Fatal(err)
		}
	}
}

// A second check sees the empty file. Before it can report that,
// another reader builds from it and the original file is put back.
func TestHeldListRestoredBeforeRecheck(t *testing.T) {
	for _, key := range []string{"all", "entries"} {
		t.Run(key, func(t *testing.T) {
			unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}})
			release := holdForRecovery(t)
			held.Lock()
			gen, look := held.gen, held.look
			held.Unlock()
			before := StampNow()
			restore := swapListFile(t, file{Providers: []Provider{}})
			empty := checkListFiles()
			if _, err := findIn(All(), "kc"); err == nil {
				t.Fatal("provider still present in empty file")
			}
			if key == "entries" && hasKimiEntry(providerEntries()) {
				t.Fatal("model still present in empty file")
			}
			restore()
			if after, share := empty.stamp(gen, look); !share || after != before {
				t.Fatal("the recheck missed the restored file")
			}
			if !hasKimiEntry(providerEntries()) {
				t.Error("the recheck reused the empty list")
			}
			release()
			expireHeldList() // only what survived in kept
			defer Hold()()
			if !hasKimiEntry(providerEntries()) {
				t.Error("kept the empty list for the restored file")
			}
		})
	}
}

// The check of the original file loses to a check of the empty one.
// A third reader starts after the disagreement but before the recheck.
func TestHeldListBuiltDuringRecheck(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			unprefixedHome(t, Provider{ID: "kc", Models: []string{"k3.1-pro"}})
			release := holdForRecovery(t)
			held.Lock()
			look := held.look
			held.Unlock()
			original := checkListFiles()
			restore := swapListFile(t, file{Providers: []Provider{}})
			if hasKimiEntry(providerEntries()) {
				t.Fatal("model still present in empty file")
			}
			held.Lock()
			accepted := original.confirmLocked(look)
			retry := held.look
			held.Unlock()
			if accepted {
				t.Fatal("accepted the older check without looking again")
			}
			recheck := func() {
				restore()
				next := checkListFiles()
				held.Lock()
				next.confirmLocked(retry)
				held.Unlock()
				if StampNow().roots != original.roots {
					t.Fatal("did not see the restored file")
				}
			}
			heldOf("all", func() []Provider {
				ps := allProviders()
				if when == "after" {
					recheck()
				}
				return ps
			})
			if when == "before" {
				recheck()
			}
			if !hasKimiEntry(providerEntries()) {
				t.Error("reused the list built during the recheck")
			}
			release()
			expireHeldList()
			defer Hold()()
			if !hasKimiEntry(providerEntries()) {
				t.Error("kept the list built during the recheck")
			}
		})
	}
}

// The two files name the same provider, with the same key and address.
// The reader of the intervening file can be part way through entriesOf
// when the original is restored, or have finished the whole list.
func TestHeldListRestoresAvailableModels(t *testing.T) {
	for _, original := range []string{"on", "off"} {
		for _, when := range []string{"during", "after"} {
			t.Run(original+"/"+when, func(t *testing.T) {
				off := original == "off"
				unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global", ListOff: off})
				release := holdForRecovery(t)
				held.Lock()
				gen, look := held.gen, held.look
				held.Unlock()
				start := StampNow()
				f := load()
				f.Providers[0].ListOff = !off
				restore := swapListFile(t, f)
				other := checkListFiles()
				recheck := func() {
					restore()
					if st, ok := other.stamp(gen, look); !ok || st != start {
						t.Fatal("the recheck missed the restored file")
					}
				}
				if when == "during" {
					p, err := findIn(All(), "kc")
					if err != nil {
						t.Fatal(err)
					}
					recheck()
					ms := p.KeptExposed()
					if slices.ContainsFunc(ms, func(m catalog.Model) bool { return m.ID == "k3.1-pro" }) != off {
						t.Fatal("wrong models for the intervening provider")
					}
				} else {
					if hasKimiEntry(providerEntries()) != off {
						t.Fatal("wrong list for the intervening file")
					}
					recheck()
				}
				if hasKimiEntry(providerEntries()) == off {
					t.Error("reused the intervening provider's available models")
				}
				release()
				expireHeldList()
				defer Hold()()
				if hasKimiEntry(providerEntries()) == off {
					t.Error("kept the wrong models after restoring the file")
				}
			})
		}
	}
}

// Find between requests can read a different file with the very same
// stamp. Its models must not become the next request's (#11596).
func TestHeldListFoundBeforeHold(t *testing.T) {
	unprefixedHome(t, Provider{ID: "kc"})
	at := time.Now()
	write := func(off string) {
		t.Helper()
		b := `{"providers":[{"id":"kc","name":"kc","key":"k","chat":"http://127.0.0.1:1/v1","catalog":"kimi-code-plan-global","listOff":` + off + `}]}`
		if err := os.WriteFile(Path(), []byte(b), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(Path(), at, at); err != nil {
			t.Fatal(err)
		}
	}
	write("true ")
	Hold()() // the file has already been seen at this time and size
	old, err := Find("kc")
	if err != nil || !old.ListOff {
		t.Fatal("missing provider with listing off")
	}
	write("false")
	defer Hold()()
	defer filememo.Hold()()
	if len(old.keptAvailable()) != 0 || len(KeptListing(*old).Available) != 0 {
		t.Fatal("the old provider lists models")
	}
	p, err := Find("kc")
	if err != nil || p.ListOff || len(p.Available()) == 0 {
		t.Fatal("missing provider with listing on")
	}
	if len(p.keptAvailable()) == 0 || len(KeptListing(*p).Available) == 0 {
		t.Error("kept the old provider's empty list")
	}
}

// A bare-name lookup has already taken a provider from All. It reads
// that provider's models only after the original file is back.
func TestHeldListLateProvider(t *testing.T) {
	unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global"})
	release := holdForRecovery(t)
	start := StampNow()
	if !hasKimiEntry(providerEntries()) {
		t.Fatal("missing initial model")
	}
	f := load()
	f.Providers[0].ListOff = true
	restore := swapListFile(t, f)
	expireStamp()
	StampNow()
	p, err := findIn(All(), "kc")
	if err != nil || !p.ListOff {
		t.Fatal("did not read the intervening provider")
	}
	restore()
	expireStamp()
	if StampNow() != start {
		t.Fatal("missed the restored file")
	}
	p.keptFree()
	KeptListing(*p)
	if !hasKimiEntry(providerEntries()) {
		t.Error("the old provider supplied the new catalog's models")
	}
	release()
	expireHeldList()
	defer Hold()()
	q, err := findIn(All(), "kc")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := q.keptFree()["k3.1-pro"]; !ok || len(KeptListing(*q).Available) == 0 || !hasKimiEntry(providerEntries()) {
		t.Error("kept models read from the intervening provider")
	}
}

// The providers file at both request boundaries is the same. Only
// the file check during the first request saw the extra provider.
func TestHeldListBareName(t *testing.T) {
	unprefixedHome(t, Provider{ID: "other", Models: []string{"other"}})
	release := holdForRecovery(t)
	start := StampNow()
	if hasKimiEntry(providerEntries()) {
		t.Fatal("unexpected initial model")
	}
	f := load()
	kc := f.Providers[0]
	kc.ID, kc.Catalog, kc.Models = "kc", "kimi-code-plan-global", nil
	f.Providers = append(f.Providers, kc)
	restore := swapListFile(t, f)
	expireStamp()
	StampNow()
	Resolve("nope") // build the index of models each provider lists
	if _, _, ok := Resolve("k3.1-pro"); !ok {
		t.Fatal("missing temporary model")
	}
	if listedNames().models["kc/k3.1-pro"] == "" || len(ServedPricesAt(time.Now())) == 0 || !isModel(nil, "kc/k3.1-pro") {
		t.Fatal("missing name, prices or group lookup for the temporary provider")
	}
	restore()
	release()
	defer Hold()()
	if StampNow() != start {
		t.Fatal("missed the restored file")
	}
	if p, _, ok := Resolve("k3.1-pro"); ok {
		t.Errorf("bare name still resolves to %s", p.ID)
	}
	if listedNames().models["kc/k3.1-pro"] != "" || len(ServedPricesAt(time.Now())) != 0 || isModel(nil, "kc/k3.1-pro") {
		t.Error("kept a name, price or group lookup for the removed provider")
	}
}

// A plugin no longer needs its -plugin suffix once the user's own
// provider with its ID has gone. The plugin stays signed in.
func TestHeldListPluginAfterRemoval(t *testing.T) {
	unprefixedHome(t, Provider{ID: "fakeco", Models: []string{"mine"}})
	t.Setenv("MAGPIE_BUN", "")
	for name, data := range map[string]string{
		"plugins.json":     `{"plugins":[{"spec":"fakeco-example-local"}]}`,
		"plugin-auth.json": `{"fakeco":{"type":"api","key":"example-key-123"}}`,
	} {
		if err := os.WriteFile(filepath.Join(settings.Dir(), name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plugin.UseCached([]plugin.Provider{{ID: "fakeco", Spec: "fakeco-example-local", Name: "Fake",
		Methods:  []plugin.Method{{Type: "api", Label: "API key"}},
		Accounts: []plugin.Account{{Key: "fakeco", Type: "api"}},
		Models:   []plugin.Model{{ID: "fake-1", Name: "Fake One"}},
	}})
	t.Cleanup(func() { plugin.UseCached(nil) })
	has := func(id string) bool {
		return slices.ContainsFunc(providerEntries(), func(e Entry) bool { return e.ID == id+"/fake-1" })
	}
	if !has("fakeco-plugin") {
		t.Fatal("plugin not signed in")
	}
	Changed()
	release := holdForRecovery(t)
	start := StampNow()
	if !has("fakeco-plugin") {
		t.Fatal("missing plugin beside the custom provider")
	}
	swapListFile(t, file{})
	expireStamp()
	if StampNow() == start {
		t.Fatal("missed the removal")
	}
	if !has("fakeco") {
		t.Error("plugin kept its old ID")
	}
	release()
	expireHeldList()
	defer Hold()()
	if !has("fakeco") || has("fakeco-plugin") {
		t.Error("kept entries with the wrong plugin ID")
	}
}

func TestHeldListAfterAutoGroupSwitch(t *testing.T) {
	for _, tc := range []struct {
		name            string
		on, brieflyBack bool
	}{
		{"enable", true, false}, {"disable", false, false},
		{"enable/restored", true, true}, {"disable/restored", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unprefixedHome(t,
				Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}},
				Provider{ID: "ocg", Models: []string{"kimi-k3.1-pro"}},
			)
			if !tc.on {
				if err := SetAutoGroups(false); err != nil {
					t.Fatal(err)
				}
			}
			found := func() bool {
				return slices.ContainsFunc(Groups(), func(g Group) bool { return g.ID == "auto-kimi-k3-1-pro" })
			}
			old := load()
			old.NoAutoGroups = tc.on
			switchFile := swapListFile(t, old)
			release := holdForRecovery(t)
			memo := filememo.Hold()
			defer memo()
			start := StampNow()
			if found() == tc.on {
				t.Fatal("wrong group state before the switch")
			}
			switchFile()
			expireStamp()
			if StampNow() == start {
				t.Fatal("outside write not seen")
			}
			// Entries see the new file, but Groups can read the old
			// one while it is briefly back, under the same stamp.
			providerEntries()
			built := entriesBuilt.Load()
			if tc.brieflyBack {
				restore := swapListFile(t, old)
				found()
				restore()
			} else if found() != tc.on {
				t.Error("rebuilt groups from the old file")
			}
			memo()
			release()
			defer Hold()()
			defer filememo.Hold()()
			if AutoGroupsOn() != tc.on || found() != tc.on {
				t.Error("wrong group state on the next request")
			}
			expireHeldList()
			if found() != tc.on {
				t.Error("kept the old group setting for the new file")
			}
			if !tc.brieflyBack && entriesBuilt.Load() != built {
				t.Error("rebuilt entries for the same file")
			}
		})
	}
}

func TestHeldListAfterDisabledModelsChange(t *testing.T) {
	for _, change := range []string{"enable", "disable"} {
		for _, when := range []string{"before", "after"} {
			t.Run(change+"/"+when, func(t *testing.T) {
				unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}})
				write := func(off bool) {
					b := `{}`
					if off {
						b = `{"disabledModels":["kc/k3.1-pro"]}`
					}
					if err := os.WriteFile(settings.Path(), []byte(b), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				off := change == "disable"
				write(!off)
				release := holdForRecovery(t)
				start := StampNow()
				finish := func() {}
				if when == "before" {
					if hasKimiEntry(providerEntries()) != off {
						t.Fatal("wrong model list before the write")
					}
				} else {
					// Both reads finish after the outside write was seen.
					list, unknown := readDisabled()
					old := settings.Shared()
					d, dd := heldBuilding(t, "disabled", disabledRead{list, unknown})
					s, sd := heldBuilding(t, "settings", &old)
					finish = sync.OnceFunc(func() { d(); s(); <-dd; <-sd })
					defer finish()
				}
				write(off)
				expireStamp()
				if StampNow().roots[1] == start.roots[1] {
					t.Fatal("settings change not seen")
				}
				finish()
				if hasKimiEntry(providerEntries()) == off {
					t.Error("built entries with the old disabled models")
				}
				if slices.Contains(heldSettingsRef().DisabledModels, "kc/k3.1-pro") != off {
					t.Error("still holding the old settings")
				}
				release()
				expireHeldList()
				defer Hold()()
				if hasKimiEntry(providerEntries()) == off {
					t.Error("kept the old disabled models for the new settings")
				}
			})
		}
	}
}

func TestHeldListAfterSameAsChange(t *testing.T) {
	sameAsHome(t)
	release := holdForRecovery(t)
	check := func(want ...string) {
		t.Helper()
		e, ok := entryIn(providerEntries(), "wb/ds.4.1(WB)")
		if !ok || !slices.Equal(e.Efforts, want) {
			t.Errorf("found model = %t, levels %v, want %v", ok, e.Efforts, want)
		}
	}
	change := func(data string, want ...string) {
		t.Helper()
		if err := os.WriteFile(settings.Path(), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		expireStamp()
		StampNow()
		check(want...)
		release()
		release = Hold()
		check(want...)
	}
	defer func() { release() }()
	check()
	change(`{"modelSameAs":{"wb/ds.4.1(WB)":"deepseek-v4.1-flash"}}`, "high", "max")
	change(`{}`)
}

// StampNow sees the new file, but All reads the old one while it is
// briefly back. The next request must look again even inside a second.
func TestHeldListFileBetweenRequests(t *testing.T) {
	for _, key := range []string{"all", "entries", "reread"} {
		t.Run(key, func(t *testing.T) {
			unprefixedHome(t, Provider{ID: "kc", Models: []string{"k3.1-pro"}})
			old := load()
			release := holdForRecovery(t)
			memo := filememo.Hold()
			defer memo()
			if key == "reread" {
				if !hasKimiEntry(providerEntries()) {
					t.Fatal("missing original model")
				}
				expireStamp()
			}
			if err := os.WriteFile(Path(), []byte(`{"providers":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			StampNow()
			restore := swapListFile(t, old)
			if key != "reread" {
				past := time.Now().Add(-time.Hour) // old enough for filememo to hold the parse
				if err := os.Chtimes(Path(), past, past); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := findIn(All(), "kc"); err != nil {
				t.Fatal(err)
			}
			if key == "entries" && !hasKimiEntry(providerEntries()) {
				t.Fatal("expected the old file's model")
			}
			restore()
			if key == "reread" {
				// Entries can take the old All even though the last
				// reads of both parses see the new file again.
				providerEntries()
				ownStored()
				storedFile()
			}
			memo()
			release()

			defer filememo.Hold()()
			release = Hold()
			defer release()
			if _, err := findIn(All(), "kc"); err == nil {
				t.Error("the next request saw the removed provider")
			}
			if hasKimiEntry(providerEntries()) {
				t.Error("the next request listed the removed model")
			}
			expireHeldList()
			release()
			defer Hold()()
			if hasKimiEntry(providerEntries()) {
				t.Error("kept the removed model for the new file")
			}
		})
	}
}

// FileError and the list use different parses but share a missing-file
// lookup. A second read can find the file briefly back (#11596).
func TestHeldListAfterMissingFile(t *testing.T) {
	for _, when := range []string{"temporary", "missing", "restored"} {
		t.Run(when, func(t *testing.T) {
			unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}})
			move := func(from, to string) {
				t.Helper()
				if err := os.Rename(Path()+from, Path()+to); err != nil {
					t.Fatal(err)
				}
			}
			release := holdForRecovery(t)
			memo := filememo.Hold()
			defer memo()
			if !hasKimiEntry(providerEntries()) {
				t.Fatal("missing original model")
			}
			move("", ".removed")
			expireStamp()
			if StampNow().roots[0].ok {
				t.Fatal("missed the removal")
			}
			if err := FileError(); err != nil {
				t.Fatal(err)
			}
			if when != "missing" {
				move(".removed", "")
			}
			providerEntries()
			if when == "temporary" {
				move("", ".removed")
			}
			built := entriesBuilt.Load()
			memo()
			release()

			defer Hold()()
			defer filememo.Hold()()
			check := func(where string) {
				t.Helper()
				_, err := findIn(All(), "kc")
				listed := hasKimiEntry(providerEntries())
				_, _, resolved := Resolve("kc/k3.1-pro")
				want := when == "restored"
				if (err == nil) != want || listed != want || resolved != want {
					t.Errorf("%s: provider %t, listed %t, resolved %t, want %t", where, err == nil, listed, resolved, want)
				}
			}
			check("next request")
			expireHeldList()
			check("after expiry")
			if when == "missing" && entriesBuilt.Load() != built {
				t.Error("rebuilt entries for a file still missing")
			}
		})
	}
}

// A second reader has read the old file after timing out on the first.
// A third reads the entries while the catalog has stayed held throughout.
// The second can finish on either side of the third noticing the write.
func TestHeldListRecoveryAcrossOutsideWrite(t *testing.T) {
	for _, when := range []string{"before", "after"} {
		t.Run(when, func(t *testing.T) {
			unprefixedHome(t, Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}})
			first, release := stallProviderList(t)
			start := StampNow()
			old := allProviders()
			if _, err := findIn(old, "kc"); err != nil {
				t.Fatal(err)
			}
			resume, done := heldBuilding(t, "all", old)
			finish := sync.OnceFunc(func() { resume(); <-done })
			defer finish()
			if when == "before" {
				finish()
			}
			if err := os.WriteFile(Path(), []byte(`{"providers":[]}`), 0o600); err != nil {
				t.Fatal(err)
			}
			expireStamp()
			built := entriesBuilt.Load()
			es := heldEntries(func() []Entry {
				finish()
				return buildEntries()
			})
			if now := StampNow(); now.roots[0] == start.roots[0] || now.gen != start.gen || now.fgen != start.fgen {
				t.Fatal("expected only an outside write to the providers' file")
			}
			check := func(where string, es []Entry) {
				if hasKimiEntry(es) {
					t.Errorf("%s returned the removed model", where)
				}
			}
			check("first look after the write", es)
			first()
			check("second look", providerEntries())
			release()
			defer Hold()()
			check("next request", providerEntries())
			if n := entriesBuilt.Load() - built; n != 1 {
				t.Errorf("built entries %d times after the write, want 1", n)
			}
		})
	}
}

// In #11596 each look at the list, even to spell a group's name, could
// wait five seconds on the same build, past the 30s routing deadline.
func TestHeldListRecoveredForAutoGroup(t *testing.T) {
	unprefixedHome(t,
		Provider{ID: "kc", Catalog: "kimi-code-plan-global", Models: []string{"k3.1-pro"}},
		Provider{ID: "ocg", Models: []string{"kimi-k3.1-pro"}},
		Provider{ID: "rl", Catalog: "relay", Models: []string{"k3.1-pro"}},
	)
	holdForRecovery(t)
	started, resume, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		heldEntries(func() []Entry {
			heldOf("all", func() []Provider {
				close(started)
				<-resume
				return []Provider{{ID: "first"}}
			})
			return []Entry{{ID: "first/model"}}
		})
	}()
	<-started
	finish := sync.OnceFunc(func() { close(resume); <-done })
	defer finish()
	before := AllBuilt.Load()
	g := foundGroup(t, "auto-kimi-k3-1-pro")
	if g.Ref() != "auto/kimi-k3.1-pro" || !slices.Equal(g.Members, []string{"kc/k3.1-pro", "ocg/kimi-k3.1-pro"}) {
		t.Fatalf("got %s with members %v", g.Ref(), g.Members)
	}
	if p, m, ok := Resolve(g.Ref()); !ok || p.ID != "kc" || m != "k3.1-pro" {
		t.Fatalf("%s resolved to %s/%s, ok=%v", g.Ref(), p.ID, m, ok)
	}
	if n := AllBuilt.Load() - before; n != 1 {
		t.Errorf("built the provider list %d times while the first build was still busy, want 1", n)
	}
	// Even a hit in kept comes after another wait on the outer build.
	if es := heldOf("entries", func() []Entry { return nil }); len(es) == 0 {
		t.Error("the entries were not held while the first build was still busy")
	}
	finish()
	if _, err := findIn(All(), "kc"); err != nil {
		t.Fatal("the late first build displaced the recovered list")
	}
	expireHeldList() // the next request takes its entries from kept
	if es := providerEntries(); len(es) == 0 || es[0].ID != "kc/k3.1-pro" {
		t.Fatal("the late first build displaced the kept entries")
	}
}

func TestHeldListRecoveryLeavesOtherKeysAlone(t *testing.T) {
	holdForRecovery(t)
	resume, done := heldBuilding(t, "other", 1)
	defer func() { resume(); <-done }()
	for _, want := range []int{2, 3} {
		if got := heldOf("other", func() int { return want }); got != want {
			t.Fatalf("got %d for another key, want independent build %d", got, want)
		}
	}
}

// A write before the independent read counts for the first builder
// alone. Hold the waiter at registration so the write precedes its timer.
func TestHeldListRecoveryAfterWrite(t *testing.T) {
	stallProviderList(t)
	f := listInFlight().building
	var builds atomic.Int64
	result := func() <-chan []Provider {
		f.mu.Lock()
		defer f.mu.Unlock()
		out := heldWaiting(t, "all", &builds, []Provider{{ID: "after"}})
		Changed()
		return out
	}()
	if got := (<-result)[0].ID; got != "after" || builds.Load() != 1 {
		t.Fatalf("got %q after the write, built %d times", got, builds.Load())
	}
	if got := readListOrBuild("again"); got != "after" {
		t.Fatalf("lost the list built after the write: %q", got)
	}
}

func TestHeldListRecoveryInvalidated(t *testing.T) {
	for name, write := range map[string]func(){"provider": Changed, "plugin": dropHeld, "file": filememo.Forget} {
		t.Run(name, func(t *testing.T) {
			stallProviderList(t)
			heldOf("all", func() []Provider {
				write()
				return []Provider{{ID: "before"}}
			})
			if got := readListOrBuild("after"); got != "after" {
				t.Fatalf("kept %q across a write during the build", got)
			}
			if got := readListOrBuild("again"); got != "after" {
				t.Fatalf("the next build wasn't kept: %q", got)
			}
		})
	}
}

// A second independent read can finish before both the first builder
// and another waiter. Neither late answer can take the next build's place.
func TestHeldListRecoveryOutOfOrder(t *testing.T) {
	first, _ := stallProviderList(t)
	old := listInFlight()
	second := pauseListBuild(t, "second")
	readListOrBuild("winner")
	if got := readListOrBuild("again"); got != "winner" {
		t.Fatalf("lost the first finished list: %q", got)
	}
	expireHeldList()
	next := pauseListBuild(t, "next")
	current := listInFlight()
	first()
	if old.fresh && old.v.([]Provider)[0].ID == "first" {
		t.Error("the old build gave its own list to waiters")
	}
	if current == nil || current == old || listInFlight() != current {
		t.Fatal("the late build displaced the next one")
	}
	next()
	second()
	if got := readListOrBuild("again"); got != "next" {
		t.Fatalf("got %q after the late recovery, want next", got)
	}
}

func TestHeldListRecoveryReleased(t *testing.T) {
	first, release := stallProviderList(t)
	heldOf("all", func() []Provider {
		release()
		return []Provider{{ID: "released"}}
	})
	first()
	if got := readListOrBuild("outside"); got != "outside" {
		t.Fatalf("without Hold got %q", got)
	}
	defer Hold()()
	if got := readListOrBuild("next"); got != "next" {
		t.Fatalf("kept %q without Hold", got)
	}
}

// Even if the environment is back where it started, discovery may have
// read files under the intervening HOME.
func TestHeldListRecoveryAcrossHomes(t *testing.T) {
	t.Setenv("MAGPIE_HOLD_TEST", "one")
	first, release := stallProviderList(t)
	heldEntries(func() []Entry {
		heldOf("all", func() []Provider {
			release()
			t.Setenv("MAGPIE_HOLD_TEST", "two")
			Hold()()
			t.Setenv("MAGPIE_HOLD_TEST", "one")
			t.Cleanup(Hold())
			return []Provider{{ID: "mixed"}}
		})
		return []Entry{{ID: "mixed/model"}}
	})
	first()
	if got := readListOrBuild("new"); got != "new" {
		t.Fatalf("kept %q across environments", got)
	}
	if es := heldEntries(func() []Entry { return nil }); len(es) != 0 {
		t.Fatalf("kept %q across environments", es[0].ID)
	}
}

// The first reader can lose its call between taking the stamp and
// looking in kept. It then reads another home's entries. Let it finish
// before the new reader back home, in the very same kept window.
func TestHeldEntriesChangeHomeAfterStamp(t *testing.T) {
	const home = "MAGPIE_HOLD_TEST"
	t.Setenv(home, "one")
	release := holdForRecovery(t)
	read, resume, done := make(chan string, 1), make(chan struct{}), make(chan struct{})
	kept.Lock()
	go func() {
		defer close(done)
		heldEntries(func() []Entry {
			id := os.Getenv(home)
			read <- id
			<-resume
			return []Entry{{ID: id}}
		})
	}()
	finish := sync.OnceFunc(func() { close(resume); <-done })
	defer finish()
	for deadline := time.Now().Add(10 * time.Second); ; {
		held.Lock()
		stamped := !held.stampAt.IsZero() && heldFlight["entries"] != nil
		held.Unlock()
		if stamped {
			break
		}
		if time.Now().After(deadline) {
			kept.Unlock()
			t.Fatal("the first reader never took its stamp")
		}
		runtime.Gosched()
	}
	release()
	t.Setenv(home, "two")
	release = Hold()
	kept.Unlock()
	id := <-read
	release()
	if id != "two" {
		t.Fatalf("the first reader saw %q, want two", id)
	}
	t.Setenv(home, "one")
	defer Hold()()
	es := heldEntries(func() []Entry {
		finish()
		return []Entry{{ID: "one"}}
	})
	if got := es[0].ID; got != "one" {
		t.Errorf("new reader built one but returned %q", got)
	}
	again := func() []Entry { return []Entry{{ID: "rebuilt"}} }
	if got := heldOf("entries", again)[0].ID; got != "one" {
		t.Errorf("held %q after returning home, want one", got)
	}
	expireHeldList()
	if got := heldEntries(again)[0].ID; got != "one" {
		t.Errorf("kept %q after returning home, want one", got)
	}
}

func TestHeldListRecoveryPanic(t *testing.T) {
	first, _ := stallProviderList(t)
	func() {
		defer func() {
			if recover() != "discovery" {
				t.Fatal("lost the builder's panic")
			}
		}()
		heldOf("all", func() []Provider { panic("discovery") })
	}()
	first()
	if got := readListOrBuild("again"); got != "first" {
		t.Fatalf("a failed recovery displaced the first build: %q", got)
	}
}
