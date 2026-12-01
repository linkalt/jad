package checkpoint

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestShadowGitEnvFiltersSecretsAndPreservesFixedGitVars(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("CUSTOM_LLM_KEY", "custom-llm-secret")
	t.Setenv("JAD_API_TOKEN", "jad-api-secret")
	t.Setenv("AGENT_API_TOKEN", "agent-api-secret")
	t.Setenv("JAD_REMOTE_BOX", "remote-box-secret")
	t.Setenv("GIT_DIR", "/tmp/untrusted-git-dir")
	t.Setenv("GIT_WORK_TREE", "/tmp/untrusted-work-tree")
	t.Setenv("GIT_INDEX_FILE", "/tmp/untrusted-index")
	t.Setenv("GIT_OBJECT_DIRECTORY", "/tmp/untrusted-objects")
	t.Setenv("HOME", "/tmp/checkpoint-home")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/checkpoint-xdg")

	g := &shadowGit{
		gitDir:  "/tmp/shadow-git",
		workDir: "/tmp/shadow-work",
	}

	toMap := func(entries []string) map[string]string {
		m := make(map[string]string, len(entries))
		for _, entry := range entries {
			k, v, ok := strings.Cut(entry, "=")
			if ok {
				m[k] = v
			}
		}
		return m
	}

	bound := toMap(g.env("snapshot.index", true))
	for _, secret := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
		"GIT_OBJECT_DIRECTORY",
	} {
		if _, ok := bound[secret]; ok {
			t.Errorf("shadowGit.env(bound=true) leaked %s", secret)
		}
	}
	if bound["PATH"] == "" {
		t.Error("shadowGit.env dropped PATH")
	}
	if bound["HOME"] != "/tmp/checkpoint-home" {
		t.Errorf("HOME = %q, want /tmp/checkpoint-home", bound["HOME"])
	}
	if bound["XDG_CONFIG_HOME"] != "/tmp/checkpoint-xdg" {
		t.Errorf("XDG_CONFIG_HOME = %q, want /tmp/checkpoint-xdg", bound["XDG_CONFIG_HOME"])
	}
	if bound["GIT_DIR"] != "/tmp/shadow-git" {
		t.Errorf("GIT_DIR = %q, want /tmp/shadow-git", bound["GIT_DIR"])
	}
	if bound["GIT_WORK_TREE"] != "/tmp/shadow-work" {
		t.Errorf("GIT_WORK_TREE = %q, want /tmp/shadow-work", bound["GIT_WORK_TREE"])
	}
	wantIndex := filepath.Join("/tmp/shadow-git", "snapshot.index")
	if bound["GIT_INDEX_FILE"] != wantIndex {
		t.Errorf("GIT_INDEX_FILE = %q, want %q", bound["GIT_INDEX_FILE"], wantIndex)
	}
	for k, want := range map[string]string{
		"GIT_CONFIG_GLOBAL":   "/dev/null",
		"GIT_CONFIG_NOSYSTEM": "1",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_OPTIONAL_LOCKS":  "0",
		"GIT_AUTHOR_NAME":     "agent-checkpoint",
		"GIT_AUTHOR_EMAIL":    "checkpoint@localhost",
		"GIT_COMMITTER_NAME":  "agent-checkpoint",
		"GIT_COMMITTER_EMAIL": "checkpoint@localhost",
	} {
		if bound[k] != want {
			t.Errorf("%s = %q, want %q", k, bound[k], want)
		}
	}

	unbound := toMap(g.env("", false))
	for _, key := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "OPENAI_API_KEY", "JAD_API_TOKEN"} {
		if _, ok := unbound[key]; ok {
			t.Errorf("shadowGit.env(bound=false) kept %s", key)
		}
	}
}
