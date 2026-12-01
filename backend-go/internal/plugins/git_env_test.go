package plugins

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func envToMap(entries []string) map[string]string {
	m := make(map[string]string, len(entries))
	for _, entry := range entries {
		k, v, ok := strings.Cut(entry, "=")
		if ok {
			m[k] = v
		}
	}
	return m
}

func TestRemoteGitEnvFiltersSecretsAndKeepsRemoteVars(t *testing.T) {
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
		"SSH_AUTH_SOCK=/tmp/agent.sock",
		"SSH_AGENT_PID=1234",
		"GIT_SSH=/usr/bin/ssh",
		"GIT_SSH_COMMAND=ssh -o StrictHostKeyChecking=yes",
		"HTTP_PROXY=http://proxy:8080",
		"HTTPS_PROXY=http://proxy:8443",
		"ALL_PROXY=socks5://proxy:1080",
		"NO_PROXY=localhost,127.0.0.1",
		"http_proxy=http://proxy:8080",
		"https_proxy=http://proxy:8443",
		"all_proxy=socks5://proxy:1080",
		"no_proxy=localhost",
		"SSL_CERT_FILE=/etc/ssl/certs/ca.pem",
		"SSL_CERT_DIR=/etc/ssl/certs",
		"CURL_CA_BUNDLE=/etc/ssl/certs/ca.pem",
		"GIT_SSL_CAINFO=/etc/ssl/certs/ca.pem",
		"GIT_SSL_CAPATH=/etc/ssl/certs",
		"GIT_HTTP_PROXY_AUTHMETHOD=basic",
		"OPENAI_API_KEY=sk-openai-secret",
		"ANTHROPIC_API_KEY=sk-ant-secret",
		"CUSTOM_LLM_KEY=custom-llm-secret",
		"JAD_API_TOKEN=jad-api-secret",
		"AGENT_API_TOKEN=agent-api-secret",
		"JAD_REMOTE_BOX=remote-box-secret",
		"GIT_DIR=/tmp/untrusted",
		"MALFORMED_NO_EQUALS",
	}

	got := envToMap(remoteGitEnv(base))
	wantKept := []string{
		"PATH", "HOME", "LANG", "LC_ALL", "LC_CTYPE",
		"TMPDIR", "TMP", "TEMP", "SYSTEMROOT", "WINDIR",
		"ComSpec", "PATHEXT", "XDG_CONFIG_HOME", "USER", "LOGNAME",
		"SSH_AUTH_SOCK", "SSH_AGENT_PID", "GIT_SSH", "GIT_SSH_COMMAND",
		"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY",
		"http_proxy", "https_proxy", "all_proxy", "no_proxy",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "CURL_CA_BUNDLE",
		"GIT_SSL_CAINFO", "GIT_SSL_CAPATH", "GIT_HTTP_PROXY_AUTHMETHOD",
	}
	for _, key := range wantKept {
		if _, ok := got[key]; !ok {
			t.Errorf("remoteGitEnv dropped allowlisted variable %s", key)
		}
	}

	wantDropped := []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
		"GIT_DIR", "MALFORMED_NO_EQUALS",
	}
	for _, key := range wantDropped {
		if _, ok := got[key]; ok {
			t.Errorf("remoteGitEnv kept disallowed variable %s", key)
		}
	}

	winGot := envToMap(filterRemoteGitEnv([]string{
		"Path=C:\\Windows\\System32",
		"Https_Proxy=http://proxy:8443",
		"openai_api_key=sk-secret",
	}, true))
	if winGot["Path"] == "" || winGot["Https_Proxy"] == "" {
		t.Errorf("case-insensitive remoteGitEnv dropped Windows vars: %+v", winGot)
	}
	if _, ok := winGot["openai_api_key"]; ok {
		t.Error("case-insensitive remoteGitEnv leaked openai_api_key")
	}
}

func TestPluginsRunGitStripsSecretsAndPreservesRemoteAndFixedVars(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake git uses /bin/sh")
	}
	t.Setenv("OPENAI_API_KEY", "sk-openai-secret")
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-secret")
	t.Setenv("CUSTOM_LLM_KEY", "custom-llm-secret")
	t.Setenv("JAD_API_TOKEN", "jad-api-secret")
	t.Setenv("AGENT_API_TOKEN", "agent-api-secret")
	t.Setenv("JAD_REMOTE_BOX", "remote-box-secret")
	t.Setenv("HOME", "/tmp/plugins-home")
	t.Setenv("HTTPS_PROXY", "http://proxy.example:8443")
	t.Setenv("SSH_AUTH_SOCK", "/tmp/plugins-ssh.sock")
	t.Setenv("SSL_CERT_FILE", "/tmp/plugins-ca.pem")

	dir := t.TempDir()
	fakeGit := filepath.Join(dir, "fake-git")
	if err := os.WriteFile(fakeGit, []byte("#!/bin/sh\nenv\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err := runGit(context.Background(), fakeGit, "https://example.com/repo.git", "status")
	if err != nil {
		t.Fatalf("runGit failed: %v", err)
	}

	got := envToMap(strings.Split(out, "\n"))
	for _, secret := range []string{
		"OPENAI_API_KEY", "ANTHROPIC_API_KEY", "CUSTOM_LLM_KEY",
		"JAD_API_TOKEN", "AGENT_API_TOKEN", "JAD_REMOTE_BOX",
	} {
		if _, ok := got[secret]; ok {
			t.Errorf("plugins runGit leaked %s", secret)
		}
	}
	for k, want := range map[string]string{
		"HOME":                "/tmp/plugins-home",
		"HTTPS_PROXY":         "http://proxy.example:8443",
		"SSH_AUTH_SOCK":       "/tmp/plugins-ssh.sock",
		"SSL_CERT_FILE":       "/tmp/plugins-ca.pem",
		"GIT_TERMINAL_PROMPT": "0",
		"GIT_ASKPASS":         "",
		"SSH_ASKPASS":         "",
	} {
		v, ok := got[k]
		if !ok || v != want {
			t.Errorf("%s = %q (present=%v), want %q", k, v, ok, want)
		}
	}
	if got["PATH"] == "" {
		t.Error("plugins runGit dropped PATH")
	}
}
