package sessionfs

import (
	"jad/backend-go/internal/sessionfs/layouttest"
	"path/filepath"
	"strings"
	"testing"
)

// A plain relative functions_dir is relative to W, "{cwd}/..." to the working directory, and
// without a W everything is relative to the working directory; a value no tool can use is an
// error naming why (T-069 D8).
func TestSplitFunctionsDir(t *testing.T) {
	for _, c := range []struct {
		name, configured, workspaceDir, cwd string
		base, rel, err                      string
	}{
		{name: "default under W", configured: ".jad/exec", workspaceDir: "/w", cwd: "/w/sub", base: "/w", rel: ".jad/exec"},
		{name: "cwd prefix", configured: "{cwd}/lib/fn", workspaceDir: "/w", cwd: "/w/sub", base: "/w/sub", rel: "lib/fn"},
		{name: "cwd prefix extra slashes", configured: "{cwd}//lib", workspaceDir: "/w", cwd: "/w/sub", base: "/w/sub", rel: "lib"},
		{name: "no W", configured: ".jad/exec", cwd: "/p", base: "/p", rel: ".jad/exec"},
		{name: "no W cwd prefix", configured: "{cwd}/x", cwd: "/p", base: "/p", rel: "x"},
		{name: "other placeholder is a name", configured: "{workspace}/x", workspaceDir: "/w", cwd: "/p", base: "/w", rel: "{workspace}/x"},
		{name: "empty", configured: " ", workspaceDir: "/w", cwd: "/p", err: "is empty"},
		{name: "absolute", configured: "/abs/fn", workspaceDir: "/w", cwd: "/p", err: "must be relative"},
		{name: "dot-dot", configured: "a/../b", workspaceDir: "/w", cwd: "/p", err: "must not contain .."},
		{name: "cwd dot-dot", configured: "{cwd}/../x", workspaceDir: "/w", cwd: "/p", err: "must not contain .."},
		{name: "bare cwd", configured: "{cwd}", workspaceDir: "/w", cwd: "/p", err: "needs a path after {cwd}"},
		{name: "cwd slash", configured: "{cwd}/", workspaceDir: "/w", cwd: "/p", err: "needs a path after {cwd}"},
		{name: "cwd dot", configured: "{cwd}/.", workspaceDir: "/w", cwd: "/p", err: "needs a path after {cwd}"},
		{name: "cwd glued", configured: "{cwd}x/y", workspaceDir: "/w", cwd: "/p", err: "followed by a / and a path"},
		{name: "nothing known", configured: "fn", err: "workspace root is unknown"},
		{name: "cwd prefix without cwd", configured: "{cwd}/fn", workspaceDir: "/w", err: "workspace root is unknown"},
	} {
		base, rel, err := SplitFunctionsDir(c.configured, c.workspaceDir, c.cwd)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%s: error = %v, want %q", c.name, err, c.err)
			}
			continue
		}
		if err != nil || base != c.base || rel != c.rel {
			t.Errorf("%s: = %q, %q, %v; want %q, %q", c.name, base, rel, err, c.base, c.rel)
		}
	}
}

// The write-target check judges functions_dir where the tools resolve it: a relative one from
// W, "{cwd}/..." from the working directory, so a profile-own folder is caught either way.
func TestWriteTargetsJudgeFunctionsDirFromWOrTheCWD(t *testing.T) {
	w := t.TempDir()
	cwd := filepath.Join(t.TempDir(), "elsewhere")
	own := filepath.Join(w, ".jad", "profile-own")
	cwdOwn := filepath.Join(cwd, "own")
	layout := Layout{ProfileOwnRoots: []string{own, cwdOwn}}
	check := func(functionsDir string) error {
		return layout.checkWriteTargets("p", SessionConfig{WorkspaceDir: w, WorkingDir: cwd, NativeExec: &NativeExecSettings{FunctionsDir: functionsDir}})
	}
	for name, dir := range map[string]string{
		"relative into W":       ".jad/profile-own/dev/coder",
		"cwd into its own":      "{cwd}/own/fn",
		"absolute into W":       filepath.Join(own, "dev"),
		"absolute into cwd own": filepath.Join(cwdOwn, "fn"),
	} {
		if err := check(dir); err == nil || !strings.Contains(err.Error(), "profile-own folder") {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, dir := range map[string]string{
		"default":               ".jad/exec",
		"under the cwd":         "{cwd}/.jad/profile-own",
		"relative is not cwd's": "own/fn",
	} {
		if err := check(dir); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Without a W the relative value is the working directory's, as the tools take it.
	noW := SessionConfig{WorkingDir: cwd, NativeToolSmith: &NativeToolSmithSettings{FunctionsDir: "own/fn"}}
	if err := layout.checkWriteTargets("p", noW); err == nil {
		t.Error("without a W a relative functions_dir was not taken from the cwd")
	}
}

// A loaded session with its cwd outside W: the relative functions_dir is checked in W, and
// "{cwd}/..." in the cwd (the config carries both).
func TestLoadedWorkspaceChecksFunctionsDirFromW(t *testing.T) {
	newLoad := func(t *testing.T, functionsDir string) error {
		cwd := t.TempDir()
		location, _ := layoutLocation(t, layouttest.Spec{CWD: cwd, Native: map[string]any{"exec": map[string]any{"functions_dir": functionsDir}}})
		_, err := LoadSessionSettings(location, "", "")
		return err
	}
	if err := newLoad(t, ".jad/profile-own/dev/coder/documents"); err == nil || !strings.Contains(err.Error(), "profile-own folder") {
		t.Errorf("a relative functions_dir into W/.jad/profile-own with the cwd elsewhere: %v", err)
	}
	if err := newLoad(t, ".jad/exec"); err != nil {
		t.Errorf("the default functions_dir: %v", err)
	}
	if err := newLoad(t, "{cwd}/.jad/profile-own"); err != nil {
		t.Errorf("a functions_dir under the cwd, where there is no profile-own folder: %v", err)
	}
}
