package native

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/tools"
)

func intPtr(v int) *int {
	return &v
}

// The UI-only metadata of a shell result: the duration, the cut flag (output cut, a timeout, or a
// marked answer) and the one-line summary, under both formats, with the v2 text unchanged.
func TestBashExecutionResultUIMeta(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		child         bashChildResult
		answer        *shellResult
		wantSummary   string
		wantMS        int64
		wantTruncated bool
	}{
		{name: "ok", child: bashChildResult{hasExitCode: true, durationMs: 12}, wantSummary: "Command completed in 12 ms", wantMS: 12},
		{name: "timeout", child: bashChildResult{timedOut: true, signal: "SIGKILL", durationMs: 2000}, wantSummary: "Command timed out after 1000 ms", wantMS: 2000, wantTruncated: true},
		{name: "cut output", child: bashChildResult{hasExitCode: true, exitCode: 3, output: bashRenderedOutput{truncated: true}}, wantSummary: "Command exited with 3", wantTruncated: true},
		{name: "marked answer", child: bashChildResult{hasExitCode: true}, answer: &shellResult{text: "r", marked: true}, wantSummary: "Command completed in 0 ms", wantTruncated: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := bashExecutionResult(".", "bash", 1000, tc.child, bashSpillDecision{}, tc.answer, nil, "tools.native.exec")
			if res.Meta.Summary != tc.wantSummary || res.Meta.MS != tc.wantMS || res.Meta.Truncated != tc.wantTruncated {
				t.Fatalf("Meta = %+v, want summary %q ms %d truncated %v", res.Meta, tc.wantSummary, tc.wantMS, tc.wantTruncated)
			}
			bare := res
			bare.Meta = tools.ToolMeta{V: 1}
			for _, format := range []tools.ResultFormat{tools.ResultFormatV1, tools.ResultFormatV2} {
				got, err := tools.Render(format, "call-1", res)
				if err != nil {
					t.Fatal(err)
				}
				want, err := tools.Render(format, "call-1", bare)
				if err != nil {
					t.Fatal(err)
				}
				if stripContentTokens(got) != stripContentTokens(want) {
					t.Fatalf("Render(%s) reads Meta:\ngot:  %q\nwant: %q", format, got, want)
				}
			}
		})
	}
}

