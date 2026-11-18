package native

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func TestPathFailureResultAndResolveExistingTargetResult(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	workspace := filepath.Join(parent, "ws")
	if err := os.MkdirAll(filepath.Join(workspace, "allowed"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workspace, "secret"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(parent, "outside"), 0o755); err != nil {
		t.Fatal(err)
	}
	existingFile := filepath.Join(workspace, "allowed", "ok.txt")
	if err := os.WriteFile(existingFile, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	deniedFile := filepath.Join(workspace, "secret", "data.txt")
	if err := os.WriteFile(deniedFile, []byte("secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(parent, "outside", "x.txt")
	if err := os.WriteFile(outsideFile, []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(workspace, "escape.txt")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Fatal(err)
	}

	// Existing file returns ok=true and a zero Result.
	target, okRes, ok := resolveExistingTargetResult("allowed/ok.txt", workspace, sessionfs.NativePathPolicy{})
	if !ok {
		t.Fatalf("resolveExistingTargetResult(existing) ok = false, want true (res=%+v)", okRes)
	}
	if !reflect.DeepEqual(okRes, tools.Result{}) {
		t.Fatalf("resolveExistingTargetResult(existing) res = %+v, want zero Result", okRes)
	}
	if target.realPath != existingFile {
		t.Fatalf("resolveExistingTargetResult(existing) realPath = %q, want %q", target.realPath, existingFile)
	}
	// Zero pathFailure.result returns zero Result.
	if got := (pathFailure{}).result("anything"); !reflect.DeepEqual(got, tools.Result{}) {
		t.Fatalf("(pathFailure{}).result = %+v, want zero Result", got)
	}

	cases := []struct {
		name          string
		requestedPath string
		workspaceRoot string
		policy        sessionfs.NativePathPolicy
		wantCode      string
		wantStatus    tools.Status
		wantV2        string
	}{
		{
			name:          "not_found",
			requestedPath: "missing.txt",
			workspaceRoot: workspace,
			wantCode:      "not_found",
			wantStatus:    tools.StatusNotFound,
			wantV2:        `{"error":"not_found","path":"missing.txt"}` + "\n",
		},
		{
			name:          "path_outside_workspace",
			requestedPath: "../outside/x.txt",
			workspaceRoot: workspace,
			wantCode:      "path_outside_workspace",
			wantStatus:    tools.StatusForbidden,
			wantV2:        `{"error":"path_outside_workspace","path":"../outside/x.txt"}` + "\n",
		},
		{
			name:          "path_denied",
			requestedPath: "secret/data.txt",
			workspaceRoot: workspace,
			policy: sessionfs.NativePathPolicy{
				Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Join(workspace, "secret")}},
			},
			wantCode:   "path_denied",
			wantStatus: tools.StatusForbidden,
			wantV2:     `{"error":"path_denied","path":"secret/data.txt"}` + "\n",
		},
		{
			name:          "path_outside_agent_paths",
			requestedPath: "secret/data.txt",
			workspaceRoot: workspace,
			policy: sessionfs.NativePathPolicy{
				Within: []string{filepath.Join(workspace, "allowed")},
			},
			wantCode:   "path_outside_agent_paths",
			wantStatus: tools.StatusForbidden,
			wantV2:     `{"error":"path_outside_agent_paths","path":"secret/data.txt"}` + "\n",
		},
		{
			name:          "symlink_outside_workspace",
			requestedPath: "escape.txt",
			workspaceRoot: workspace,
			wantCode:      "symlink_outside_workspace",
			wantStatus:    tools.StatusForbidden,
			wantV2:        `{"error":"symlink_outside_workspace","path":"escape.txt"}` + "\n",
		},
		{
			name:          "workspace_unavailable",
			requestedPath: "missing.txt",
			workspaceRoot: filepath.Join(parent, "no-such-workspace"),
			wantCode:      "workspace_unavailable",
			wantStatus:    tools.StatusError,
			wantV2:        `{"error":"workspace_unavailable"}` + "\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, failure := resolveExistingTargetFailure(tc.requestedPath, tc.workspaceRoot, tc.policy)
			if failure.code != tc.wantCode {
				t.Fatalf("failure.code = %q, want %q", failure.code, tc.wantCode)
			}

			_, res, gotOK := resolveExistingTargetResult(tc.requestedPath, tc.workspaceRoot, tc.policy)
			if gotOK {
				t.Fatalf("resolveExistingTargetResult ok = true, want false")
			}

			wantMeta := tools.ToolMeta{V: 1, OK: false, Code: tc.wantCode, Status: tc.wantStatus}
			if !reflect.DeepEqual(res.Meta, wantMeta) {
				t.Fatalf("res.Meta = %+v, want %+v", res.Meta, wantMeta)
			}
			if res.Msg != "" {
				t.Fatalf("res.Msg = %q, want empty", res.Msg)
			}
			if res.Retry {
				t.Fatalf("res.Retry = true, want false")
			}

			gotV1, err := tools.Render(tools.ResultFormatV1, "c", res)
			if err != nil {
				t.Fatalf("Render(V1) error = %v", err)
			}
			wantV1 := failure.render("c")
			if gotV1 != wantV1 {
				t.Fatalf("Render(V1) mismatch:\ngot:\n%s\nwant:\n%s", gotV1, wantV1)
			}

			gotV2, err := tools.Render(tools.ResultFormatV2, "c", res)
			if err != nil {
				t.Fatalf("Render(V2) error = %v", err)
			}
			if gotV2 != tc.wantV2 {
				t.Fatalf("Render(V2) = %q, want %q", gotV2, tc.wantV2)
			}

			if tc.name == "path_outside_workspace" {
				if !strings.Contains(gotV1, "path: ../x.txt\n") {
					t.Fatalf("H11 v1 should show safeErrorPath ../x.txt, got:\n%s", gotV1)
				}
				if !strings.Contains(gotV2, `"path":"../outside/x.txt"`) {
					t.Fatalf("H11 v2 should show requested ../outside/x.txt, got:\n%s", gotV2)
				}
			}
		})
	}
}

func TestLibraryListingResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		listing      libraryListing
		wantV2       string
		wantV2Prefix string
		wantV2Suffix string
	}{
		{
			name: "untruncated_with_legend_and_entries",
			listing: libraryListing{
				callID:     "c1",
				legend:     []string{"# legend 1", "# legend 2"},
				entries:    []string{"alpha: first", "beta: second"},
				summary:    "2 helpers",
				shown:      2,
				matched:    2,
				scanned:    2,
				files:      2,
				maxResults: 10,
			},
			wantV2: "{}\n# legend 1\n# legend 2\nalpha: first\nbeta: second",
		},
		{
			name: "truncated_shown_lt_matched",
			listing: libraryListing{
				callID:     "c2",
				legend:     []string{"# legend"},
				entries:    []string{"alpha: first", "beta: second"},
				summary:    "2 helpers",
				shown:      2,
				matched:    5,
				scanned:    5,
				files:      5,
				maxResults: 10,
			},
			wantV2: `{"cut":true,"shown":"2 of 5"}` + "\n# legend\nalpha: first\nbeta: second",
		},
		{
			name: "truncated_scanned_lt_files",
			listing: libraryListing{
				callID:     "c3",
				legend:     []string{"# legend"},
				entries:    []string{"alpha: first"},
				summary:    "1 helper",
				shown:      1,
				matched:    1,
				scanned:    3,
				files:      7,
				maxResults: 10,
			},
			wantV2Prefix: `{"cut":true,"shown":"1 of 1; scanned 3 of 7 files"}` + "\n",
			wantV2Suffix: "# legend\nalpha: first",
		},
		{
			name: "problems_over_max_results",
			listing: libraryListing{
				callID:         "c4",
				legend:         []string{"# legend"},
				entries:        []string{"alpha: first"},
				problems:       []string{"p1", "p2", "p3", "p4"},
				problemsHeader: "malformed files (4):",
				summary:        "1 helper, 4 malformed files",
				shown:          1,
				matched:        1,
				scanned:        5,
				files:          5,
				maxResults:     2,
			},
			wantV2: "{}\n# legend\nalpha: first\n\nmalformed files (4):\n- p1\n- p2\n- …and 2 more",
		},
		{
			name: "no_lines_at_all",
			listing: libraryListing{
				callID:     "c5",
				summary:    "0 helpers",
				shown:      0,
				matched:    0,
				scanned:    0,
				files:      0,
				maxResults: 10,
			},
			wantV2: "{}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res := libraryListingResult(tc.listing)

			wantMeta := tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}
			if !reflect.DeepEqual(res.Meta, wantMeta) {
				t.Fatalf("res.Meta = %+v, want %+v", res.Meta, wantMeta)
			}

			gotV2, err := tools.Render(tools.ResultFormatV2, tc.listing.callID, res)
			if err != nil {
				t.Fatalf("Render(V2) error = %v", err)
			}
			if tc.wantV2 != "" && gotV2 != tc.wantV2 {
				t.Fatalf("Render(V2) mismatch:\ngot:\n%q\nwant:\n%q", gotV2, tc.wantV2)
			}
			if tc.wantV2Prefix != "" && !strings.HasPrefix(gotV2, tc.wantV2Prefix) {
				t.Fatalf("Render(V2) = %q, want prefix %q", gotV2, tc.wantV2Prefix)
			}
			if tc.wantV2Suffix != "" && !strings.HasSuffix(gotV2, tc.wantV2Suffix) {
				t.Fatalf("Render(V2) = %q, want suffix %q", gotV2, tc.wantV2Suffix)
			}
			// H6: no summary/truncated/suggestion prose in v2 head.
			headLine, _, _ := strings.Cut(gotV2, "\n")
			for _, forbidden := range []string{`"summary"`, `"truncated"`, `"suggestion"`} {
				if strings.Contains(headLine, forbidden) {
					t.Fatalf("H6: v2 head %s must not contain %s", headLine, forbidden)
				}
			}

			gotV1, err := tools.Render(tools.ResultFormatV1, tc.listing.callID, res)
			if err != nil {
				t.Fatalf("Render(V1) error = %v", err)
			}
			wrappedV1 := renderLibraryListing(tc.listing)
			if stripContentTokens(wrappedV1) != stripContentTokens(gotV1) {
				t.Fatalf("v1 mismatch:\nwrapped:\n%s\ndirect:\n%s", wrappedV1, gotV1)
			}
		})
	}
}
