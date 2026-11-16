package native

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func sampleBashShimPath(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "sample", "exec", "bash", name)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	return path
}

func TestBashTranscriptShimsHeadersAndPermissions(t *testing.T) {
	cases := []struct {
		name     string
		helpCmd  string
		wantKeys []string
	}{
		{
			name:     "transcript",
			helpCmd:  "$JAD_EXECUTABLE transcript read --help",
			wantKeys: []string{"path", "turns", "source", "role", "tool", "search", "context", "step", "part", "cursor"},
		},
		{
			name:     "transcripts",
			helpCmd:  "$JAD_EXECUTABLE transcript list --help",
			wantKeys: []string{"path", "filters", "status", "limit", "cursor"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := sampleBashShimPath(t, tc.name)
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0o111 == 0 {
				t.Fatalf("%s is not executable: mode %v", path, info.Mode())
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			desc, input := execFunctionHeader(string(raw))
			if desc == "" || input == "" {
				t.Fatalf("execFunctionHeader returned empty desc=%q input=%q", desc, input)
			}
			if len(desc) > 200 {
				t.Fatalf("description too long: %d bytes > 200: %q", len(desc), desc)
			}
			if !strings.Contains(desc, "line 1 = JSON head; see "+tc.helpCmd) {
				t.Fatalf("description missing required help pointer: %q", desc)
			}
			for _, key := range tc.wantKeys {
				if !strings.Contains(desc, key) {
					t.Errorf("description missing key %q: %q", key, desc)
				}
			}

			// Also verify via the real exec helper directory loader (readExecFunctionEntry).
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.name), raw, 0o755); err != nil {
				t.Fatal(err)
			}
			settings := execTestSettings()
			settings.ListHeaderBytes = 2048
			settings.FunctionMaxBytes = 65536
			realDir, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
			entry, problem := readExecFunctionEntry(realDir, realDir, tc.name, "bash", settings)
			if problem != "" {
				t.Fatalf("readExecFunctionEntry problem: %s", problem)
			}
			if entry.description != desc || entry.input != input {
				t.Fatalf("entry mismatch: got (%q, %q), want (%q, %q)", entry.description, entry.input, desc, input)
			}
		})
	}
}

func TestBashTranscriptShimsPassThroughAndFailClosed(t *testing.T) {
	bashPath, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash is not installed")
	}

	fakeDir := t.TempDir()
	fakeExe := filepath.Join(fakeDir, "fake-jad")
	// Fake JAD_EXECUTABLE: prints "<argc>:<arg0>|<arg1>|..." on line 1, stdin verbatim on line 2+,
	// and exits with $FAKE_EXIT_CODE (default 0).
	fakeScript := `#!/usr/bin/env bash
printf 'argc=%d' "$#"
for a in "$@"; do
  printf '|%s' "$a"
done
printf '\n'
cat
exit "${FAKE_EXIT_CODE:-0}"
`
	if err := os.WriteFile(fakeExe, []byte(fakeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	nonExec := filepath.Join(fakeDir, "not-exec")
	if err := os.WriteFile(nonExec, []byte("#!/bin/sh\necho nope\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	shims := []struct {
		name       string
		subcommand string
		wantUse    string
	}{
		{"transcript", "read", "extension.transcript"},
		{"transcripts", "list", "extension.transcripts"},
	}

	for _, shim := range shims {
		t.Run(shim.name, func(t *testing.T) {
			shimPath := sampleBashShimPath(t, shim.name)

			// 1. Pass-through with argv, stdin, and exit codes 0, 1, 2.
			for _, code := range []string{"0", "1", "2"} {
				t.Run("exit_"+code, func(t *testing.T) {
					payload := `{"turns":"-2","search":"with spaces"}`
					cmd := exec.Command(bashPath, shimPath, payload)
					cmd.Stdin = strings.NewReader("stdin line 1\nstdin line 2\n")
					cmd.Env = []string{
						"PATH=" + os.Getenv("PATH"),
						"JAD_EXECUTABLE=" + fakeExe,
						"FAKE_EXIT_CODE=" + code,
					}
					var stdout, stderr bytes.Buffer
					cmd.Stdout = &stdout
					cmd.Stderr = &stderr
					runErr := cmd.Run()
					gotCode := 0
					if runErr != nil {
						var exitErr *exec.ExitError
						if !errors.As(runErr, &exitErr) {
							t.Fatalf("run %s: %v", shimPath, runErr)
						}
						gotCode = exitErr.ExitCode()
					}
					if gotCode != int(code[0]-'0') {
						t.Fatalf("exit code = %d, want %s (stderr %q)", gotCode, code, stderr.String())
					}
					wantOut := "argc=3|transcript|" + shim.subcommand + "|" + payload + "\nstdin line 1\nstdin line 2\n"
					if stdout.String() != wantOut {
						t.Fatalf("stdout = %q, want %q", stdout.String(), wantOut)
					}
					if stderr.Len() != 0 {
						t.Fatalf("unexpected stderr: %q", stderr.String())
					}
				})
			}

			// 2. Unset, non-executable, and directory JAD_EXECUTABLE all fail closed with exit 1 and exact head.
			wantHead := map[string]string{
				"error": "context_unavailable",
				"msg":   "JAD_EXECUTABLE is not visible in this exec run (not configured or hidden by the sandbox)",
				"use":   shim.wantUse,
			}
			for _, badCase := range []struct {
				label string
				env   []string
			}{
				{"unset", []string{"PATH=" + os.Getenv("PATH")}},
				{"empty", []string{"PATH=" + os.Getenv("PATH"), "JAD_EXECUTABLE="}},
				{"non_executable", []string{"PATH=" + os.Getenv("PATH"), "JAD_EXECUTABLE=" + nonExec}},
				{"directory", []string{"PATH=" + os.Getenv("PATH"), "JAD_EXECUTABLE=" + fakeDir}},
			} {
				t.Run("missing_"+badCase.label, func(t *testing.T) {
					cmd := exec.Command(bashPath, shimPath)
					cmd.Env = badCase.env
					var stdout, stderr bytes.Buffer
					cmd.Stdout = &stdout
					cmd.Stderr = &stderr
					runErr := cmd.Run()
					var exitErr *exec.ExitError
					if !errors.As(runErr, &exitErr) || exitErr.ExitCode() != 1 {
						t.Fatalf("%s: err=%v (stderr %q)", badCase.label, runErr, stderr.String())
					}
					if stderr.Len() != 0 {
						t.Fatalf("%s: unexpected stderr %q", badCase.label, stderr.String())
					}
					lines := strings.Split(strings.TrimSuffix(stdout.String(), "\n"), "\n")
					if len(lines) != 1 || !strings.HasSuffix(stdout.String(), "\n") {
						t.Fatalf("%s: expected 1 line on stdout, got %q", badCase.label, stdout.String())
					}
					var got map[string]string
					if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
						t.Fatalf("%s: invalid JSON head %q: %v", badCase.label, lines[0], err)
					}
					for k, v := range wantHead {
						if got[k] != v {
							t.Errorf("%s: head[%q] = %q, want %q", badCase.label, k, got[k], v)
						}
					}
					if len(got) != len(wantHead) {
						t.Errorf("%s: unexpected keys in head %v", badCase.label, got)
					}
				})
			}
		})
	}
}
