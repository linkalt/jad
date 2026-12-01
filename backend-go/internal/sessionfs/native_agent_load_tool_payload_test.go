package sessionfs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// agentPayloadSpec is a session whose profile has its own load_tool with the payload extra/payload
// (decide_systemone), tuning bounds and a tools block, and these agents, each with a toolset of its
// own: finder (extra/search, whose load_tool names the payload toolsets extra/ext and extra/docs),
// second (extra/second, a different payload), plain (extra/plain, a load_tool with no list) and bare
// (extra/bare, no load_tool).
func agentPayloadSpec() layouttest.Spec {
	spec := toolsetSpec(map[string]any{"toolset": "extra/search"})
	agents := spec.Native["subagent"].(map[string]any)["agents"].(map[string]any)
	agents["second"] = map[string]any{"toolset": "extra/second"}
	agents["plain"] = map[string]any{"toolset": "extra/plain"}
	agents["bare"] = map[string]any{"toolset": "extra/bare"}
	spec.Native["load_tool"] = map[string]any{"toolset": []any{"extra/payload"}, "lazy_summary_bytes": 77, "lazy_load_max": 7}
	spec.ProfileExtra = map[string]any{"tools": map[string]any{"allow": []any{"read_image"}, "deny": []any{"exec"}}}
	return spec
}

// agentPayloadFiles are the toolset files of agentPayloadSpec; search is the carrier extra/search.
func agentPayloadFiles(search string) map[string]string {
	return map[string]string{
		"extra/payload": `{"extension":{"decide_systemone":{}}}`,
		"extra/search":  search,
		"extra/ext":     `{"extension":{"web_search":{"provider":"searxng","base_url":"http://127.0.0.1:1/search"}}}`,
		"extra/docs":    `{"mcp":{"srv/docs":{}}}`,
		"extra/ext2":    `{"extension":{"decide_systemone":{}}}`,
		"extra/second":  `{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/ext2"]}}}`,
		"extra/plain":   `{"extension":{"read_image":{}},"native":{"load_tool":{"lazy_load_max":2}}}`,
		"extra/bare":    `{"extension":{"read_image":{}}}`,
	}
}

const agentPayloadCarrier = `{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":["extra/ext","extra/docs"],"lazy_load_max":3}}}`

