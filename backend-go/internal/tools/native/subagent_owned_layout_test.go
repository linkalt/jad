package native

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/sessionfs/layouttest"
	"jad/backend-go/internal/tools"
)

// ownedLayout is a session loaded from real layout files, built into a catalog with the fake launcher.
// The owner's profile has a load_tool whose payload is decide_systemone. Its agents use shared toolsets
// that carry a load_tool of their own: finder's and denied's lists web_search, docs' lists
// decide_systemone only, so the three show how a payload is the agent's own and how it narrows.
type ownedLayout struct {
	catalog  *tools.Catalog
	launcher *fakeLauncher
	config   sessionfs.SessionConfig
	searches *atomic.Int32
}

func buildOwnedLayout(t *testing.T, profileTools map[string]any) *ownedLayout {
	t.Helper()
	f := &ownedLayout{launcher: &fakeLauncher{}, searches: &atomic.Int32{}}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		f.searches.Add(1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"results":[{"title":"Layout search hit","url":"https://example.com/hit","content":"found"}]}`))
	}))
	t.Cleanup(server.Close)
	sample := func(kind, name string) string {
		path, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "sample", "tools", kind, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	agents := map[string]any{
		"finder": map[string]any{"toolset": "extra/search"},
		"denied": map[string]any{"toolset": "extra/search", "tools": map[string]any{"deny": []any{"web_search"}}},
		"docs":   map[string]any{"toolset": "extra/other"},
	}
	spec := layouttest.Spec{
		ToolDefinitionPaths: []string{sample("native", "subagent"), sample("native", "load_tool"), sample("native", "async"), sample("extension", "web_search"), sample("extension", "decide_systemone"), sample("extension", "read_image")},
		Native: map[string]any{
			"subagent":  map[string]any{"agents": agents},
			"load_tool": map[string]any{"toolset": []any{"extra/ownerpayload"}},
		},
	}
	if profileTools != nil {
		spec.ProfileExtra = map[string]any{"tools": profileTools}
	}
	fixture := layouttest.Write(t, spec)
	search, err := json.Marshal(map[string]any{"extension": map[string]any{"web_search": map[string]any{"provider": "searxng", "base_url": server.URL + "/search"}}})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"extra/ownerpayload": `{"extension":{"decide_systemone":{}}}`,
		"extra/search":       `{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/web"]}}}`,
		"extra/web":          string(search),
		"extra/other":        `{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/decide"]}}}`,
		"extra/decide":       `{"extension":{"decide_systemone":{}}}`,
	}
	for id, text := range files {
		path := filepath.Join(fixture.GlobalDir, "tools", filepath.FromSlash(id)+".json")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	root, err := sessionfs.Load(sessionfs.LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatal(err)
	}
	location, err := sessionfs.Resolve(root.Roots, "local:"+fixture.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if f.config, err = sessionfs.LoadSessionSettings(location, "dev/coder", ""); err != nil {
		t.Fatal(err)
	}
	if f.catalog, err = BuildCatalogWith(f.config, CatalogDeps{Launcher: f.launcher, Lazy: tools.NewLazySet(f.config.LazyTools(), int(f.config.NativeLoadTool.SummaryBytes), nil)}); err != nil {
		t.Fatalf("BuildCatalogWith: %v", err)
	}
	return f
}

func (f *ownedLayout) child(t *testing.T, agent string) *tools.Catalog {
	t.Helper()
	return launchUnder(t, f.catalog, f.launcher, agent, nil).Tools
}

// A shared toolset an agent names can carry a load_tool that lists payload toolsets: loaded from the real
// layout, the agent's child gets that toolset's own payload as its lazy tools, reached only through its own
// load_tool, and the owner's view (its catalog, its load_tool and its lazy list) is what it was without it.
func TestLayoutAgentToolsetPayloadIsTheChildsOwnLazyTool(t *testing.T) {
	f := buildOwnedLayout(t, nil)

	// The owner: no web_search anywhere, its load_tool lists its own payload only.
	if f.catalog.Has("web_search") || !f.catalog.Has(sessionfs.LoadToolName) {
		t.Fatalf("the owner's catalog = %v, want load_tool and no web_search", toolNames(f.catalog))
	}
	if listed := executeNamedCall(t, f.catalog, sessionfs.LoadToolName, `{}`); !strings.Contains(listed, "decide_systemone") || strings.Contains(listed, "web_search") {
		t.Errorf("the owner's load_tool lists %s, want decide_systemone only", listed)
	}

	// The finder: the toolset's payload is its lazy tool, run through its own load_tool, never directly.
	finder := f.child(t, "finder")
	array := responseToolNames(t, finder)
	if !slices.Contains(array, sessionfs.LoadToolName) || !slices.Contains(array, "read_image") || slices.Contains(array, "web_search") {
		t.Fatalf("finder's tools array = %v, want load_tool and its eager read_image, not the lazy web_search", array)
	}
	if listed := executeNamedCall(t, finder, sessionfs.LoadToolName, `{}`); !strings.Contains(listed, "web_search") || strings.Contains(listed, "decide_systemone") {
		t.Errorf("finder's load_tool lists %s, want web_search only", listed)
	}
	if out := executeNamedCall(t, finder, "web_search", `{"query":"go"}`); !strings.Contains(out, "lazy_tool_not_loaded") || f.searches.Load() != 0 {
		t.Errorf("a direct call of the lazy web_search = %s (searches %d), want refused", out, f.searches.Load())
	}
	if out := executeThroughLoadTool(t, finder, "web_search", `{"query":"go"}`); !strings.Contains(out, "Layout search hit") || f.searches.Load() != 1 {
		t.Errorf("load_tool run of web_search = %s (searches %d), want one search", out, f.searches.Load())
	}
	// The owner's own lazy tool is not the agent's: its payload is not in the finder's loader.
	if out := executeThroughLoadTool(t, finder, "decide_systemone", `{}`); !strings.Contains(out, "unknown_lazy_tool") {
		t.Errorf("finder's load_tool run of the owner's decide_systemone = %s, want unknown_lazy_tool", out)
	}

	// Another agent's toolset has another payload: nothing of the finder's carries over.
	docs := f.child(t, "docs")
	if listed := executeNamedCall(t, docs, sessionfs.LoadToolName, `{}`); !strings.Contains(listed, "decide_systemone") || strings.Contains(listed, "web_search") {
		t.Errorf("docs' load_tool lists %s, want its own decide_systemone only", listed)
	}
	if docs.Has("web_search") {
		t.Errorf("docs' catalog = %v, want no web_search", toolNames(docs))
	}

	// An agent whose own tools key denies the target cannot reach it: no loader without a target, no tool.
	denied := f.child(t, "denied")
	if denied.Has("web_search") || denied.Has(sessionfs.LoadToolName) || !denied.Has("read_image") {
		t.Errorf("denied's catalog = %v, want read_image and neither web_search nor load_tool", toolNames(denied))
	}
	if out := executeNamedCall(t, denied, "web_search", `{"query":"go"}`); !strings.Contains(out, "unknown_tool") || f.searches.Load() != 1 {
		t.Errorf("a direct call of the agent-denied web_search = %s (searches %d), want unknown_tool", out, f.searches.Load())
	}
	if out := executeNamedCall(t, denied, sessionfs.LoadToolName, `{"run":"web_search","arguments":{"query":"go"}}`); !strings.Contains(out, "unknown_tool") || f.searches.Load() != 1 {
		t.Errorf("load_tool in the denied agent = %s (searches %d), want unknown_tool", out, f.searches.Load())
	}
}

// The owner's tools.deny reaches an agent's own payload: a denied target is neither callable nor run
// through the loader, and the agent still runs with its other tools.
func TestLayoutAgentToolsetPayloadStaysUnderTheOwnersDeny(t *testing.T) {
	f := buildOwnedLayout(t, map[string]any{"deny": []any{"web_search"}})
	finder := f.child(t, "finder")
	if finder.Has("web_search") || finder.Has(sessionfs.LoadToolName) || !finder.Has("read_image") {
		t.Fatalf("finder's catalog under the owner's deny = %v, want read_image and neither web_search nor load_tool", toolNames(finder))
	}
	if out := executeNamedCall(t, finder, "web_search", `{"query":"go"}`); !strings.Contains(out, "unknown_tool") || f.searches.Load() != 0 {
		t.Errorf("a direct call of the profile-denied web_search = %s (searches %d), want unknown_tool", out, f.searches.Load())
	}
	// The other agent's payload is not affected by a deny that names a tool it does not have.
	if docs := f.child(t, "docs"); !docs.Has(sessionfs.LoadToolName) {
		t.Errorf("docs' catalog = %v, want its own load_tool", toolNames(docs))
	}
}
