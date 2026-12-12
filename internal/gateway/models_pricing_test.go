package gateway

import (
	"encoding/json"
	"maps"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/provider"
)

// cleary5779 on Discord: an agent built on magpie reads /v1/models and
// shows what a call costs. Each model magpie knows a price of carries it
// as OpenRouter's list does, USD a token as decimal strings, at the price
// the Usage page counts it at; a model no price is known for has no
// pricing at all, never a 0.
func TestModelsListPricing(t *testing.T) {
	fresh(t)
	os.MkdirAll(filepath.Dir(catalog.CachePath()), 0o755)
	if err := os.WriteFile(catalog.CachePath(), []byte(`{"anthropic":{"id":"anthropic","models":{
		"claude-sonnet-4-5":{"id":"claude-sonnet-4-5","cost":{"input":3,"output":15,"cache_read":0.3,"cache_write":3.75,"cache_write_1h":7}},
		"claude-opus-5-5":{"id":"claude-opus-5-5","cost":{"input":4,"output":20,"cache_read":0.2,"cache_write":5}}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	catalog.Reset()
	t.Cleanup(catalog.Reset)
	if err := provider.Save(provider.Provider{ID: "a", Name: "A", Key: "k", Anthropic: "http://127.0.0.1:9/v1",
		Models: []string{"claude-sonnet-4-5", "claude-opus-5-5", "other-9", "free-9", "mystery-9"}}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SetModelPrice("a/other-9", &catalog.Price{Input: 3, Output: 15, CacheWrite: 3.75}); err != nil {
		t.Fatal(err)
	}
	if err := provider.SetModelPrice("a/free-9", &catalog.Price{}); err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.EffectivePrice("a", "mystery-9"); ok {
		t.Fatal("the fixture's unpriced model has a price; pick one no catalog prices")
	}
	get := func(path, addr string) []byte {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		New().Handler().ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	var list struct {
		Data []map[string]json.RawMessage `json:"data"`
	}
	const here = "127.0.0.1:5000"
	if err := json.Unmarshal(get("/v1/models", here), &list); err != nil {
		t.Fatal(err)
	}
	byID := map[string]map[string]json.RawMessage{}
	for _, m := range list.Data {
		var id string
		json.Unmarshal(m["id"], &id)
		byID[id] = m
	}
	checkPricing := func(name string, raw json.RawMessage, want map[string]string) {
		t.Helper()
		var got map[string]string
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Errorf("%s pricing %s: %v", name, raw, err)
		} else if !maps.Equal(got, want) {
			t.Errorf("%s pricing = %v, want %v", name, got, want)
		}
	}
	// #9619: the hour's own price, even when it differs from twice the input.
	want := map[string]string{
		"prompt": "0.000003", "completion": "0.000015", "input_cache_read": "0.0000003",
		"input_cache_write": "0.00000375", "input_cache_write_1h": "0.000007",
	}
	priced, ok := byID["a/claude-sonnet-4-5"]
	if !ok {
		t.Fatalf("a/claude-sonnet-4-5 isn't listed: %v", byID)
	}
	checkPricing("a/claude-sonnet-4-5", priced["pricing"], want)
	if _, ok := priced["magpie_price"]; ok {
		t.Error("magpie_price told to a list that didn't ask for it")
	}
	// The catalog supplies the missing hourly rate for Claude alone.
	for id, price := range map[string]map[string]string{
		"a/claude-opus-5-5": {
			"prompt": "0.000004", "completion": "0.00002", "input_cache_read": "0.0000002",
			"input_cache_write": "0.000005", "input_cache_write_1h": "0.000008",
		},
		"a/other-9": {"prompt": "0.000003", "completion": "0.000015", "input_cache_write": "0.00000375"},
		"a/free-9":  {"prompt": "0", "completion": "0"},
	} {
		checkPricing(id, byID[id]["pricing"], price)
	}
	unpriced, ok := byID["a/mystery-9"]
	if !ok {
		t.Fatalf("a/mystery-9 isn't listed: %v", byID)
	}
	if p, ok := unpriced["pricing"]; ok {
		t.Errorf("a model no price is known for has pricing %s", p)
	}

	// the model asked for alone says the same
	var one map[string]json.RawMessage
	json.Unmarshal(get("/v1/models/a/claude-sonnet-4-5", here), &one)
	checkPricing("GET /v1/models/a/claude-sonnet-4-5", one["pricing"], want)
	one = nil
	json.Unmarshal(get("/v1/models/a/mystery-9", here), &one)
	if len(one) == 0 {
		t.Fatal("GET /v1/models/a/mystery-9 answered no model")
	}
	if p, ok := one["pricing"]; ok {
		t.Errorf("GET /v1/models/a/mystery-9 has pricing %s", p)
	}

	// At the handler, a request from elsewhere without lanGuard's
	// sharedWith mark gets the model but no prices.
	for _, path := range []string{"/v1/models", "/v1/models/a/claude-sonnet-4-5"} {
		found := false
		for _, m := range modelRowsOf(t, get(path, "192.0.2.1:5000")) {
			if m["id"] == "a/claude-sonnet-4-5" {
				found = true
			}
			if p, ok := m["pricing"]; ok {
				t.Errorf("%s told an unshared caller %s's pricing %v", path, m["id"], p)
			}
		}
		if !found {
			t.Errorf("%s didn't return a/claude-sonnet-4-5", path)
		}
	}
}

func TestOpenRouterPricingCacheWrites(t *testing.T) {
	for _, tc := range []struct {
		price catalog.Price
		want  map[string]string
	}{
		{catalog.Price{CacheWrite1h: 7},
			map[string]string{"prompt": "0", "completion": "0", "input_cache_write_1h": "0.000007"}},
		{catalog.Price{CacheWrite: 2, CacheWrite1h: -1},
			map[string]string{"prompt": "0", "completion": "0", "input_cache_write": "0.000002"}},
		{catalog.Price{Input: 3, Tiers: []catalog.Tier{{Above: 200000, CacheWrite1h: 7}}},
			map[string]string{"prompt": "0.000003", "completion": "0"}},
	} {
		if got := catalog.OpenRouterPricing(tc.price); !maps.Equal(got, tc.want) {
			t.Errorf("OpenRouterPricing(%+v) = %v, want %v", tc.price, got, tc.want)
		}
	}
}

// A price a million tokens is written a token by moving the decimal
// point: no float's rounding, no exponent.
func TestPerToken(t *testing.T) {
	for in, want := range map[float64]string{0: "0", 3: "0.000003", 0.3: "0.0000003", 3.75: "0.00000375",
		15: "0.000015", 1234567: "1.234567", 12345678.9: "12.3456789", 0.075: "0.000000075"} {
		if got := catalog.PerToken(in); got != want {
			t.Errorf("PerToken(%v) = %s, want %s", in, got, want)
		}
	}
	// a user's free price is known: both parts there, at 0
	if got := catalog.OpenRouterPricing(catalog.Price{}); !maps.Equal(got, map[string]string{"prompt": "0", "completion": "0"}) {
		t.Errorf("a free model's pricing: %v", got)
	}
}
