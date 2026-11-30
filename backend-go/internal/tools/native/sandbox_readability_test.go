package native

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/worktree"
)

func TestSandboxPathReadableRules(t *testing.T) {
	home := "/home/alice"
	globalDir := "/home/alice/.jad"
	workspace := "/work/proj"
	sessionDir := "/work/proj/.jad/state/s1"
	tempRoot := "/tmp/jad-sandbox-1000"
	ownTmp := tempRoot + "/0123456789abcdef"
	otherTmp := tempRoot + "/fedcba9876543210"
	gitCommon := "/work/proj/.git"
	ownProfileDir := workspace + "/.jad/profile-own/dev/coder"
	otherProfileDir := workspace + "/.jad/profile-own/dev/other"
	ownDataDir := workspace + "/.jad/data/profiles/dev/coder"
	otherDataDir := workspace + "/.jad/data/profiles/dev/other"

	baseScope := sandboxReadScope{
		workspace:    workspace,
		cwd:          workspace,
		tmp:          ownTmp,
		tempRoot:     tempRoot,
		sessionDir:   sessionDir,
		home:         home,
		gitCommonDir: gitCommon,
	}

	sysPaths := sessionfs.SandboxSystemPaths()
	sampleSys := filepath.Join(sysPaths[0], "bin")

	fullSandbox := func() *sessionfs.SandboxSettings {
		return &sessionfs.SandboxSettings{
			Tools:         []string{"exec"},
			Backend:       sessionfs.SandboxBackendBwrap,
			Executable:    "bwrap",
			ReadPaths:     []string{"/"},
			WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			HidePaths:     []string{"{home}/.ssh", globalDir + "/auth", "/work/other/.jad"},
			ReadOnlyPaths: []string{workspace + "/.jad/sandbox", sessionDir},
			SealedPaths:   []string{globalDir, workspace + "/.jad"},
			SealedInner:   []string{workspace + "/.jad/exec", workspace + "/.jad/functions"},
			ProfileHidden: []string{workspace + "/.jad/profile-own", workspace + "/.jad/data/profiles"},
			ProfileShown:  []string{ownProfileDir, ownDataDir},
			ProfileData:   ownDataDir,
		}
	}

	tests := []struct {
		name    string
		sandbox *sessionfs.SandboxSettings
		scope   sandboxReadScope
		target  string
		want    bool
	}{
		// Nil and backend checks.
		{
			name:    "nil sandbox allows any clean absolute path",
			sandbox: nil,
			scope:   baseScope,
			target:  "/etc/passwd",
			want:    true,
		},
		{
			name:    "nil sandbox rejects empty path",
			sandbox: nil,
			scope:   baseScope,
			target:  "",
			want:    false,
		},
		{
			name:    "nil sandbox rejects relative path",
			sandbox: nil,
			scope:   baseScope,
			target:  "relative/file.txt",
			want:    false,
		},
		{
			name: "command backend is conservatively false",
			sandbox: &sessionfs.SandboxSettings{
				Backend: sessionfs.SandboxBackendCommand,
				Command: []string{"firejail"},
			},
			scope:  baseScope,
			target: workspace + "/file.txt",
			want:   false,
		},
		{
			name: "unknown backend is conservatively false",
			sandbox: &sessionfs.SandboxSettings{
				Backend: "custom",
			},
			scope:  baseScope,
			target: workspace + "/file.txt",
			want:   false,
		},
		{
			name: "empty backend is conservatively false",
			sandbox: &sessionfs.SandboxSettings{
				ReadPaths: []string{"/"},
			},
			scope:  baseScope,
			target: workspace + "/file.txt",
			want:   false,
		},

		// Whole filesystem + fixed/user hides + sealed/readonly.
		{
			name:    "whole filesystem allows workspace file",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  workspace + "/main.go",
			want:    true,
		},
		{
			name:    "whole filesystem allows global config file",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  globalDir + "/settings.json",
			want:    true,
		},
		{
			name:    "whole filesystem allows sealed workspace config",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  workspace + "/.jad/workspace.json",
			want:    true,
		},
		{
			name:    "whole filesystem allows sealed inner helper dir",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  workspace + "/.jad/exec/helper.py",
			want:    true,
		},
		{
			name:    "whole filesystem allows readonly session messages",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  sessionDir + "/messages.jsonl",
			want:    true,
		},
		{
			name:    "HidePaths hides home ssh dir",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  home + "/.ssh/id_ed25519",
			want:    false,
		},
		{
			name:    "FixedHidePaths hides G/auth",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  globalDir + "/auth/token.json",
			want:    false,
		},
		{
			name:    "FixedHidePaths hides other workspace .jad",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  "/work/other/.jad/workspace.json",
			want:    false,
		},
		{
			name:    "HidePaths does not hide prefix sibling",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  globalDir + "/auth-extra/file.json",
			want:    true,
		},
		{
			name:    "uncleaned target normalizing into hidden path is false",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  globalDir + "/models/../auth/key.json",
			want:    false,
		},

		// ProfileHidden / ProfileShown.
		{
			name:    "ProfileHidden root itself is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  workspace + "/.jad/profile-own",
			want:    false,
		},
		{
			name:    "ProfileHidden intermediate parent is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  workspace + "/.jad/profile-own/dev",
			want:    false,
		},
		{
			name:    "other profile private dir is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  otherProfileDir + "/doc.md",
			want:    false,
		},
		{
			name:    "other profile data dir is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  otherDataDir + "/notes.md",
			want:    false,
		},
		{
			name:    "own profile private dir is readable",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  ownProfileDir + "/doc.md",
			want:    true,
		},
		{
			name:    "own profile private dir itself is readable",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  ownProfileDir,
			want:    true,
		},
		{
			name:    "own profile data dir is readable",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  ownDataDir + "/notes.md",
			want:    true,
		},
		{
			name: "HidePaths inside ProfileShown overrides shown",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.HidePaths = append(s.HidePaths, ownProfileDir+"/secret.txt")
				return s
			}(),
			scope:  baseScope,
			target: ownProfileDir + "/secret.txt",
			want:   false,
		},

		// Narrow ReadPaths + WritablePaths.
		{
			name: "narrow ReadPaths allows read root",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{sessionfs.SandboxSystemPlaceholder, "{workspace}"}
				return s
			}(),
			scope:  baseScope,
			target: workspace + "/src/a.go",
			want:   true,
		},
		{
			name: "narrow ReadPaths with {system} allows system path",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{sessionfs.SandboxSystemPlaceholder}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: sampleSys,
			want:   true,
		},
		{
			name: "narrow ReadPaths excludes unlisted global dir",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{sessionfs.SandboxSystemPlaceholder, "{workspace}"}
				return s
			}(),
			scope:  baseScope,
			target: globalDir + "/settings.json",
			want:   false,
		},
		{
			name: "narrow ReadPaths keeps ProfileShown when ProfileHidden is visible",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{"{workspace}"}
				return s
			}(),
			scope:  baseScope,
			target: ownProfileDir + "/doc.md",
			want:   true,
		},
		{
			name: "narrow ReadPaths hides ProfileShown when outside ReadPaths and WritablePaths",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{"{workspace}/src"}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: ownProfileDir + "/doc.md",
			want:   false,
		},
		{
			name: "explicit ReadPaths of ProfileShown when ProfileHidden is outside ReadPaths",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{ownProfileDir}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: ownProfileDir + "/doc.md",
			want:   true,
		},
		{
			name: "empty non-nil ReadPaths allows only WritablePaths",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: ownTmp + "/context.json",
			want:   true,
		},
		{
			name: "empty non-nil ReadPaths denies non-writable workspace",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: workspace + "/main.go",
			want:   false,
		},
		{
			name: "nil ReadPaths means whole filesystem readable",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = nil
				return s
			}(),
			scope:  baseScope,
			target: "/opt/tool/bin",
			want:   true,
		},
		{
			name: "ReadOnlyPaths does not grant read access under narrow ReadPaths",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.ReadPaths = []string{"{workspace}/src"}
				s.WritablePaths = []string{"{tmp}"}
				return s
			}(),
			scope:  baseScope,
			target: sessionDir + "/messages.jsonl",
			want:   false,
		},
		{
			name: "unexpanded placeholder in ReadPaths/WritablePaths does not grant read",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"{session_dir}"},
				WritablePaths: []string{"{profile_data}"},
			},
			scope:  sandboxReadScope{workspace: workspace},
			target: sessionDir + "/messages.jsonl",
			want:   false,
		},

		// tempRoot fixed rule.
		{
			name:    "tempRoot itself is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  tempRoot,
			want:    false,
		},
		{
			name:    "other session tmp under tempRoot is hidden",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  otherTmp + "/result.txt",
			want:    false,
		},
		{
			name:    "own tmp under tempRoot is readable",
			sandbox: fullSandbox(),
			scope:   baseScope,
			target:  ownTmp + "/context.json",
			want:    true,
		},

		// Git worktree and isolated run rules.
		{
			name: "git worktree admin hides other worktrees",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"/"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:    "/repo/.git/worktrees/mine-wt",
				gitCommonDir: "/repo/.git",
				ownGitDir:    "/repo/.git/worktrees/mine",
			},
			target: "/repo/.git/worktrees/other/HEAD",
			want:   false,
		},
		{
			name: "git worktree admin keeps own git dir",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"/"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:    "/repo/.git/worktrees/mine-wt",
				gitCommonDir: "/repo/.git",
				ownGitDir:    "/repo/.git/worktrees/mine",
			},
			target: "/repo/.git/worktrees/mine/HEAD",
			want:   true,
		},
		{
			name: "jad-worktrees hides other runs",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"/"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:     "/repo/.git/" + worktree.DefaultDirName + "/run-1/sub",
				gitCommonDir:  "/repo/.git",
				isolatedAdmin: "/repo/.git/" + worktree.DefaultDirName + "/run-1/git",
			},
			target: "/repo/.git/" + worktree.DefaultDirName + "/run-2/sub/file.txt",
			want:   false,
		},
		{
			name: "jad-worktrees keeps own run",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"/"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:     "/repo/.git/" + worktree.DefaultDirName + "/run-1/sub",
				gitCommonDir:  "/repo/.git",
				isolatedAdmin: "/repo/.git/" + worktree.DefaultDirName + "/run-1/git",
			},
			target: "/repo/.git/" + worktree.DefaultDirName + "/run-1/sub/file.txt",
			want:   true,
		},
		{
			name: "isolated run narrows {git_common_dir} in WritablePaths under narrow ReadPaths",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"{workspace}", "{tmp}"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:     "/repo/.git/" + worktree.DefaultDirName + "/run-1",
				tmp:           ownTmp,
				gitCommonDir:  "/repo/.git",
				isolatedAdmin: "/repo/.git/" + worktree.DefaultDirName + "/run-1/git",
			},
			target: "/repo/.git/config",
			want:   false,
		},
		{
			name: "isolated run allows narrowed isolatedAdmin",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"{workspace}", "{tmp}"},
				WritablePaths: []string{"{workspace}", "{git_common_dir}", "{tmp}"},
			},
			scope: sandboxReadScope{
				workspace:     "/repo/.git/" + worktree.DefaultDirName + "/run-1",
				tmp:           ownTmp,
				gitCommonDir:  "/repo/.git",
				isolatedAdmin: "/repo/.git/" + worktree.DefaultDirName + "/run-1/git",
			},
			target: "/repo/.git/" + worktree.DefaultDirName + "/run-1/git/index",
			want:   true,
		},

		// Seatbelt backend.
		{
			name: "seatbelt backend applies same read/hide/profile rules",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.Backend = sessionfs.SandboxBackendSeatbelt
				s.Executable = "sandbox-exec"
				s.ReadPaths = []string{"{workspace}"}
				return s
			}(),
			scope:  baseScope,
			target: ownProfileDir + "/doc.md",
			want:   true,
		},
		{
			name: "seatbelt backend hides HidePaths",
			sandbox: func() *sessionfs.SandboxSettings {
				s := fullSandbox()
				s.Backend = sessionfs.SandboxBackendSeatbelt
				s.Executable = "sandbox-exec"
				return s
			}(),
			scope:  baseScope,
			target: globalDir + "/auth/token.json",
			want:   false,
		},

		// Conservative relative HidePaths / ProfileHidden.
		{
			name: "relative HidePaths fails conservatively",
			sandbox: &sessionfs.SandboxSettings{
				Backend:   sessionfs.SandboxBackendBwrap,
				ReadPaths: []string{"/"},
				HidePaths: []string{"relative/secret"},
			},
			scope:  baseScope,
			target: workspace + "/file.txt",
			want:   false,
		},
		{
			name: "relative ProfileHidden fails conservatively",
			sandbox: &sessionfs.SandboxSettings{
				Backend:       sessionfs.SandboxBackendBwrap,
				ReadPaths:     []string{"/"},
				ProfileHidden: []string{"relative/profile-own"},
			},
			scope:  baseScope,
			target: workspace + "/file.txt",
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var snapshot *sessionfs.SandboxSettings
			if tc.sandbox != nil {
				copied := *tc.sandbox
				if tc.sandbox.ReadPaths != nil {
					copied.ReadPaths = append([]string{}, tc.sandbox.ReadPaths...)
				}
				copied.WritablePaths = append([]string(nil), tc.sandbox.WritablePaths...)
				copied.PlanWritablePaths = append([]string(nil), tc.sandbox.PlanWritablePaths...)
				copied.HidePaths = append([]string(nil), tc.sandbox.HidePaths...)
				copied.ProfileHidden = append([]string(nil), tc.sandbox.ProfileHidden...)
				copied.ProfileShown = append([]string(nil), tc.sandbox.ProfileShown...)
				snapshot = &copied
			}
			got := sandboxPathReadable(tc.sandbox, tc.scope, tc.target)
			if got != tc.want {
				t.Fatalf("sandboxPathReadable(%q) = %v, want %v", tc.target, got, tc.want)
			}
			if !reflect.DeepEqual(tc.sandbox, snapshot) {
				t.Fatalf("sandboxPathReadable mutated SandboxSettings")
			}
		})
	}
}