func TestBashExecutionResultUnit(t *testing.T) {
	t.Parallel()

	wrongLangProgram := &shellProgram{
		name:                "python",
		setting:             "tools.native.exec.runners.python.argv",
		failureSuggestion:   "ran as lang=python; pass lang=bash instead",
		suggestionExitCodes: []int{1, 127},
		subject:             "Python",
	}
	nonMatchingProgram := &shellProgram{
		name:                "python",
		setting:             "tools.native.exec.runners.python.argv",
		failureSuggestion:   "ran as lang=python; pass lang=bash instead",
		suggestionExitCodes: []int{2},
		subject:             "Python",
	}

	cases := []struct {
		name      string
		cwd       string
		shell     string
		timeoutMs int64
		child     bashChildResult
		spill     bashSpillDecision
		answer    *shellResult
		program   *shellProgram
		section   string
		wantV2    string
		wantMeta  tools.ToolMeta
	}{
		{
			name:      "1a_ok_stdout_only",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				durationMs:  12,
				output: bashRenderedOutput{
					text:   "hello\n",
					stdout: bashStreamOutput{text: "hello\n"},
				},
			},
			wantV2:   "{}\nhello\n",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "1b_ok_empty_output",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				durationMs:  5,
			},
			wantV2:   "{}\n",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "2a_stdout_and_stderr_inserts_newline",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    3,
				output: bashRenderedOutput{
					text:   "[stdout]\nout\n[stderr]\nerr",
					stdout: bashStreamOutput{text: "out"},
					stderr: bashStreamOutput{text: "err"},
				},
			},
			wantV2:   `{"exit":3}` + "\nout\n[stderr]\nerr",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(3), State: "done"},
		},
		{
			name:      "2b_stdout_with_trailing_newline_and_stderr",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    3,
				output: bashRenderedOutput{
					text:   "[stdout]\nout\n[stderr]\nerr\n",
					stdout: bashStreamOutput{text: "out\n"},
					stderr: bashStreamOutput{text: "err\n"},
				},
			},
			wantV2:   `{"exit":3}` + "\nout\n[stderr]\nerr\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(3), State: "done"},
		},
		{
			name:      "3_stderr_only",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:   "err only\n",
					stderr: bashStreamOutput{text: "err only\n"},
				},
			},
			wantV2:   "{}\n[stderr]\nerr only\n",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "4a_answer_with_output",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:   "[stdout]\nout\n[stderr]\nerr",
					stdout: bashStreamOutput{text: "out"},
					stderr: bashStreamOutput{text: "err"},
				},
			},
			answer:   &shellResult{text: `{"ok":true}`},
			wantV2:   `{}` + "\n[result]\n" + `{"ok":true}` + "\n[output]\nout\n[stderr]\nerr",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "4b_answer_without_output",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
			},
			answer:   &shellResult{text: "done"},
			wantV2:   "{}\n[result]\ndone",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "5_exit_127_hint",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    127,
			},
			wantV2:   `{"exit":127,"hint":"exit code 127 means the command was not found; 126 means it is not executable"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(127), State: "done"},
		},
		{
			name:      "5b_exit_126_hint",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    126,
			},
			wantV2:   `{"exit":126,"hint":"exit code 127 means the command was not found; 126 means it is not executable"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(126), State: "done"},
		},
		{
			name:      "6a_wrong_lang_suggestion_overrides_127_hint",
			cwd:       ".",
			shell:     "python3",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    127,
			},
			program:  wrongLangProgram,
			wantV2:   `{"exit":127,"hint":"ran as lang=python; pass lang=bash instead"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(127), State: "done"},
		},
		{
			name:      "6b_wrong_lang_suggestion_nonmatching_exit_code",
			cwd:       ".",
			shell:     "python3",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    1,
			},
			program:  nonMatchingProgram,
			wantV2:   `{"exit":1}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(1), State: "done"},
		},
		{
			name:      "6c_wrong_lang_nonmatching_exit_127_falls_back_to_127_hint",
			cwd:       ".",
			shell:     "python3",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    127,
			},
			program:  nonMatchingProgram,
			wantV2:   `{"exit":127,"hint":"exit code 127 means the command was not found; 126 means it is not executable"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, ExitCode: intPtr(127), State: "done"},
		},
		{
			name:      "7_signal",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				signal: "SIGKILL",
				output: bashRenderedOutput{
					text:   "partial",
					stdout: bashStreamOutput{text: "partial"},
				},
			},
			wantV2:   `{"signal":"SIGKILL"}` + "\npartial",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "signaled", Status: tools.StatusError, Signal: "SIGKILL", State: "done"},
		},
		{
			name:      "8a_timeout_without_left_running_no_cut",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 2000,
			child: bashChildResult{
				timedOut: true,
				signal:   "SIGKILL",
				output: bashRenderedOutput{
					text:   "partial",
					stdout: bashStreamOutput{text: "partial"},
				},
			},
			section:  "tools.native.exec",
			wantV2:   `{"error":"timeout","retry":true}` + "\npartial",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "timeout", Status: tools.StatusError, Signal: "SIGKILL", State: "done"},
		},
		{
			name:      "8b_timeout_with_left_running",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 2000,
			child: bashChildResult{
				timedOut:    true,
				leftRunning: true,
				output: bashRenderedOutput{
					text:   "partial",
					stdout: bashStreamOutput{text: "partial"},
				},
			},
			section:  "tools.native.exec",
			wantV2:   `{"error":"timeout","msg":"the process survived SIGKILL and was left to the operating system","retry":true,"left_running":true}` + "\npartial",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "timeout", Status: tools.StatusError, State: "done"},
		},
		{
			name:      "8c_timeout_with_truncated_output_and_exit_code",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 2000,
			child: bashChildResult{
				timedOut:    true,
				hasExitCode: true,
				exitCode:    137,
				signal:      "SIGKILL",
				output: bashRenderedOutput{
					text:         "partial",
					stdout:       bashStreamOutput{text: "partial", truncated: true, omittedBytes: 10},
					truncated:    true,
					omittedBytes: 10,
				},
			},
			section:  "tools.native.exec",
			wantV2:   `{"error":"timeout","retry":true,"cut":{"omitted":10}}` + "\npartial",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "timeout", Status: tools.StatusError, ExitCode: intPtr(137), Signal: "SIGKILL", State: "done"},
		},
		{
			name:      "9_no_exit_code",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: false,
			},
			wantV2:   `{"error":"nonzero_exit"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "nonzero_exit", Status: tools.StatusError, State: "done"},
		},
		{
			name:      "10a_spawn_shell_unavailable",
			cwd:       ".",
			shell:     "/missing/bash",
			timeoutMs: 1000,
			child: bashChildResult{
				spawnError: exec.ErrNotFound,
			},
			wantV2:   `{"error":"shell_unavailable"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "shell_unavailable", Status: tools.StatusError},
		},
		{
			name:      "10b_spawn_interpreter_unavailable",
			cwd:       ".",
			shell:     "/missing/python3",
			timeoutMs: 1000,
			child: bashChildResult{
				spawnError: os.ErrNotExist,
			},
			program:  wrongLangProgram,
			wantV2:   `{"error":"interpreter_unavailable"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "interpreter_unavailable", Status: tools.StatusError},
		},
		{
			name:      "10c_spawn_generic_error",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				spawnError: errors.New("permission denied"),
			},
			wantV2:   `{"error":"spawn_failed"}` + "\n",
			wantMeta: tools.ToolMeta{V: 1, OK: false, Code: "spawn_failed", Status: tools.StatusError},
		},
		{
			name:      "11a_12_cut_object_with_spills_and_key_order",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:         "[stdout]\nout\n[stderr]\nerr",
					stdout:       bashStreamOutput{text: "out", truncated: true, omittedBytes: 30},
					stderr:       bashStreamOutput{text: "err", truncated: true, omittedBytes: 12},
					truncated:    true,
					omittedBytes: 42,
				},
			},
			spill: bashSpillDecision{
				stdout: &bashKeptSpill{display: ".bash-output/out.log", writtenBytes: 100},
				stderr: &bashKeptSpill{display: ".bash-output/err.log", writtenBytes: 50},
				hint:   "read spill",
			},
			wantV2:   `{"cut":{"omitted":42,"full":".bash-output/out.log","full_stderr":".bash-output/err.log"}}` + "\nout\n[stderr]\nerr",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "11b_cut_omitted_without_spill",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:         "out",
					stdout:       bashStreamOutput{text: "out", truncated: true, omittedBytes: 17},
					truncated:    true,
					omittedBytes: 17,
				},
			},
			wantV2:   `{"cut":{"omitted":17}}` + "\nout",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "11c_cut_truncated_true_without_omitted_or_spill",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:      "out",
					stdout:    bashStreamOutput{text: "out", truncated: true},
					truncated: true,
				},
			},
			wantV2:   `{"cut":true}` + "\nout",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "11d_cut_answer_cutBytes_true",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
			},
			answer:   &shellResult{text: "ans", cutBytes: 25, marked: true},
			wantV2:   `{"cut":true}` + "\n[result]\nans",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
		{
			name:      "11e_keep_always_without_truncation_emits_no_cut",
			cwd:       ".",
			shell:     "bash",
			timeoutMs: 1000,
			child: bashChildResult{
				hasExitCode: true,
				exitCode:    0,
				output: bashRenderedOutput{
					text:   "out",
					stdout: bashStreamOutput{text: "out"},
				},
			},
			spill: bashSpillDecision{
				stdout: &bashKeptSpill{display: ".bash-output/out.log", writtenBytes: 3},
				hint:   "read spill",
			},
			wantV2:   "{}\nout",
			wantMeta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK, ExitCode: intPtr(0), State: "done"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res := bashExecutionResult(tc.cwd, tc.shell, tc.timeoutMs, tc.child, tc.spill, tc.answer, tc.program, tc.section)

			gotV2, err := tools.Render(tools.ResultFormatV2, "call-1", res)
			if err != nil {
				t.Fatalf("Render(V2) error = %v", err)
			}
			if gotV2 != tc.wantV2 {
				t.Fatalf("Render(V2) mismatch:\ngot:  %q\nwant: %q", gotV2, tc.wantV2)
			}
			// The core fields are the table's; the UI-only ones follow the run (checked by
			// TestBashExecutionResultUIMeta) and never reach the v2 text above.
			core := res.Meta
			core.Summary, core.MS, core.Truncated = "", 0, false
			if !reflect.DeepEqual(core, tc.wantMeta) {
				t.Fatalf("Meta = %+v, want %+v", core, tc.wantMeta)
			}
			if res.Meta.Summary != res.V1.Summary || res.Meta.MS != tc.child.durationMs {
				t.Fatalf("Meta summary/ms = %q/%d, want %q/%d", res.Meta.Summary, res.Meta.MS, res.V1.Summary, tc.child.durationMs)
			}

			gotFromResult, err := tools.Render(tools.ResultFormatV1, "call-1", res)
			if err != nil {
				t.Fatalf("Render(V1) error = %v", err)
			}
			wantLegacy := renderBashExecutionResult("call-1", tc.cwd, tc.shell, tc.timeoutMs, tc.child, tc.spill, tc.answer, tc.program, tc.section)
			if stripContentTokens(gotFromResult) != stripContentTokens(wantLegacy) {
				t.Fatalf("v1 parity mismatch:\ngot:\n%s\nwant:\n%s", gotFromResult, wantLegacy)
			}
			if !strings.Contains(gotFromResult, "cwd: "+tc.cwd+"\n") {
				t.Fatalf("v1 missing cwd line in:\n%s", gotFromResult)
			}
		})
	}
}

