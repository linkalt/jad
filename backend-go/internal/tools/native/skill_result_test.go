package native

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"jad/backend-go/internal/contentlibrary"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

type stubSkillLibrary struct {
	assets []contentlibrary.Asset
	skills map[string]contentlibrary.LoadedSkill
	err    error
}

func (s *stubSkillLibrary) List(_ context.Context) ([]contentlibrary.Asset, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.assets, nil
}

func (s *stubSkillLibrary) Read(_ context.Context, name string) (contentlibrary.LoadedSkill, bool, error) {
	if s.err != nil {
		return contentlibrary.LoadedSkill{}, false, s.err
	}
	skill, ok := s.skills[name]
	return skill, ok, nil
}

func callToolWithMeta(t *testing.T, catalog *tools.Catalog, name, argsJSON string) (string, tools.ToolMeta) {
	t.Helper()
	cat := catalog
	raw, meta, err := cat.ExecuteFunctionCallWithMeta(
		context.Background(),
		json.RawMessage(`{"type":"function_call","call_id":"call_1","name":`+quoteJSON(name)+`,"arguments":`+quoteJSON(argsJSON)+`}`),
		tools.ExecutionContext{CallID: "call_1"},
	)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatalf("unmarshal function_call_output: %v\n%s", err, raw)
	}
	if meta == nil {
		t.Fatal("expected non-nil ToolMeta")
	}
	return item.Output, *meta
}

func TestSkillResultV1AndV2(t *testing.T) {
	lib := &stubSkillLibrary{
		assets: []contentlibrary.Asset{
			{Name: "alpha", Description: "First\n  line."},
			{Name: "beta", Description: "Second skill."},
		},
		skills: map[string]contentlibrary.LoadedSkill{
			"alpha": {
				Asset:     contentlibrary.Asset{Name: "alpha", Description: "First\n  line.", Content: "# Alpha\nFull instructions here."},
				Directory: "/host/secret/skills/alpha",
			},
		},
	}

	tool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 1024}, lib)
	if err != nil {
		t.Fatal(err)
	}
	if tool.ExecuteResult == nil {
		t.Fatal("skill must set ExecuteResult")
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("read_skill", func(t *testing.T) {
		v2, meta2 := callToolWithMeta(t, catalog, "skill", `{"name":"alpha"}`)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 meta = %+v", meta2)
		}
		wantV2 := "{}\n# Alpha\nFull instructions here."
		if v2 != wantV2 {
			t.Fatalf("v2 read = %q, want %q", v2, wantV2)
		}
		if strings.Contains(v2, "/host/secret") || strings.Contains(v2, "content_bytes") || strings.Contains(v2, "Loaded skill") {
			t.Fatalf("v2 leaked host path or v1 metadata: %s", v2)
		}
	})

	t.Run("read_skill_truncated", func(t *testing.T) {
		shortTool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 7}, lib)
		if err != nil {
			t.Fatal(err)
		}
		shortCat, err := tools.NewCatalog([]tools.Tool{shortTool})
		if err != nil {
			t.Fatal(err)
		}
		v2, _ := callToolWithMeta(t, shortCat, "skill", `{"name":"alpha"}`)
		if v2 != "{\"cut\":true}\n# Alpha" {
			t.Fatalf("v2 truncated read = %q", v2)
		}
	})

	t.Run("list_skills", func(t *testing.T) {
		v2, meta2 := callToolWithMeta(t, catalog, "skill", `{}`)
		if !meta2.OK || meta2.Status != tools.StatusOK {
			t.Fatalf("v2 list meta = %+v", meta2)
		}
		if v2 != "{}\nalpha: First line.\nbeta: Second skill." {
			t.Fatalf("v2 list = %q", v2)
		}
	})

	t.Run("list_skills_truncated", func(t *testing.T) {
		shortTool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 12}, lib)
		if err != nil {
			t.Fatal(err)
		}
		shortCat, err := tools.NewCatalog([]tools.Tool{shortTool})
		if err != nil {
			t.Fatal(err)
		}
		v2, _ := callToolWithMeta(t, shortCat, "skill", `{}`)
		if v2 != "{\"cut\":true}\nalpha: First" {
			t.Fatalf("v2 truncated list = %q", v2)
		}
	})

	t.Run("list_skills_empty", func(t *testing.T) {
		emptyTool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 1024}, &stubSkillLibrary{})
		if err != nil {
			t.Fatal(err)
		}
		emptyCat, err := tools.NewCatalog([]tools.Tool{emptyTool})
		if err != nil {
			t.Fatal(err)
		}
		v2, meta2 := callToolWithMeta(t, emptyCat, "skill", `{}`)
		if !meta2.OK || v2 != "{}\n" {
			t.Fatalf("v2 empty list = %q (meta %+v)", v2, meta2)
		}
	})

	t.Run("skill_not_found_with_available", func(t *testing.T) {
		v2, meta2 := callToolWithMeta(t, catalog, "skill", `{"name":"missing"}`)
		if meta2.OK || meta2.Code != "skill_not_found" || meta2.Status != tools.StatusNotFound {
			t.Fatalf("v2 not found meta = %+v", meta2)
		}
		if v2 != `{"error":"skill_not_found","fix":{"one_of":["alpha","beta"]}}`+"\n" {
			t.Fatalf("v2 not found = %s", v2)
		}
	})

	t.Run("skill_not_found_empty", func(t *testing.T) {
		emptyTool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 1024}, &stubSkillLibrary{})
		if err != nil {
			t.Fatal(err)
		}
		emptyCat, err := tools.NewCatalog([]tools.Tool{emptyTool})
		if err != nil {
			t.Fatal(err)
		}
		v2, meta2 := callToolWithMeta(t, emptyCat, "skill", `{"name":"missing"}`)
		if meta2.OK || meta2.Code != "skill_not_found" || v2 != `{"error":"skill_not_found"}`+"\n" {
			t.Fatalf("v2 empty not found = %s (meta %+v)", v2, meta2)
		}
	})

	t.Run("skill_ambiguous", func(t *testing.T) {
		ambLib := &stubSkillLibrary{
			err: &contentlibrary.AmbiguousError{ConfigError: contentlibrary.ConfigError{Message: "skill dup exists in both global and workspace libraries"}},
		}
		ambTool, err := newSkillTool(sessionfs.NativeSkillSettings{MaxBytes: 1024}, ambLib)
		if err != nil {
			t.Fatal(err)
		}
		ambCat, err := tools.NewCatalog([]tools.Tool{ambTool})
		if err != nil {
			t.Fatal(err)
		}
		v2, meta2 := callToolWithMeta(t, ambCat, "skill", `{"name":"dup"}`)
		if meta2.OK || meta2.Code != "skill_ambiguous" || meta2.Status != tools.StatusInvalidInput {
			t.Fatalf("v2 ambiguous meta = %+v", meta2)
		}
		if v2 != `{"error":"skill_ambiguous","msg":"skill dup exists in both global and workspace libraries"}`+"\n" {
			t.Fatalf("v2 ambiguous = %s", v2)
		}
	})
}