func TestSandboxPathReadableWithChildCallSandbox(t *testing.T) {
	workspace := "/work/proj"
	profileData := workspace + "/.jad/data/profiles/dev/coder"
	tmp := "/tmp/jad-sandbox-1000/abc"
	scope := sandboxReadScope{
		workspace:  workspace,
		cwd:        workspace,
		tmp:        tmp,
		tempRoot:   "/tmp/jad-sandbox-1000",
		sessionDir: workspace + "/.jad/state/s1",
		home:       "/home/alice",
	}
	configured := &sessionfs.SandboxSettings{
		Tools:             []string{"exec"},
		Backend:           sessionfs.SandboxBackendBwrap,
		Executable:        "bwrap",
		ReadPaths:         []string{"{workspace}/src"},
		WritablePaths:     []string{"{workspace}/.jad/workspace.json", "{tmp}", sessionfs.ProfileDataPlaceholder},
		PlanWritablePaths: []string{"{tmp}"},
		ProfileData:       profileData,
	}
	settings := sessionfs.NativeBashSettings{Sandbox: configured}

	// Normal mode: WritablePaths includes workspace.json and {profile_data}.
	normalSandbox := childCallSandbox("exec", settings, tools.ExecutionContext{WorkspaceRoot: workspace})
	if !sandboxPathReadable(normalSandbox, scope, workspace+"/.jad/workspace.json") {
		t.Fatalf("expected workspace.json readable in normal mode")
	}
	if !sandboxPathReadable(normalSandbox, scope, profileData+"/notes.md") {
		t.Fatalf("expected profile_data readable in normal mode")
	}

	// Plan mode / read_only: ForPlanMode switches WritablePaths to PlanWritablePaths ({tmp}) and clears ProfileData.
	planSandbox := childCallSandbox("exec", settings, tools.ExecutionContext{WorkspaceRoot: workspace, PlanMode: true})
	if sandboxPathReadable(planSandbox, scope, workspace+"/.jad/workspace.json") {
		t.Fatalf("expected workspace.json unreadable in plan mode under narrow ReadPaths")
	}
	if sandboxPathReadable(planSandbox, scope, profileData+"/notes.md") {
		t.Fatalf("expected profile_data unreadable in plan mode under narrow ReadPaths")
	}
	if !sandboxPathReadable(planSandbox, scope, workspace+"/src/main.go") {
		t.Fatalf("expected src/main.go readable in plan mode")
	}
	if !sandboxPathReadable(planSandbox, scope, tmp+"/context.json") {
		t.Fatalf("expected tmp/context.json readable in plan mode")
	}

	// Subagent clears ProfileData even outside plan mode.
	subagentSandbox := childCallSandbox("exec", settings, tools.ExecutionContext{WorkspaceRoot: workspace, AgentDepth: 1})
	if sandboxPathReadable(subagentSandbox, scope, profileData+"/notes.md") {
		t.Fatalf("expected profile_data unreadable for subagent when {profile_data} was its only cover")
	}
	if !sandboxPathReadable(subagentSandbox, scope, workspace+"/.jad/workspace.json") {
		t.Fatalf("expected workspace.json still readable for subagent")
	}

	// PlanSandbox fallback when no sandbox covers exec and PlanMode is true.
	fallback := sessionfs.PlanFallbackSandbox(nil)
	fallbackSettings := sessionfs.NativeBashSettings{PlanSandbox: fallback}
	if got := childCallSandbox("exec", fallbackSettings, tools.ExecutionContext{WorkspaceRoot: workspace}); got != nil {
		t.Fatalf("expected nil sandbox outside plan mode without configured sandbox, got %+v", got)
	}
	if !sandboxPathReadable(nil, scope, "/etc/passwd") {
		t.Fatalf("expected nil sandbox to allow reading")
	}
	if fallback != nil {
		planFallback := childCallSandbox("exec", fallbackSettings, tools.ExecutionContext{WorkspaceRoot: workspace, PlanMode: true})
		if planFallback != nil && !sandboxPathReadable(planFallback, scope, workspace+"/.jad/workspace.json") {
			t.Fatalf("expected PlanFallbackSandbox to keep files readable")
		}
	}

	// Environment.Sandbox covering vs not covering exec.
	envOnlyHooks := tools.ExecutionContext{
		WorkspaceRoot: workspace,
		Environment:   &tools.Environment{Sandbox: &sessionfs.SandboxSettings{Tools: []string{"hooks"}, Backend: sessionfs.SandboxBackendBwrap}},
	}
	if got := childCallSandbox("exec", settings, envOnlyHooks); got != nil {
		t.Fatalf("expected nil sandbox when Environment.Sandbox does not cover exec, got %+v", got)
	}
}

