package settings

import (
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/yetone/magpie/internal/testenv"
)

// The gateway's allow list asks SharedChecked on every request: an
// unchanged settings.json gives its settings without a copy, a change is
// read at once, and a file that doesn't parse and has no good backup is
// unknown (an error), as LoadChecked says, never an empty list.
func TestSharedCheckedReadsOnceAndKnowsUnknown(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	testenv.CompactEnv(t)
	var images []string
	wantImages := make(map[string]bool)
	for i := range 60 {
		model := fmt.Sprintf("p/m%d", i)
		images = append(images, fmt.Sprintf(`%q:true`, model))
		wantImages[model] = true
	}
	writeRaw(t, `{"allowIPs":["10.0.0.0/8","192.168.1.5"],"redactWords":["a","b"],"pickedModels":{"codex":["p/m1"]},"modelImages":{`+strings.Join(images, ",")+`}}`)
	check := func(s Settings, err error) Settings {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(s.AllowIPs, []string{"10.0.0.0/8", "192.168.1.5"}) ||
			!slices.Equal(s.RedactWords, []string{"a", "b"}) ||
			len(s.PickedModels) != 1 || !slices.Equal(s.PickedModels["codex"], []string{"p/m1"}) ||
			!maps.Equal(s.ModelImages, wantImages) {
			t.Fatalf("read allowIPs %v, redactWords %v, pickedModels %v, modelImages %v", s.AllowIPs, s.RedactWords, s.PickedModels, s.ModelImages)
		}
		return s
	}

	// The first read can return an owned copy. The next builds the
	// normalized settings that subsequent reads share.
	check(SharedChecked())
	n := Parses()
	check(SharedChecked())
	a, b := check(SharedChecked()), check(SharedChecked())
	x, y := check(LoadChecked()), check(LoadChecked())
	checkStorage := func(field string, first, second, own1, own2 any) {
		t.Helper()
		shared := reflect.ValueOf(first).UnsafePointer()
		if shared != reflect.ValueOf(second).UnsafePointer() {
			t.Errorf("SharedChecked copied %s", field)
		}
		p, q := reflect.ValueOf(own1).UnsafePointer(), reflect.ValueOf(own2).UnsafePointer()
		if p == shared || q == shared || p == q {
			t.Errorf("LoadChecked did not give each caller its own %s", field)
		}
	}
	checkStorage("AllowIPs", a.AllowIPs, b.AllowIPs, x.AllowIPs, y.AllowIPs)
	checkStorage("RedactWords", a.RedactWords, b.RedactWords, x.RedactWords, y.RedactWords)
	checkStorage("PickedModels", a.PickedModels, b.PickedModels, x.PickedModels, y.PickedModels)
	checkStorage("PickedModels[codex]", a.PickedModels["codex"], b.PickedModels["codex"], x.PickedModels["codex"], y.PickedModels["codex"])
	checkStorage("ModelImages", a.ModelImages, b.ModelImages, x.ModelImages, y.ModelImages)
	checkSharedReadCost(t)
	if got := Parses() - n; got != 0 {
		t.Errorf("an unchanged settings.json was parsed %d more times", got)
	}

	writeRaw(t, `{"allowIPs":["127.0.0.1"]}`)
	if s, err := SharedChecked(); err != nil || len(s.AllowIPs) != 1 || s.AllowIPs[0] != "127.0.0.1" {
		t.Fatalf("a change: %v, %v", s.AllowIPs, err)
	}
	writeRaw(t, `{"allowIPs":["127.0.0.1"`)
	if _, err := SharedChecked(); err == nil {
		t.Fatal("a file that doesn't parse read as known")
	}
	if _, err := LoadChecked(); err == nil {
		t.Fatal("LoadChecked disagrees")
	}
}

func checkSharedReadCost(t *testing.T) {
	t.Helper()
	// On Windows pathNow's three environment lookups allocate more for
	// longer values. Discount just those lookups so filememo's stat and
	// byte comparison and all settings work stay under the same limits.
	env := testing.AllocsPerRun(50, func() {
		os.Getenv("XDG_CONFIG_HOME")
		os.Getenv("HOME")
		os.Getenv("USERPROFILE")
	})
	cost := func(read func() (Settings, error)) float64 {
		return testing.AllocsPerRun(50, func() {
			if _, err := read(); err != nil {
				t.Fatal(err)
			}
		})
	}
	shared, copied := cost(SharedChecked), cost(LoadChecked)
	if env > shared || env > copied {
		t.Fatalf("environment lookups cost more than a read: %.0f allocations, SharedChecked %.0f, LoadChecked %.0f", env, shared, copied)
	}
	if shared-env > 6 || (shared-env)*4 > copied-env {
		t.Errorf("an unchanged file: SharedChecked %.0f allocations, LoadChecked %.0f, including %.0f for environment lookups, want no copy", shared, copied, env)
	}
}