// loadAgentPayloadSession is loadToolsetSession with the MCP server file srv/docs written too.
func loadAgentPayloadSession(t *testing.T, spec layouttest.Spec, files map[string]string) (SessionConfig, error) {
	t.Helper()
	fixture := layouttest.Write(t, spec)
	for id, text := range files {
		writeToolsetFile(t, fixture, id, text)
	}
	server, err := json.Marshal(map[string]any{"schema_version": 1, "transport": map[string]any{"type": "streamable_http", "url": "http://127.0.0.1:1/mcp"}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(fixture.GlobalDir, "mcp", "srv", "docs.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, server, 0o600); err != nil {
		t.Fatal(err)
	}
	config, err := Load(LoadOptions{WorkingDir: fixture.Workspace, GlobalDir: fixture.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(config.Roots, fixture.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return LoadSessionSettings(location, "", "")
}

// An agent's toolset that carries load_tool with a payload list owns its lazy tools (T-106): its derived
// config holds the payload's entries and the toolset that declared each, composed from that toolset
// alone. The owner keeps its own entries and bounds, an agent whose load_tool has no list or whose
// toolset has no load_tool carries none, and two agents with different payloads share nothing.
func TestAgentToolsetLoadToolPayloadIsTheAgentsOwn(t *testing.T) {
	config, err := loadAgentPayloadSession(t, agentPayloadSpec(), agentPayloadFiles(agentPayloadCarrier))
	if err != nil {
		t.Fatalf("an agent toolset whose load_tool lists payload toolsets: %v", err)
	}
	finder, ok := config.AgentToolsets["extra/search"]
	if !ok || finder.NativeLoadTool == nil {
		t.Fatalf("finder's derived config = %+v (toolsets %d), want its own load_tool", finder.NativeLoadTool, len(config.AgentToolsets))
	}
	loader := finder.NativeLoadTool
	if want := []string{"extra/ext", "extra/docs"}; !slices.Equal(loader.Toolset, want) || loader.LoadMax != 3 || loader.SummaryBytes != defaultLazySummaryBytes {
		t.Errorf("finder's load_tool = %+v, want its list %v, its own bound 3 and the default summary", loader, want)
	}
	if want := []string{"web_search", "mcp:docs:*"}; !slices.Equal(finder.LazyTools(), want) {
		t.Errorf("finder's lazy entries = %v, want %v", finder.LazyTools(), want)
	}
	if want := map[string]string{"web_search": "extra/ext", "mcp:docs:*": "extra/docs"}; !reflect.DeepEqual(loader.ToolsetLazySources, want) {
		t.Errorf("finder's lazy sources = %v, want %v", loader.ToolsetLazySources, want)
	}
	if finder.ExtensionWebSearch == nil || len(finder.MCPServers) != 1 || finder.ExtensionReadImage == nil {
		t.Errorf("finder's tools: web_search %v, MCP servers %d, read_image %v; want the payload's two and its own eager tool", finder.ExtensionWebSearch, len(finder.MCPServers), finder.ExtensionReadImage)
	}
	if !reflect.DeepEqual(finder.ProfileTools, config.ProfileTools) {
		t.Errorf("finder's ProfileTools = %+v, want the owner's %+v", finder.ProfileTools, config.ProfileTools)
	}
	var files []string
	for _, file := range finder.ToolsetFiles {
		files = append(files, fmt.Sprintf("%s:%v", file.ID, file.FromLoadTool))
	}
	if want := []string{"extra/search:false", "extra/ext:true", "extra/docs:true"}; !slices.Equal(files, want) {
		t.Errorf("finder's toolset files = %v, want its carrier and the payload files marked from load_tool: %v", files, want)
	}

	// The owner's snapshot is its own, untouched by the agents' compositions.
	owner := config.NativeLoadTool
	if owner == nil || owner == loader || !slices.Equal(config.LazyTools(), []string{"decide_systemone"}) || !reflect.DeepEqual(owner.ToolsetLazySources, map[string]string{"decide_systemone": "extra/payload"}) || owner.LoadMax != 7 || owner.SummaryBytes != 77 {
		t.Errorf("owner's load_tool = %+v, want its own entry, source and bounds", owner)
	}
	if config.ExtensionWebSearch != nil || len(config.MCPServers) != 0 {
		t.Errorf("owner has web_search %v and %d MCP servers, want the agent's payload kept off it", config.ExtensionWebSearch, len(config.MCPServers))
	}

	// A different payload gives different entries and sources; nothing of finder's is carried over.
	second := config.AgentToolsets["extra/second"]
	if second.NativeLoadTool == nil || !slices.Equal(second.LazyTools(), []string{"decide_systemone"}) || !reflect.DeepEqual(second.NativeLoadTool.ToolsetLazySources, map[string]string{"decide_systemone": "extra/ext2"}) || second.ExtensionWebSearch != nil || len(second.MCPServers) != 0 {
		t.Errorf("second's derived config = %+v, want the entry of extra/ext2 alone", second.NativeLoadTool)
	}
	// No list, an empty one and no load_tool keep the legacy path: no entries, no payload.
	plain := config.AgentToolsets["extra/plain"]
	if plain.NativeLoadTool == nil || len(plain.NativeLoadTool.Toolset) != 0 || plain.LazyTools() != nil || plain.NativeLoadTool.ToolsetLazySources != nil || plain.NativeLoadTool.LoadMax != 2 {
		t.Errorf("plain's load_tool = %+v, want its bound and no list or entries", plain.NativeLoadTool)
	}
	if bare := config.AgentToolsets["extra/bare"]; bare.NativeLoadTool != nil || bare.LazyTools() != nil {
		t.Errorf("bare's load_tool = %+v, want none", bare.NativeLoadTool)
	}
	empty, err := loadAgentPayloadSession(t, agentPayloadSpec(), agentPayloadFiles(`{"extension":{"read_image":{}},"native":{"load_tool":{"toolset":[]}}}`))
	if err != nil {
		t.Fatalf("an empty list in an agent toolset: %v", err)
	}
	if got := empty.AgentToolsets["extra/search"]; got.NativeLoadTool == nil || len(got.NativeLoadTool.Toolset) != 0 || got.LazyTools() != nil {
		t.Errorf("an empty list gave %+v, want the legacy path with no entries", got.NativeLoadTool)
	}
}

// The shared composition refuses a bad payload list of an agent's carrier as it does a profile's, naming
// the agent and the toolset; an agent cannot name a profile's own toolset (its lookup is the shared one),
// and a payload the agent's own toolset list names too is refused as "the agent's toolset list".
func TestAgentToolsetLoadToolPayloadRefusals(t *testing.T) {
	carrier := func(loadTool string) string {
		return `{"extension":{"read_image":{}},"native":{"load_tool":` + loadTool + `}}`
	}
	listed := func() layouttest.Spec {
		spec := agentPayloadSpec()
		spec.Native["subagent"].(map[string]any)["agents"].(map[string]any)["finder"] = map[string]any{"toolset": []any{"extra/search", "extra/ext"}}
		return spec
	}
	for name, tc := range map[string]struct {
		spec  func() layouttest.Spec
		files map[string]string
		want  []string
	}{
		"unknown payload":      {nil, map[string]string{"extra/search": carrier(`{"toolset":["extra/nonexistent"]}`)}, []string{"tools.native.load_tool.toolset[0]", "extra/nonexistent"}},
		"repeated payload":     {nil, map[string]string{"extra/search": carrier(`{"toolset":["extra/ext","extra/ext"]}`)}, []string{`[1] repeats "extra/ext"`}},
		"not a list":           {nil, map[string]string{"extra/search": carrier(`{"toolset":"extra/ext"}`)}, []string{"must be an array of toolset IDs"}},
		"a profile's own one":  {nil, map[string]string{"extra/search": carrier(`{"toolset":["profile:extra/ext"]}`)}, []string{"tools.native.load_tool.toolset[0]"}},
		"payload with native":  {nil, map[string]string{"extra/search": carrier(`{"toolset":["extra/native"]}`), "extra/native": `{"native":{"exec":{}}}`}, []string{"toolset extra/native", "native tools are never lazy"}},
		"payload with hooks":   {nil, map[string]string{"extra/search": carrier(`{"toolset":["extra/hooked"]}`), "extra/hooked": `{"hooks":{"post_edit":[]}}`}, []string{"toolset extra/hooked", "hooks are session-wide"}},
		"payload already used": {listed, map[string]string{"extra/search": carrier(`{"toolset":["extra/ext"]}`)}, []string{`"extra/ext" is already in the agent's toolset list (via extra/search)`}},
	} {
		t.Run(name, func(t *testing.T) {
			spec := agentPayloadSpec
			if tc.spec != nil {
				spec = tc.spec
			}
			files := agentPayloadFiles(agentPayloadCarrier)
			for id, text := range tc.files {
				files[id] = text
			}
			_, err := loadAgentPayloadSession(t, spec(), files)
			if err == nil || !strings.Contains(err.Error(), "agent finder uses toolset extra/search") {
				t.Fatalf("err = %v, want the refusal naming the agent and its toolset", err)
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want it to say %q", err, want)
				}
			}
			if strings.Contains(err.Error(), "profile that owns it") {
				t.Errorf("err = %v, still gives the owner-only rule", err)
			}
		})
	}
}
