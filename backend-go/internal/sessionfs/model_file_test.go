package sessionfs

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadModelFileProtocols(t *testing.T) {
	dir := t.TempDir()
	for _, api := range []string{"responses", "chat_completions", "anthropic_messages", "gemini_interactions"} {
		path := filepath.Join(dir, api+".json")
		writeFileT(t, path, `{"provider":"x","model":"m","api":"`+api+`"}`)
		model, err := LoadModelFile(path, LoadModelOptions{})
		if err != nil || model.API != api || model.Name != "m" {
			t.Fatalf("%s: %+v, %v", api, model, err)
		}
	}
}

func TestLoadModelFileCacheProfile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.json")
	writeFileT(t, path, `{"model":"m","cache_profile":"fast"}`)
	if _, err := LoadModelFile(path, LoadModelOptions{}); err == nil || !strings.Contains(err.Error(), "no cache profile folder") {
		t.Fatalf("missing dir err = %v", err)
	}
	cache := filepath.Join(dir, "cache")
	writeFileT(t, filepath.Join(cache, "fast.json"), `{"mode":"standard","provider":"openai","ttl":"30m"}`)
	model, err := LoadModelFile(path, LoadModelOptions{CacheDir: cache})
	if err != nil || model.CacheProfileName != "fast" || model.CacheProfile.Name == "" {
		t.Fatalf("custom = %+v, %v", model, err)
	}
}

func TestLoadModelFileEffort(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "m.json")
	writeFileT(t, path, `{"model":"m","efforts":["low","high"],"request":{"reasoning":{"summary":"auto"}}}`)
	model, err := LoadModelFile(path, LoadModelOptions{Effort: "high"})
	if err != nil || model.Effort != "high" || !strings.Contains(string(model.Request), `"effort":"high"`) || !strings.Contains(string(model.Request), `"summary":"auto"`) {
		t.Fatalf("effort = %+v, %v", model, err)
	}
	if _, err := LoadModelFile(path, LoadModelOptions{Effort: "max"}); err == nil || !strings.Contains(err.Error(), "available: low, high") {
		t.Fatalf("unavailable err = %v", err)
	}
	plain := filepath.Join(dir, "plain.json")
	writeFileT(t, plain, `{"model":"m"}`)
	if _, err := LoadModelFile(plain, LoadModelOptions{Effort: "high"}); err == nil || !strings.Contains(err.Error(), "does not offer a reasoning effort choice") {
		t.Fatalf("no efforts err = %v", err)
	}
}

func TestLoadModelFileRefusals(t *testing.T) {
	dir := t.TempDir()
	own := filepath.Join(dir, "own.json")
	writeFileT(t, own, `{"model":"m","based_on":"openai/x"}`)
	if _, err := LoadModelFile(own, LoadModelOptions{}); err == nil || !strings.Contains(err.Error(), "based_on") {
		t.Fatalf("based_on err = %v", err)
	}
	if _, err := LoadModelFile(filepath.Join(dir, "none.json"), LoadModelOptions{}); err == nil || !strings.Contains(err.Error(), "file is required") {
		t.Fatalf("missing err = %v", err)
	}
}

func TestDefaultGlobalDir(t *testing.T) {
	home := t.TempDir()
	cwd := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("JAD_GLOBAL_DIR", "")
	if got, err := DefaultGlobalDir(cwd); err != nil || got != filepath.Join(home, ".jad") {
		t.Fatalf("fallback = %q, %v", got, err)
	}
	t.Setenv("JAD_GLOBAL_DIR", "rel/g")
	if got, err := DefaultGlobalDir(cwd); err != nil || got != filepath.Join(cwd, "rel", "g") {
		t.Fatalf("relative = %q, %v", got, err)
	}
	t.Setenv("JAD_GLOBAL_DIR", "~/g")
	if got, err := DefaultGlobalDir(cwd); err != nil || got != filepath.Join(home, "g") {
		t.Fatalf("tilde = %q, %v", got, err)
	}
	t.Setenv("JAD_GLOBAL_DIR", "")
	t.Setenv("HOME", "")
	if _, err := DefaultGlobalDir(cwd); err == nil {
		t.Fatal("no HOME and no JAD_GLOBAL_DIR must fail")
	}
}
