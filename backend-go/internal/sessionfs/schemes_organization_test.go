package sessionfs

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// organizedSchemes is every JSON Schema file of sample/schemes, by folder. A schema keeps its
// bare file name as its $id; a $ref to a schema of another folder is relative to the file
// (../settings/setting.schema.json), so the same files compile from disk here and in the editor.
var organizedSchemes = map[string][]string{
	"settings": {"global", "root-setting", "session", "setting", "workspace"},
	"profiles": {"profile", "profile-model", "profile-toolset"},
	"models":   {"anthropic-adapter", "cache-profile", "gemini-interactions", "model"},
	"tools":    {"agent", "mcp-server", "plugin", "toolset"},
	"remotes":  {"remote", "remote-key", "tokens"},
	"sandbox":  {"sandbox"},
	"eval":     {"eval-suite"},
}

// Every schema sits in one folder of sample/schemes, none is left at the top, and every one
// compiles (so each $ref, in its own folder or across folders, resolves) and declares the
// same metadata.
func TestSampleSchemesAreOrganizedAndCompile(t *testing.T) {
	root := filepath.Join("..", "..", "..", "sample", "schemes")
	want := map[string]bool{}
	for folder, names := range organizedSchemes {
		for _, name := range names {
			want[folder+"/"+name+".schema.json"] = true
		}
	}
	got := map[string]bool{}
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			return err
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var rels []string
	for rel := range got {
		rels = append(rels, rel)
		if !want[rel] {
			t.Errorf("sample/schemes/%s is not in a folder of the layout (top-level schema files are not allowed)", rel)
		}
	}
	for rel := range want {
		if !got[rel] {
			t.Errorf("sample/schemes/%s is missing", rel)
		}
	}
	if len(want) != 21 {
		t.Fatalf("layout lists %d schemas, want 21", len(want))
	}
	sort.Strings(rels)
	for _, rel := range rels {
		t.Run(rel, func(t *testing.T) {
			compileSchema(t, rel)
			value := readSchemaJSON(t, rel)
			if value["$schema"] != "https://json-schema.org/draft/2020-12/schema" {
				t.Errorf("$schema = %v, want draft 2020-12", value["$schema"])
			}
			if id := value["$id"]; id != path.Base(rel) {
				t.Errorf("$id = %v, want the bare file name %q", id, path.Base(rel))
			}
			if title, _ := value["title"].(string); strings.TrimSpace(title) == "" {
				t.Error("title is empty")
			}
		})
	}
	if _, err := os.Stat(filepath.Join(root, "README.md")); err != nil {
		t.Errorf("sample/schemes/README.md: %v", err)
	}
}