func TestSandboxPathReadableAgreesWithLiveBwrap(t *testing.T) {
	requireBwrap(t)
	if runtime.GOOS != "linux" {
		t.Skip("bwrap test requires linux")
	}
	useOwnTempDir(t)
	base := t.TempDir()
	if real, err := filepath.EvalSymlinks(base); err == nil {
		base = real
	}
	home := filepath.Join(base, "home")
	t.Setenv("HOME", home)
	globalJad := filepath.Join(home, ".jad")
	workspace := filepath.Join(base, "proj")
	sessionDir := filepath.Join(workspace, ".jad", "state", "s1")
	outside := filepath.Join(base, "outside")
	ownProfile := filepath.Join(workspace, ".jad", "profile-own", "dev", "coder")
	otherProfile := filepath.Join(workspace, ".jad", "profile-own", "dev", "other")
	ownData := filepath.Join(workspace, ".jad", "data", "profiles", "dev", "coder")
	otherData := filepath.Join(workspace, ".jad", "data", "profiles", "dev", "other")

	files := map[string]string{
		filepath.Join(workspace, "src", "main.go"):         "main",
		filepath.Join(workspace, ".jad", "workspace.json"): "ws",
		filepath.Join(globalJad, "settings.json"):          "global",
		filepath.Join(globalJad, "auth", "secret.json"):    "auth-secret",
		filepath.Join(home, ".ssh", "id_ed25519"):          "ssh-secret",
		filepath.Join(outside, "note.txt"):                 "outside",
		filepath.Join(sessionDir, "messages.jsonl"):        "msg",
		filepath.Join(ownProfile, "doc.md"):                "own-doc",
		filepath.Join(otherProfile, "doc.md"):              "other-doc",
		filepath.Join(ownData, "notes.md"):                 "own-data",
		filepath.Join(otherData, "notes.md"):               "other-data",
	}
	for path, body := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	sandbox := &sessionfs.SandboxSettings{
		Tools:         []string{"exec"},
		Backend:       sessionfs.SandboxBackendBwrap,
		Executable:    "bwrap",
		ReadPaths:     []string{sessionfs.SandboxSystemPlaceholder, "{workspace}"},
		WritablePaths: []string{"{workspace}", "{tmp}"},
		HidePaths:     []string{"{home}/.ssh", filepath.Join(globalJad, "auth")},
		ReadOnlyPaths: []string{sessionDir},
		SealedPaths:   []string{globalJad, filepath.Join(workspace, ".jad")},
		ProfileHidden: []string{filepath.Join(workspace, ".jad", "profile-own"), filepath.Join(workspace, ".jad", "data", "profiles")},
		ProfileShown:  []string{ownProfile, ownData},
		ProfileData:   ownData,
	}

	execution := tools.ExecutionContext{
		CallID:        "read-probe",
		WorkspaceRoot: workspace,
		SessionDir:    sessionDir,
		SessionKey:    "s1",
	}
	effective := childCallSandbox("exec", sessionfs.NativeBashSettings{Sandbox: sandbox}, execution)
	tmp, err := callTempDir(effective, execution)
	if err != nil {
		t.Fatal(err)
	}
	scope := sandboxReadScope{
		workspace:  workspace,
		cwd:        workspace,
		tmp:        tmp,
		tempRoot:   sandboxTempRoot(),
		sessionDir: sessionDir,
		home:       home,
	}

	var script strings.Builder
	var probes []string
	for path := range files {
		idx := len(probes)
		probes = append(probes, path)
		script.WriteString("if cat '" + path + "' >/dev/null 2>&1; then echo READ:" + string(rune('A'+idx)) + "; else echo BLOCK:" + string(rune('A'+idx)) + "; fi\n")
	}
	output := sandboxedBashIn(t, workspace, sessionDir, sandbox, script.String())
	for idx, path := range probes {
		tag := string(rune('A' + idx))
		got := sandboxPathReadable(effective, scope, path)
		actualReadable := strings.Contains(output, "READ:"+tag+"\n")
		actualBlocked := strings.Contains(output, "BLOCK:"+tag+"\n")
		if actualReadable == actualBlocked {
			t.Fatalf("missing probe result for %s (%s) in:\n%s", tag, path, output)
		}
		if got && !actualReadable {
			t.Fatalf("FALSE READABLE for %s: sandboxPathReadable=true, bwrap blocked\noutput:\n%s", path, output)
		}
		if got != actualReadable {
			t.Errorf("mismatch for %s: sandboxPathReadable=%v, bwrap=%v", path, got, actualReadable)
		}
	}
}

