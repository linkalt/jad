package app

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// WS-02, SEC-05: the session's stdio MCP wrapper starts a server in the session's sandbox with
// its binds pinned (the files reach the server), the profile's data folder read-only and the
// other profiles' folders hidden, even for the profile's own top-level sandbox.
func TestSessionMCPWrapperKeepsTheProfileDataReadOnly(t *testing.T) {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		t.Skip("bwrap is not installed")
	}
	if out, err := exec.Command(bwrap, "--unshare-all", "--ro-bind", "/", "/", "true").CombinedOutput(); err != nil {
		t.Skipf("bwrap cannot create namespaces here: %v %s", err, out)
	}
	workspace, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hidden := filepath.Join(workspace, ".jad", "data", "profiles")
	own, other := filepath.Join(hidden, "dev", "coder"), filepath.Join(hidden, "dev", "other")
	for _, dir := range []string{own, other} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte(filepath.Base(dir)+"-notes"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	sandbox := &sessionfs.SandboxSettings{
		Backend: sessionfs.SandboxBackendBwrap, Executable: bwrap, Tools: []string{"mcp"}, ReadPaths: []string{"/"},
		WritablePaths: []string{"{workspace}", "{tmp}"}, ProfileHidden: []string{hidden}, ProfileShown: []string{own}, ProfileData: own,
	}
	_, wrap := mcpSandboxWrapper(sessionfs.SessionConfig{WorkingDir: workspace, Sandbox: sandbox})
	if wrap == nil {
		t.Fatal("no wrapper for a sandbox that covers mcp")
	}
	attempt := func(name, command string) string {
		return `if ( ` + command + ` ) 2>/dev/null; then echo "` + name + `=yes"; else echo "` + name + `=no"; fi; `
	}
	script := attempt("data", `echo hi > .jad/data/profiles/dev/coder/mcp.md`) +
		attempt("readdata", `grep -q coder-notes .jad/data/profiles/dev/coder/notes.md`) +
		attempt("readother", `cat .jad/data/profiles/dev/other/notes.md`) +
		attempt("workspace", `echo hi > mcp.txt`)
	launch, err := wrap("sh", []string{"-c", script}, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if len(launch.ExtraFiles) == 0 {
		t.Fatalf("no pinned binds in %q", launch.Args)
	}
	command := exec.Command(launch.File, launch.Args...)
	command.Args[0], command.Dir, command.ExtraFiles = launch.Argv0, launch.Dir, launch.ExtraFiles
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	runErr := command.Run()
	for _, file := range launch.ExtraFiles {
		_ = file.Close()
	}
	if runErr != nil {
		t.Fatalf("%v: %s", runErr, output.String())
	}
	for _, want := range []string{"data=no", "readdata=yes", "readother=no", "workspace=yes"} {
		if !strings.Contains(output.String(), want) {
			t.Errorf("want %s in:\n%s", want, output.String())
		}
	}
	if _, err := os.Lstat(filepath.Join(own, "mcp.md")); err == nil {
		t.Error("the MCP server wrote the profile's data folder")
	}
}
