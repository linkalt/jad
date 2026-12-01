package worktree

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func envMap(entries []string) map[string]string {
	m := make(map[string]string, len(entries))
	for _, entry := range entries {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

func TestHarnessGitEnvFiltersSecretsAndKeepsAllowlist(t *testing.T) {
	base := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/tester",
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		"LC_CTYPE=en_US.UTF-8",
		"TMPDIR=/tmp",
		"TMP=/tmp",
		"TEMP=/tmp",
		"SYSTEMROOT=C:\\Windows",
		"WINDIR=C:\\Windows",
		"ComSpec=C:\\Windows\\System32\\cmd.exe",
		"PATHEXT=.COM;.EXE",
		"XDG_CONFIG_HOME=/home/tester/.config",
		"USER=tester",
		"LOGNAME=tester",
		"OPENAI_API_KEY=sk-openai-secret",
		"ANTHROPIC_API_KEY=sk-ant-secret",
		"CUSTOM_LLM_KEY=custom-secret",
		"JAD_API_TOKEN=jad-admin-secret",
		"AGENT_API_TOKEN=legacy-admin-secret",
		"JAD_REMOTE_BOX=remote-token-secret",
		"HTTPS_PROXY=http://proxy.internal:8080",
		"SSH_AUTH_SOCK=/tmp/ssh.sock",
		"GIT_DIR=/tmp/untrusted-git",
		"MALFORMED_NO_EQUALS",
		"=empty-name",
	}

	got := envMap(HarnessGitEnv(base))

	wantKept := []string{
		"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE",
		"TMPDIR", "TMP", "TEMP", "SYSTEMROOT", "WINDIR",
		"ComSpec", "PATHEXT", "XDG_CONFIG_HOME", "USER", "LOGNAME",
	}
	for _, key := range wantKept {
		if _, ok := got[key]; !ok {
			t.Errorf("HarnessGitEnv dropped allowlisted variable %s", key)
		}
	}

	wantDropped := []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
		"HTTPS_PROXY", "SSH_AUTH_SOCK", "GIT_DIR", "MALFORMED_NO_EQUALS", "",
	}
	for _, key := range wantDropped {
		if _, ok := got[key]; ok {
			t.Errorf("HarnessGitEnv kept disallowed variable %q", key)
		}
	}
}

func TestFilterGitEnvWindowsCaseInsensitive(t *testing.T) {
	base := []string{
		"Path=C:\\Windows\\System32",
		"SystemRoot=C:\\Windows",
		"COMSPEC=C:\\Windows\\System32\\cmd.exe",
		"windir=C:\\Windows",
		"openai_api_key=sk-secret",
		"JAD_API_TOKEN=secret",
	}

	got := envMap(filterGitEnv(base, true))
	for _, key := range []string{"Path", "SystemRoot", "COMSPEC", "windir"} {
		if _, ok := got[key]; !ok {
			t.Errorf("case-insensitive filter dropped %s", key)
		}
	}
	for _, key := range []string{"openai_api_key", "JAD_API_TOKEN"} {
		if _, ok := got[key]; ok {
			t.Errorf("case-insensitive filter kept secret %s", key)
		}
	}
}

func TestRunGitHostStripsSecretsAndPreservesFixedAndSpecEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake git uses /bin/sh")
	}
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("CUSTOM_LLM_KEY", "custom-llm-secret")
	t.Setenv("JAD_API_TOKEN", "jad-api-secret")
	t.Setenv("AGENT_API_TOKEN", "agent-api-secret")
	t.Setenv("JAD_REMOTE_BOX", "remote-box-secret")
	t.Setenv("HOME", "/tmp/worktree-test-home")

	dir := t.TempDir()
	fakeGit := filepath.Join(dir, "fake-git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	opts := Options{Git: fakeGit}
	out, _, err := runGit(context.Background(), opts, gitCommand{
		dir: dir,
		env: []string{"GIT_AUTHOR_NAME=override-author", "CUSTOM_SPEC_VAR=preserved"},
	})
	if err != nil {
		t.Fatalf("runGit failed: %v", err)
	}

	got := envMap(strings.Split(out, "\n"))
	for _, secret := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
	} {
		if _, ok := got[secret]; ok {
			t.Errorf("host runGit leaked %s into child environment", secret)
		}
	}
	if got["PATH"] == "" {
		t.Error("host runGit dropped PATH")
	}
	if got["HOME"] != "/tmp/worktree-test-home" {
		t.Errorf("HOME = %q, want /tmp/worktree-test-home", got["HOME"])
	}
	if got["GIT_TERMINAL_PROMPT"] != "0" {
		t.Errorf("GIT_TERMINAL_PROMPT = %q, want 0", got["GIT_TERMINAL_PROMPT"])
	}
	if got["LC_ALL"] != "C" {
		t.Errorf("LC_ALL = %q, want C", got["LC_ALL"])
	}
	if got["GIT_AUTHOR_NAME"] != "override-author" {
		t.Errorf("GIT_AUTHOR_NAME = %q, want override-author", got["GIT_AUTHOR_NAME"])
	}
	if got["CUSTOM_SPEC_VAR"] != "preserved" {
		t.Errorf("CUSTOM_SPEC_VAR = %q, want preserved", got["CUSTOM_SPEC_VAR"])
	}
}