func TestBashExecutionResultExitCodeDoesNotAlias(t *testing.T) {
	t.Parallel()

	child := bashChildResult{hasExitCode: true, exitCode: 5}
	res := bashExecutionResult(".", "bash", 1000, child, bashSpillDecision{}, nil, nil, "tools.native.exec")
	child.exitCode = 99

	if res.Meta.ExitCode == nil || *res.Meta.ExitCode != 5 {
		t.Fatalf("Meta.ExitCode = %v, want 5 after input mutation", res.Meta.ExitCode)
	}
}

func TestSandboxTempErrorResult(t *testing.T) {
	t.Parallel()

	cause := errors.New("mkdir failed")
	res := sandboxTempErrorResult(cause)

	wantMeta := tools.ToolMeta{V: 1, OK: false, Code: "spawn_failed", Status: tools.StatusError}
	if !reflect.DeepEqual(res.Meta, wantMeta) {
		t.Fatalf("Meta = %+v, want %+v", res.Meta, wantMeta)
	}
	gotV2, err := tools.Render(tools.ResultFormatV2, "call-tmp", res)
	if err != nil {
		t.Fatalf("Render(V2) error = %v", err)
	}
	if gotV2 != `{"error":"spawn_failed"}`+"\n" {
		t.Fatalf("Render(V2) = %q, want %q", gotV2, `{"error":"spawn_failed"}`+"\n")
	}
	gotV1, err := tools.Render(tools.ResultFormatV1, "call-tmp", res)
	if err != nil {
		t.Fatalf("Render(V1) error = %v", err)
	}
	wantV1 := sandboxTempError("call-tmp", cause)
	if stripContentTokens(gotV1) != stripContentTokens(wantV1) {
		t.Fatalf("v1 mismatch:\ngot:\n%s\nwant:\n%s", gotV1, wantV1)
	}
}

