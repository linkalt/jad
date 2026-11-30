package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

func useFixture(t *testing.T, spec layouttest.Spec) layouttest.Fixture {
	t.Helper()
	fixture := layouttest.Write(t, spec)
	t.Chdir(fixture.Workspace)
	t.Setenv("JAD_GLOBAL_DIR", fixture.GlobalDir)
	t.Setenv("JAD_API_TOKEN", "")
	t.Setenv("AGENT_API_TOKEN", "")
	return fixture
}

func TestCheckCommandNeedsNoTokenAndAcceptsValidFiles(t *testing.T) {
	useFixture(t, layouttest.Spec{})
	var out bytes.Buffer
	if err := runCommand([]string{"check"}, &out); err != nil {
		t.Fatalf("runCommand: %v\n%s", err, out.String())
	}
	if !strings.HasSuffix(out.String(), " files, 0 problems\n") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestCheckCommandFailsWithTheSentinelWhenAFileIsInvalid(t *testing.T) {
	fixture := useFixture(t, layouttest.Spec{})
	model := filepath.Join(fixture.GlobalDir, "models", "openai", "default.json")
	if err := os.WriteFile(model, []byte(`{"provider":"openai","model":"m","base_url":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := runCommand([]string{"check"}, &out)
	if !errors.Is(err, errCheckFailed) {
		t.Fatalf("error = %v, want errCheckFailed", err)
	}
	if !strings.Contains(out.String(), "model openai/default:") || !strings.Contains(out.String(), "1 problems") {
		t.Fatalf("output = %q", out.String())
	}
}

// SEC-17: the listen address of the remote API and the cleartext remote URLs show in jad check. A
// non-loopback host without allow_insecure_tcp fails the check like the server would refuse to
// start, and the opt-in only warns.
func TestCheckCommandReportsCleartextRemoteTransport(t *testing.T) {
	remoteAPI := func(host string, optIn bool) map[string]any {
		api := map[string]any{"enabled": true, "tokens_file": "tokens.json"}
		if optIn {
			api["allow_insecure_tcp"] = true
		}
		// server.allow_insecure_tcp is the admin API's own opt-in: set here so these cases test the
		// remote API's check alone.
		return map[string]any{"host": host, "allow_insecure_tcp": true, "remote_api": api}
	}
	run := func(t *testing.T, server map[string]any, bindings map[string]string) (string, error) {
		t.Helper()
		fixture := useFixture(t, layouttest.Spec{Server: server})
		if len(bindings) > 0 {
			dir := filepath.Join(fixture.GlobalDir, "remotes")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			for name, body := range bindings {
				if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}
		var out bytes.Buffer
		err := runCommand([]string{"check"}, &out)
		return out.String(), err
	}
	t.Run("non-loopback host without the opt-in fails", func(t *testing.T) {
		out, err := run(t, remoteAPI("10.8.0.2", false), nil)
		if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "server: server.host \"10.8.0.2\" is not a loopback address") || !strings.Contains(out, "allow_insecure_tcp") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("a wildcard fails even with the opt-in", func(t *testing.T) {
		out, err := run(t, remoteAPI("0.0.0.0", true), nil)
		if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "server: server.host must name the one address") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("the opt-in on a non-loopback host warns and passes", func(t *testing.T) {
		out, err := run(t, remoteAPI("10.8.0.2", true), nil)
		if err != nil || !strings.Contains(out, "warning: server.remote_api answers on 10.8.0.2 over plain http") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("loopback host stays silent", func(t *testing.T) {
		out, err := run(t, remoteAPI("127.0.0.1", true), nil)
		if err != nil || strings.Contains(out, "plain http") || strings.Contains(out, "server:") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("a non-loopback binding warns only with its opt-in", func(t *testing.T) {
		out, err := run(t, nil, map[string]string{
			"vpn-box": `{"schema_version":1,"kind":"remote","remote":{"url":"http://10.8.0.2:8787","workspace":"demo","allow_insecure_tcp":true}}`,
			"lan-box": `{"schema_version":1,"kind":"remote","remote":{"url":"http://10.8.0.3:8787","workspace":"demo"}}`,
		})
		if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "warning: remote binding vpn-box reaches http://10.8.0.2:8787 over plain http") || strings.Contains(out, "warning: remote binding lan-box") || !strings.Contains(out, "allow_insecure_tcp: true") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
}

// WS-01: the admin API answers in clear text on server.host, so jad check fails a wildcard always
// and a non-loopback host unless server.allow_insecure_tcp is true, which only warns. The remote
// API's opt-in does not stand in for it.
func TestCheckCommandReportsCleartextAdminTransport(t *testing.T) {
	run := func(t *testing.T, server map[string]any) (string, error) {
		t.Helper()
		useFixture(t, layouttest.Spec{Server: server})
		var out bytes.Buffer
		err := runCommand([]string{"check"}, &out)
		return out.String(), err
	}
	t.Run("non-loopback host without the opt-in fails", func(t *testing.T) {
		out, err := run(t, map[string]any{"host": "10.8.0.2"})
		if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "server: server.host \"10.8.0.2\" is not a loopback address, and the admin API") || !strings.Contains(out, "server.allow_insecure_tcp: true") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("the remote API's opt-in alone does not unlock it", func(t *testing.T) {
		out, err := run(t, map[string]any{"host": "10.8.0.2", "remote_api": map[string]any{"enabled": true, "tokens_file": "tokens.json", "allow_insecure_tcp": true}})
		if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "the admin API sends its token") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("a wildcard fails even with the opt-in", func(t *testing.T) {
		for _, host := range []string{"0.0.0.0", "::"} {
			out, err := run(t, map[string]any{"host": host, "allow_insecure_tcp": true})
			if !errors.Is(err, errCheckFailed) || !strings.Contains(out, "does not lift this") {
				t.Fatalf("host %q: err = %v\n%s", host, err, out)
			}
		}
	})
	t.Run("the opt-in on a non-loopback host warns and passes", func(t *testing.T) {
		out, err := run(t, map[string]any{"host": "10.8.0.2", "allow_insecure_tcp": true})
		if err != nil || !strings.Contains(out, "warning: the admin API answers on 10.8.0.2 over plain http (server.allow_insecure_tcp)") || strings.Contains(out, "server:") {
			t.Fatalf("err = %v\n%s", err, out)
		}
	})
	t.Run("loopback host stays silent", func(t *testing.T) {
		for _, server := range []map[string]any{nil, {"host": "127.0.0.1", "allow_insecure_tcp": true}, {"host": "localhost"}} {
			out, err := run(t, server)
			if err != nil || strings.Contains(out, "plain http") || strings.Contains(out, "server:") {
				t.Fatalf("server %v: err = %v\n%s", server, err, out)
			}
		}
	})
}

func TestCheckCommandRefusesOtherArguments(t *testing.T) {
	useFixture(t, layouttest.Spec{})
	for _, args := range [][]string{{"bogus"}, {"check", "extra"}, {"--check"}} {
		var out bytes.Buffer
		err := runCommand(args, &out)
		if err == nil || errors.Is(err, errCheckFailed) || !strings.Contains(err.Error(), "unknown arguments") {
			t.Errorf("runCommand(%q) error = %v, want an unknown-arguments error", args, err)
		}
		if out.Len() != 0 {
			t.Errorf("runCommand(%q) wrote %q", args, out.String())
		}
	}
}

func TestCheckCommandFailsWithoutAWorkspace(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	t.Setenv("JAD_SESSIONS_DIR", "")
	t.Setenv("JAD_ROOT_SETTING_PATH", "")
	var out bytes.Buffer
	err := runCommand([]string{"check"}, &out)
	if err == nil || errors.Is(err, errCheckFailed) || !strings.Contains(err.Error(), ".jad/workspace.json") {
		t.Fatalf("error = %v, want the no-workspace error naming .jad/workspace.json", err)
	}
}

// T-041: a directory that still has a v1 setting.json fails with the way to migrate it, and the
// file is left as it was.
func TestCheckCommandRefusesAV1SettingWithTheMigrationDirection(t *testing.T) {
	project := t.TempDir()
	if err := os.MkdirAll(filepath.Join(project, ".jad"), 0o755); err != nil {
		t.Fatal(err)
	}
	setting := filepath.Join(project, ".jad", "setting.json")
	const content = `{"session_roots":[{"id":"local","path":"sessions"}]}`
	if err := os.WriteFile(setting, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())
	var out bytes.Buffer
	err := runCommand([]string{"check"}, &out)
	if err == nil || errors.Is(err, errCheckFailed) || !strings.Contains(err.Error(), "6ac57497") || !strings.Contains(err.Error(), "jad migrate workspace") {
		t.Fatalf("error = %v, want the migration direction", err)
	}
	if got, readErr := os.ReadFile(setting); readErr != nil || string(got) != content {
		t.Fatalf("the v1 setting changed: %q, %v", got, readErr)
	}
}

// T-041c: an unknown command lists the commands that exist; migrate is not one of them (its own
// notice names the build that still has it), and the notice is the same with or without a workspace.
func TestUnknownCommandListsOnlyLiveCommands(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("JAD_GLOBAL_DIR", t.TempDir())
	var out bytes.Buffer
	err := runCommand([]string{"--help"}, &out)
	if err == nil || !strings.Contains(err.Error(), `"transcript"`) || !strings.Contains(err.Error(), `"output"`) || strings.Contains(err.Error(), "migrate") {
		t.Fatalf("error = %v, want the live commands without migrate", err)
	}
	err = runCommand([]string{"migrate", "workspace"}, &out)
	if err == nil || !strings.Contains(err.Error(), "6ac57497") {
		t.Fatalf("error = %v, want the migration notice", err)
	}
}

// TestCheckCommandProcessHelper invokes the real check dispatcher only in the child process.
func TestCheckCommandProcessHelper(t *testing.T) {
	if os.Getenv("JAD_TEST_CHECK_CHILD") != "1" {
		return
	}
	err := runCommand([]string{"check"}, os.Stdout)
	if errors.Is(err, errCheckFailed) {
		fmt.Fprintln(os.Stderr, "check-failure-sentinel")
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(0)
}

func TestCheckCommandProcessDiscovery(t *testing.T) {
	for _, source := range []string{"local", "home"} {
		t.Run(source, func(t *testing.T) {
			base := t.TempDir()
			caller, home, workspace := filepath.Join(base, "caller"), filepath.Join(base, "home"), filepath.Join(base, "target")
			put := func(path string, data []byte) {
				t.Helper()
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.MkdirAll(caller, 0o755); err != nil {
				t.Fatal(err)
			}
			put(filepath.Join(workspace, ".jad", "workspace.json"), []byte(`{"id":"target"}`))
			// This uniquely named invalid profile proves check reached the selected workspace.
			put(filepath.Join(workspace, ".jad", "profiles", "proof", "selected.json"), []byte(`{"bogus":1}`))
			settings, err := json.Marshal(map[string]any{"workspaces": []any{map[string]string{"id": "target", "path": workspace}}})
			if err != nil {
				t.Fatal(err)
			}
			global := filepath.Join(home, ".jad", "global.json")
			if source == "local" {
				put(global, []byte(`{invalid`))
				global = filepath.Join(caller, ".jad", "global.json")
			}
			put(global, settings)
			cmd := exec.Command(os.Args[0], "-test.run=^TestCheckCommandProcessHelper$")
			cmd.Dir = caller
			// Do not inherit JAD overrides, removed variables, host HOME or executable probes.
			cmd.Env = []string{"HOME=" + home, "PATH=" + filepath.Join(base, "empty-path"), "JAD_TEST_CHECK_CHILD=1"}
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "check-failure-sentinel") || !strings.Contains(string(out), "profile proof/selected:") || !strings.Contains(string(out), "bogus") || strings.Contains(string(out), "load server configuration") || strings.Contains(string(out), "no workspace") {
				t.Fatalf("check child error = %v, output:\n%s", err, out)
			}
		})
	}
}
