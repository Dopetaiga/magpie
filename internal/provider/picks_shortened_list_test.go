package provider

import (
	"slices"
	"testing"
)

// A vendor's list that comes back shorter, and a save made while it is,
// doesn't turn the models it dropped-and-restored into new ones beside
// the user's picks: the snapshot keeps what the user saw and left
// unpicked, so listing them again leaves them out as it did (#10329,
// xinxinxiaoxin's table: A/B/C → A → save → A/B/C grew the picks to all
// of it; without the save, A alone stayed served).
func TestSaveUnderAShortenedListKeepsSeenAndUnpicked(t *testing.T) {
	autolistHome(t)
	r := newRelayList(t, "gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra")
	if err := Save(Provider{ID: "relay", Name: "Relay", Chat: r.srv.URL + "/v1", Key: "sk-relay"}); err != nil {
		t.Fatal(err)
	}
	refetchRelay(t, "relay")
	if err := SetModels("relay", []string{"gpt-6.3-astra"}); err != nil {
		t.Fatal(err)
	}
	if got := servedIDs(t, "relay"); !slices.Equal(got, []string{"gpt-6.3-astra"}) {
		t.Fatalf("picked: %v", got)
	}

	// the vendor's list shortens to the pick, and the user saves the same
	// picks once — the report's step 4, the editor's or CLI's SavePicks,
	// a pick made just now rather than a Save for something else
	r.set("gpt-6.3-astra")
	refetchRelay(t, "relay")
	if err := SavePicks(mustProvider(t, "relay")); err != nil {
		t.Fatal(err)
	}
	saved, _ := Find("relay")
	if !slices.Equal(saved.PickedFrom, []string{"gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra"}) {
		t.Fatalf("PickedFrom after the save shrank: %v", saved.PickedFrom)
	}

	// the list comes back: the two the user left unpicked stay out
	r.set("gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra")
	refetchRelay(t, "relay")
	if got := servedIDs(t, "relay"); !slices.Equal(got, []string{"gpt-6.3-astra"}) {
		t.Fatalf("after the list came back: %v, want the pick alone", got)
	}

	// the control, without the save under the shortened list: the same
	// restore leaves the pick alone served, as the report's other row
	autolistHome(t)
	r2 := newRelayList(t, "gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra")
	if err := Save(Provider{ID: "relay", Name: "Relay", Chat: r2.srv.URL + "/v1", Key: "sk-relay"}); err != nil {
		t.Fatal(err)
	}
	refetchRelay(t, "relay")
	if err := SetModels("relay", []string{"gpt-6.3-astra"}); err != nil {
		t.Fatal(err)
	}
	r2.set("gpt-6.3-astra")
	refetchRelay(t, "relay")
	r2.set("gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra")
	refetchRelay(t, "relay")
	if got := servedIDs(t, "relay"); !slices.Equal(got, []string{"gpt-6.3-astra"}) {
		t.Fatalf("control: %v", got)
	}

	// picking the two restored ones serves them, and a newer model
	// listed after rides in with them — picked before gpt-7 is listed
	if err := SetModels("relay", []string{"gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra"}); err != nil {
		t.Fatal(err)
	}
	if got := servedIDs(t, "relay"); !slices.Equal(got, []string{"gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra"}) {
		t.Fatalf("picked by hand: %v", got)
	}
	r2.set("gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra", "gpt-7")
	refetchRelay(t, "relay")
	if got := servedIDs(t, "relay"); !slices.Equal(got, []string{"gpt-7", "gpt-6.3-astra", "gpt-6.1-sol", "gpt-6.2-astra"}) {
		t.Fatalf("a new model beside full picks: %v", got)
	}
}

func mustProvider(t *testing.T, id string) Provider {
	t.Helper()
	p, err := Find(id)
	if err != nil {
		t.Fatal(err)
	}
	return *p
}
