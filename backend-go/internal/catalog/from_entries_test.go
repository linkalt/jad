package catalog

import (
	"testing"
)

// An offer made from a narrowed catalog's entries is that offer: a scope prefix cannot reach the
// entry Merge left out as ambiguous, nor another scope's entry of an offered ID.
func TestFromEntriesKeepsOnlyTheEntries(t *testing.T) {
	merged := scopedFixture()
	listed, err := merged.Narrow(mustSelection(t, "global:openai/default", "local"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := listed.Narrow(mustSelection(t, "workspace:openai/default")); err != nil {
		t.Fatalf("the narrowed catalog still has the ambiguous entries, so this test proves nothing: %v", err)
	}
	offer := FromEntries("model", listed.Entries())
	if offer.Len() != 2 || len(offer.Skipped()) != 0 {
		t.Fatalf("offer = %v, skipped %v", offer.IDs(), offer.Skipped())
	}
	for _, refused := range []string{"workspace:openai/default", "global:local", "openai/mini"} {
		if _, err := offer.Narrow(mustSelection(t, refused)); err == nil {
			t.Fatalf("%s reached an entry that is not offered", refused)
		}
	}
	picked, err := offer.Narrow(mustSelection(t, "openai"))
	if entry, _ := picked.Get("openai/default"); err != nil || picked.Len() != 1 || entry.Path != "/g/openai/default.json" || entry.Scope != "global" {
		t.Fatalf("openai picked %v (%v)", picked.Entries(), err)
	}
	if all, err := offer.Narrow(mustSelection(t, "workspace:*")); err != nil || all.Len() != 1 || all.IDs()[0] != "local/llama" {
		t.Fatalf("workspace:* = %v (%v)", all, err)
	}
}

func mustSelection(t *testing.T, texts ...string) Selection {
	t.Helper()
	selection, err := Of(texts...)
	if err != nil {
		t.Fatal(err)
	}
	return selection
}
