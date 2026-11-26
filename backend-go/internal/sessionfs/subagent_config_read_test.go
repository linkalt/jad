package sessionfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadSubagentConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	agentJSON := write("agent.json", `{"description":"d"}`)
	prompt := write("prompt.md", "be brief")
	toolset := write("toolset.json", `{"extension":{"read_image":{}},"native":{"subagent":{"agents":{"finder":{"description":"find"},"other":{"description":"SECRET"}}}}}`)
	broken := write("broken.json", `{`)

	cases := []struct {
		name     string
		agent    NativeSubagentAgent
		want     SubagentConfigFile
		wantErr  bool
		excludes string
	}{
		{name: "empty source", agent: NativeSubagentAgent{Name: "a", Dir: dir}, want: SubagentConfigFile{}},
		{name: "folder json", agent: NativeSubagentAgent{Name: "a", Dir: dir, SourcePath: agentJSON}, want: SubagentConfigFile{Path: agentJSON, Content: []byte(`{"description":"d"}`), Kind: "json"}},
		{name: "folder prompt", agent: NativeSubagentAgent{Name: "a", Dir: dir, SourcePath: prompt}, want: SubagentConfigFile{Path: prompt, Content: []byte("be brief"), Kind: "markdown"}},
		{name: "inline", agent: NativeSubagentAgent{Name: "finder", SourcePath: toolset}, want: SubagentConfigFile{Path: toolset, Content: []byte(`{"description":"find"}`), Kind: "json"}, excludes: "SECRET"},
		{name: "inline missing entry", agent: NativeSubagentAgent{Name: "gone", SourcePath: toolset}, want: SubagentConfigFile{Path: toolset}},
		{name: "missing file", agent: NativeSubagentAgent{Name: "a", Dir: dir, SourcePath: filepath.Join(dir, "nope.json")}, want: SubagentConfigFile{Path: filepath.Join(dir, "nope.json")}},
		{name: "inline unparsable", agent: NativeSubagentAgent{Name: "a", SourcePath: broken}, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ReadSubagentConfig(tc.agent)
			if (err != nil) != tc.wantErr {
				t.Fatalf("error = %v, want error %v", err, tc.wantErr)
			}
			if tc.wantErr {
				return
			}
			if got.Path != tc.want.Path || got.Kind != tc.want.Kind || string(got.Content) != string(tc.want.Content) {
				t.Fatalf("got %+v (%s), want %+v (%s)", got, got.Content, tc.want, tc.want.Content)
			}
			if tc.excludes != "" && strings.Contains(string(got.Content), tc.excludes) {
				t.Fatalf("content leaks %q", tc.excludes)
			}
		})
	}
}