func TestRunShellChildDetailedResults(t *testing.T) {
	t.Parallel()

	t.Run("real_run_stdout_stderr_exit_3", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		settings := bashTestSettings(t, root)
		settings.Policy = workspacePolicy(settings.Policy, tools.ExecutionContext{WorkspaceRoot: root})

		res := runShellChildDetailed(
			context.Background(),
			shellChildRun{
				file: settings.Shell,
				argv: []string{"-c", "printf out; printf err >&2; exit 3"},
				cwd:  ".",
			},
			settings,
			"",
			tools.ExecutionContext{CallID: "call-real", WorkspaceRoot: root, SessionDir: root},
		)

		gotV2, err := tools.Render(tools.ResultFormatV2, "call-real", res.result)
		if err != nil {
			t.Fatalf("Render(V2) error = %v", err)
		}
		wantV2 := `{"exit":3}` + "\nout\n[stderr]\nerr"
		if gotV2 != wantV2 {
			t.Fatalf("Render(V2) = %q, want %q", gotV2, wantV2)
		}

		gotV1FromRes, err := tools.Render(tools.ResultFormatV1, "call-real", res.result)
		if err != nil {
			t.Fatalf("Render(V1) error = %v", err)
		}
		if stripContentTokens(res.text) != stripContentTokens(gotV1FromRes) {
			t.Fatalf("res.text != V1 render of res.result:\nres.text:\n%s\nrendered:\n%s", res.text, gotV1FromRes)
		}
	})

	t.Run("missing_cwd", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		settings := bashTestSettings(t, root)
		settings.Policy = workspacePolicy(settings.Policy, tools.ExecutionContext{WorkspaceRoot: root})

		res := runShellChildDetailed(
			context.Background(),
			shellChildRun{
				file: settings.Shell,
				argv: []string{"-c", "echo hi"},
				cwd:  "missing-dir",
			},
			settings,
			"",
			tools.ExecutionContext{CallID: "call-missing", WorkspaceRoot: root, SessionDir: root},
		)

		gotV2, err := tools.Render(tools.ResultFormatV2, "call-missing", res.result)
		if err != nil {
			t.Fatalf("Render(V2) error = %v", err)
		}
		wantV2 := `{"error":"not_found","path":"missing-dir"}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("Render(V2) = %q, want %q", gotV2, wantV2)
		}

		_, wantLegacy := resolveExistingTarget("missing-dir", root, settings.Policy, "call-missing")
		if res.text != wantLegacy {
			t.Fatalf("res.text != resolveExistingTarget:\ngot:\n%s\nwant:\n%s", res.text, wantLegacy)
		}
	})

	t.Run("cwd_is_regular_file", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		settings := bashTestSettings(t, root)
		settings.Policy = workspacePolicy(settings.Policy, tools.ExecutionContext{WorkspaceRoot: root})
		filePath := filepath.Join(root, "plain.txt")
		if err := os.WriteFile(filePath, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}

		res := runShellChildDetailed(
			context.Background(),
			shellChildRun{
				file: settings.Shell,
				argv: []string{"-c", "echo hi"},
				cwd:  "plain.txt",
			},
			settings,
			"",
			tools.ExecutionContext{CallID: "call-file", WorkspaceRoot: root, SessionDir: root},
		)

		gotV2, err := tools.Render(tools.ResultFormatV2, "call-file", res.result)
		if err != nil {
			t.Fatalf("Render(V2) error = %v", err)
		}
		wantV2 := `{"error":"not_a_directory","path":"plain.txt"}` + "\n"
		if gotV2 != wantV2 {
			t.Fatalf("Render(V2) = %q, want %q", gotV2, wantV2)
		}
		wantMeta := tools.ToolMeta{V: 1, OK: false, Code: "not_a_directory", Status: tools.StatusInvalidInput}
		if !reflect.DeepEqual(res.result.Meta, wantMeta) {
			t.Fatalf("Meta = %+v, want %+v", res.result.Meta, wantMeta)
		}
		wantLegacy := tools.ExecutionError("call-file", tools.StatusInvalidInput, "not_a_directory", "The working directory is not a directory", tools.Information{Key: "path", Value: "plain.txt"})
		if res.text != wantLegacy {
			t.Fatalf("res.text != legacy:\ngot:\n%s\nwant:\n%s", res.text, wantLegacy)
		}
	})

	t.Run("write_target_refused", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		settings := bashTestSettings(t, root)
		settings.Policy = workspacePolicy(settings.Policy, tools.ExecutionContext{WorkspaceRoot: root})
		settings.Spill.Enabled = true
		settings.Spill.StorageDir = filepath.Join(root, "bad-spill")
		settings.ProfileOwnRoots = []string{root}

		res := runShellChildDetailed(
			context.Background(),
			shellChildRun{
				file:    settings.Shell,
				argv:    []string{"-c", "echo hi"},
				cwd:     ".",
				section: "tools.native.exec",
			},
			settings,
			"",
			tools.ExecutionContext{CallID: "call-spill-refuse", WorkspaceRoot: root, SessionDir: root},
		)

		gotV2, err := tools.Render(tools.ResultFormatV2, "call-spill-refuse", res.result)
		if err != nil {
			t.Fatalf("Render(V2) error = %v", err)
		}
		if gotV2 != `{"error":"write_target_refused"}`+"\n" {
			t.Fatalf("Render(V2) = %q, want %q", gotV2, `{"error":"write_target_refused"}`+"\n")
		}
		gotV1, err := tools.Render(tools.ResultFormatV1, "call-spill-refuse", res.result)
		if err != nil {
			t.Fatalf("Render(V1) error = %v", err)
		}
		if res.text != gotV1 {
			t.Fatalf("res.text != V1 render:\nres.text:\n%s\ngotV1:\n%s", res.text, gotV1)
		}
	})
}
