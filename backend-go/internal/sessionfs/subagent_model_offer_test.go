package sessionfs

import (
	"path/filepath"
	"reflect"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// The models a call's models selectors narrow are the profile's offer: a model that fails the
// model rules is not in it, the entries keep their scope, and they are ProfileModels' entries.
func TestSubagentModelOfferIsTheProfilesSharedOffer(t *testing.T) {
	spec := layouttest.Spec{
		Models:   isolationModels(),
		Profiles: map[string]map[string]any{"dev/coder": {"models": []string{"m/a", "m/b", "m/c"}, "toolset": "coding/default"}},
		Native:   map[string]any{"async": map[string]any{}, "subagent": map[string]any{"model_choice": true, "agents": map[string]any{"x": map[string]any{"description": "d", "instructions": "p"}}}},
	}
	location, fixture := layoutLocation(t, spec)
	corrupt(t, modelFileOf(fixture, "m/a"))
	config, err := LoadSessionConfig(location, "", "")
	if err != nil {
		t.Fatal(err)
	}
	offer := config.NativeSubagent.ProfileModelOffer
	if offer == nil || !reflect.DeepEqual(offer.IDs(), []string{"m/b", "m/c"}) {
		t.Fatalf("offer = %v", offer)
	}
	for _, entry := range offer.Entries() {
		if config.NativeSubagent.ProfileModels[entry.ID()] != entry.Path || entry.Scope == "" {
			t.Fatalf("offer entry %+v is not ProfileModels' %q or has no scope", entry, config.NativeSubagent.ProfileModels[entry.ID()])
		}
	}
	if len(config.NativeSubagent.ProfileModels) != offer.Len() {
		t.Fatalf("ProfileModels %v and offer %v differ", config.NativeSubagent.ProfileModels, offer.IDs())
	}

	spec.Native = map[string]any{"async": map[string]any{}, "subagent": map[string]any{"agents": map[string]any{"x": map[string]any{"description": "d", "instructions": "p"}}}}
	location, _ = layoutLocation(t, spec)
	if config, err = LoadSessionConfig(location, "", ""); err != nil {
		t.Fatal(err)
	}
	if config.NativeSubagent.ProfileModelOffer != nil || config.NativeSubagent.ProfileModels != nil {
		t.Fatalf("model_choice off: offer %v, models %v", config.NativeSubagent.ProfileModelOffer, config.NativeSubagent.ProfileModels)
	}
}

// A profile's own models are not offered to sub-agents, by models either.
func TestSubagentModelOfferLeavesOutOwnModels(t *testing.T) {
	o := newOwnModelFixture(t, `{"models":["openai/default","profile:openai/fast"],"toolset":"dev/t"}`)
	wsPut(t, filepath.Join(o.f.global, "tools", "dev", "t.json"), `{"native":{"async":{},"subagent":{"model_choice":true,"agents":{"a":{"description":"d","instructions":"p"}}}}}`)
	config := o.mustLoad(t, "dev/coder")
	offer := config.NativeSubagent.ProfileModelOffer
	if offer == nil || !reflect.DeepEqual(offer.IDs(), []string{"openai/default"}) {
		t.Fatalf("offer = %v", offer)
	}
	if entry, _ := offer.Get("openai/default"); entry.Path != o.base {
		t.Fatalf("offered openai/default is %q, want %q", entry.Path, o.base)
	}
}