// The configured worktree folder hides the other runs' worktrees from the readability check,
// the sandbox rules (sandboxWorktreeDirRule) and the in-process tools' policy alike.
func TestConfiguredWorktreeDirHidesOtherRuns(t *testing.T) {
	dir := "/srv/trees"
	sandbox := &sessionfs.SandboxSettings{Backend: sessionfs.SandboxBackendBwrap, ReadPaths: []string{"/"}, WorktreeDir: dir}
	plain := *sandbox
	plain.WorktreeDir = ""
	scope := sandboxReadScope{workspace: dir + "/mine", cwd: dir + "/mine"}
	for target, want := range map[string]bool{
		dir + "/mine/a.txt":  true,
		dir + "/other/a.txt": false,
		dir + "/other":       false,
		"/srv/elsewhere/a":   true,
	} {
		if got := sandboxPathReadable(sandbox, scope, target); got != want {
			t.Errorf("readable(%s) = %v, want %v", target, got, want)
		}
	}
	if !sandboxPathReadable(&plain, scope, dir+"/other/a.txt") {
		t.Error("another run's worktree is hidden without a configured folder")
	}
	outside := sandboxReadScope{workspace: "/work/proj", cwd: "/work/proj"}
	if sandboxPathReadable(sandbox, outside, dir+"/mine/a.txt") || !sandboxPathReadable(sandbox, outside, "/work/proj/a.txt") {
		t.Error("a session outside the folder sees a run's worktree, or lost its own")
	}

	// Real folders: the other runs of the configured folder, whatever the repository.
	real := t.TempDir()
	for _, name := range []string{"mine", "other"} {
		if err := os.Mkdir(filepath.Join(real, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := otherRunsWorktrees(filepath.Join(real, "mine"), real), []string{filepath.Join(real, "other")}; !reflect.DeepEqual(got, want) {
		t.Fatalf("other runs = %v, want %v", got, want)
	}
	if got := otherRunsWorktrees(filepath.Join(real, "mine"), ""); got != nil {
		t.Fatalf("other runs without a configured folder = %v", got)
	}
}
