package native

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

var sampleExtensionProfileListManifest = filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "profile_list.json")

// listingMessenger is a messenger that is also the profile lister of the catalog: the host's
// messenger implements ProfileLister, so the catalog wires the tool to it without a second port.
type listingMessenger struct {
	fakeMessenger
	lister *fakeProfileLister
}

func (m *listingMessenger) ListProfiles(ctx context.Context, execution tools.ExecutionContext, session string) (ProfileListResult, error) {
	return m.lister.ListProfiles(ctx, execution, session)
}

func profileListConfig(t *testing.T, lazy []string) sessionfs.SessionConfig {
	t.Helper()
	return sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		Profile:              "dev/coder",
		Profiles:             []string{"dev/coder"},
		ToolDefinitionPaths:  []string{sampleExtensionProfileListManifest, sampleLoadToolManifest},
		ExtensionProfileList: &sessionfs.ExtensionProfileListSettings{},
		NativeLoadTool:       &sessionfs.NativeLoadToolSettings{Lazy: lazy, SummaryBytes: 256, LoadMax: 16},
	}
}

func profileListCatalog(t *testing.T, config sessionfs.SessionConfig, messenger ProfileMessenger, set *tools.LazySet) *tools.Catalog {
	t.Helper()
	catalog, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}, Messenger: messenger, Lazy: set})
	if err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	return catalog
}

// Configured and not lazy, profile_list is an ordinary extension tool of the catalog, wired to the
// messenger's lister: a call reaches the lister with the run's execution and renders its profiles.
func TestProfileListIsBuiltFromTheCatalogAndReachesTheMessengersLister(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	messenger := &listingMessenger{fakeMessenger: fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, lister: lister}
	catalog := profileListCatalog(t, profileListConfig(t, nil), messenger, tools.NewLazySet(nil, 256, nil))
	row, found := routeRow(catalog, "profile_list")
	if !found || row.Lazy || row.Source != "extension" || row.ID != extensionProfileListToolID || !slices.Contains(responseToolNames(t, catalog), "profile_list") {
		t.Fatalf("route row = %+v (found %v), want an eager extension row sent to the model", row, found)
	}
	out := executeNamedCall(t, catalog, "profile_list", `{"session":"app/main","filter":["review"]}`)
	if strings.Contains(out, "lazy_tool_not_loaded") || !strings.Contains(out, "review/security") || strings.Contains(out, "dev/coder") {
		t.Fatalf("a call of the eager profile_list: %s", out)
	}
	if lister.calls() != 1 || lister.sessions[0] != "app/main" {
		t.Fatalf("lister saw sessions %v, want [app/main]", lister.sessions)
	}
}

// Without a lister the tool still builds and answers that profiles are unavailable, as profile_info
// does without an inspector.
func TestProfileListWithoutAListerAnswersUnavailable(t *testing.T) {
	catalog := profileListCatalog(t, profileListConfig(t, nil), &fakeMessenger{}, tools.NewLazySet(nil, 256, nil))
	if out := executeNamedCall(t, catalog, "profile_list", `{}`); !strings.Contains(out, "profile_unavailable") {
		t.Fatalf("profile_list without a lister: %s", out)
	}
}

// Named lazy, profile_list is not sent to the model, is a lazy row of the route, load_tool lists it
// with the first line of its description, a direct call is refused and a load_tool run reaches it.
func TestProfileListIsLazyWhenNamedAndRunsThroughLoadTool(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	messenger := &listingMessenger{fakeMessenger: fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}, lister: lister}
	config := profileListConfig(t, []string{"profile_list"})
	set := tools.NewLazySet(config.NativeLoadTool.Lazy, int(config.NativeLoadTool.SummaryBytes), nil)
	catalog := profileListCatalog(t, config, messenger, set)
	if slices.Contains(responseToolNames(t, catalog), "profile_list") {
		t.Fatal("the lazy profile_list is sent to the model")
	}
	row, found := routeRow(catalog, "profile_list")
	if !found || !row.Lazy || row.Source != "extension" {
		t.Fatalf("route row = %+v (found %v), want a lazy extension row", row, found)
	}
	pointer, _, _ := strings.Cut(profileListDescription, "\n")
	if listing := executeNamedCall(t, catalog, "load_tool", `{}`); !strings.Contains(listing, "profile_list — "+pointer) {
		t.Fatalf("load_tool does not list profile_list with its first line:\n%s", listing)
	}
	if direct := executeNamedCall(t, catalog, "profile_list", `{}`); !strings.Contains(direct, "lazy_tool_not_loaded") {
		t.Fatalf("a direct call of the lazy profile_list ran: %s", direct)
	}
	if lister.calls() != 0 {
		t.Fatalf("the refused direct call reached the lister %d times", lister.calls())
	}
	via := executeThroughLoadTool(t, catalog, "profile_list", `{"filter":["running"]}`)
	if strings.Contains(via, "lazy_tool_not_loaded") || !strings.Contains(via, "dev/coder") || strings.Contains(via, "review/security") {
		t.Fatalf("load_tool run of profile_list: %s", via)
	}
	if lister.calls() != 1 {
		t.Fatalf("the load_tool run reached the lister %d times, want 1", lister.calls())
	}
}

// A configured profile_list needs its definition file, as every extension tool does.
func TestProfileListNeedsItsDefinition(t *testing.T) {
	config := profileListConfig(t, nil)
	config.ToolDefinitionPaths = []string{sampleLoadToolManifest}
	_, err := BuildCatalogWith(config, CatalogDeps{Launcher: &fakeLauncher{}})
	want := "tools.extension.profile_list is configured but extension.profile_list is missing from tool_definition_paths"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err %v, want %q", err, want)
	}
}
