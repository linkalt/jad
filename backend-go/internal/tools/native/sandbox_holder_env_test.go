package native

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/worktree"
)

func TestHolderLauncherUsesAllowlistedGitEnvironment(t *testing.T) {
	for _, program := range []string{"nsenter", "git"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip(program + " is not installed")
		}
	}
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("CUSTOM_LLM_KEY", "custom-llm-secret")
	t.Setenv("JAD_API_TOKEN", "jad-api-secret")
	t.Setenv("AGENT_API_TOKEN", "agent-api-secret")
	t.Setenv("JAD_REMOTE_BOX", "REMOTETOKEN_0123456789abcdef0123456789abcdef")
	t.Setenv("JAD_UNRELATED_VAR", "should-be-dropped")
	t.Setenv("HOME", "/tmp/holder-home")
	t.Setenv("XDG_CONFIG_HOME", "/tmp/holder-xdg")

	self, err := identify(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(self.close)
	tree := &worktree.Tree{Path: filepath.Join(t.TempDir(), "run")}
	tree.Workspace = tree.Path
	path := filepath.Clean(tree.Path)
	isolatedRuns.Lock()
	isolatedRuns.byPath[path] = isolatedRun{path: path, holder: &sandboxHolder{pid: os.Getpid(), identity: self}}
	isolatedRuns.Unlock()
	t.Cleanup(func() {
		isolatedRuns.Lock()
		delete(isolatedRuns.byPath, path)
		isolatedRuns.Unlock()
	})

	launch, err := holderLauncher(tree)("git", []string{"status"}, tree.Path)
	if err != nil {
		t.Fatal(err)
	}
	environment := strings.Join(launch.Env, "\n")
	for _, forbidden := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_", "REMOTETOKEN_", "JAD_UNRELATED_VAR",
	} {
		if strings.Contains(environment, forbidden) {
			t.Errorf("holderLauncher leaked %s:\n%s", forbidden, environment)
		}
	}
	for _, required := range []string{"PATH=", "HOME=/tmp/holder-home", "XDG_CONFIG_HOME=/tmp/holder-xdg"} {
		if !strings.Contains(environment, required) {
			t.Errorf("holderLauncher dropped %s:\n%s", required, environment)
		}
	}
}

func TestProbeSandboxStripsHostSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake sandbox uses /bin/sh")
	}
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("CUSTOM_LLM_KEY", "custom-llm-secret")
	t.Setenv("JAD_API_TOKEN", "jad-api-secret")
	t.Setenv("AGENT_API_TOKEN", "agent-api-secret")
	t.Setenv("JAD_REMOTE_BOX", "remote-secret")
	t.Setenv("HOME", "/tmp/probe-home")

	dir := t.TempDir()
	envDump := filepath.Join(dir, "probe.env")
	script := filepath.Join(dir, "fake-sandbox")
	body := "#!/bin/sh\nenv > '" + envDump + "'\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	sandbox := &sessionfs.SandboxSettings{
		Backend:        "command",
		Command:        []string{script},
		CheckTimeoutMs: 5000,
	}
	if err := ProbeSandbox(context.Background(), sandbox, dir); err != nil {
		t.Fatalf("ProbeSandbox failed: %v", err)
	}
	data, err := os.ReadFile(envDump)
	if err != nil {
		t.Fatalf("read probe env dump: %v", err)
	}
	environment := string(data)
	for _, forbidden := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
	} {
		if strings.Contains(environment, forbidden) {
			t.Errorf("ProbeSandbox leaked %s:\n%s", forbidden, environment)
		}
	}
	for _, required := range []string{"PATH=", "HOME=/tmp/probe-home"} {
		if !strings.Contains(environment, required) {
			t.Errorf("ProbeSandbox dropped %s:\n%s", required, environment)
		}
	}
}
