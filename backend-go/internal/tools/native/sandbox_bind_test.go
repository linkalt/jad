package native

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// startPinned starts launch (a /bin/sh child) with own as the caller's files from fd 3 on and
// returns its output.
func startPinned(t *testing.T, launch sandboxLaunch, own ...*os.File) string {
	t.Helper()
	command := exec.Command(launch.resolved, launch.args...)
	command.Args[0] = launch.configured
	command.Dir = launch.dir
	command.ExtraFiles = launch.withExtraFiles(own)
	var output bytes.Buffer
	command.Stdout, command.Stderr = &output, &output
	err := command.Run()
	launch.Close()
	if err != nil {
		t.Logf("sandboxed child: %v", err)
	}
	return output.String()
}

// resolvedTempDir is t.TempDir() without links, as the sandbox rules see it.
func resolvedTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// SEC-05: a writable folder swapped for a link to outside between the sandbox's checks and
// bwrap's start stays the folder the checks saw: bwrap binds the open folder, not the name.
func TestSandboxBindsTheWritableFolderItChecked(t *testing.T) {
	requireBwrap(t)
	useOwnTempDir(t)
	root, outside := resolvedTempDir(t), resolvedTempDir(t)
	build := filepath.Join(root, "sub", "build")
	for _, dir := range []string{build, filepath.Join(outside, "build")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sandbox := bwrapSandbox()
	sandbox.WritablePaths = []string{"{workspace}/sub/build", "{tmp}"}
	script := `touch '` + build + `/escaped' && echo wrote; ls '` + build + `'`
	launch, err := sandboxed(sandbox, sandboxPlace{workspace: root, cwd: root}, "sh", "/bin/sh", []string{"-c", script}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(launch.bindFiles) == 0 {
		t.Fatalf("no pinned binds in %q", launch.args)
	}
	// The swap: sub moves away and a link to outside takes its name.
	if err := os.WriteFile(filepath.Join(build, "original.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "sub"), filepath.Join(root, "sub.moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "sub")); err != nil {
		t.Fatal(err)
	}
	output := startPinned(t, launch)
	t.Logf("output: %s", output)
	if _, err := os.Lstat(filepath.Join(outside, "build", "escaped")); err == nil {
		t.Fatalf("the link's target became writable: %s", output)
	}
	if !strings.Contains(output, "wrote") || !strings.Contains(output, "original.txt") {
		t.Fatalf("the sandbox did not get the checked folder: %s", output)
	}
	if _, err := os.Lstat(filepath.Join(root, "sub.moved", "build", "escaped")); err != nil {
		t.Fatalf("the write did not reach the checked folder: %v", err)
	}
}

// SEC-05, WS-02: the profile's data folder swapped for a link to another folder between the
// checks and bwrap's start is still the checked folder in the sandbox; the link's target is
// neither read nor written.
func TestSandboxBindsTheProfileDataFolderItChecked(t *testing.T) {
	requireBwrap(t)
	f := newProfileSandboxFixture(t, `"{tmp}"`)
	useOwnTempDir(t)
	outside := resolvedTempDir(t)
	writeWorkspaceFile(t, filepath.Join(outside, "notes.md"), "outside-notes")
	data := filepath.Join(f.a, ".jad", "data", "profiles", "dev", "coder")
	if f.config.Sandbox == nil || f.config.Sandbox.ProfileData != data {
		t.Fatalf("sandbox = %+v", f.config.Sandbox)
	}
	script := `cat '` + data + `/notes.md'; echo; echo pinned > '` + data + `/pinned.md' && echo wrote`
	launch, err := sandboxed(f.config.Sandbox, sandboxPlace{workspace: f.a, cwd: f.a}, "sh", "/bin/sh", []string{"-c", script}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(data, data+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, data); err != nil {
		t.Fatal(err)
	}
	output := startPinned(t, launch)
	if !strings.Contains(output, "coder-notes") || strings.Contains(output, "outside-notes") || !strings.Contains(output, "wrote") {
		t.Fatalf("the sandbox did not get the checked data folder: %s", output)
	}
	if _, err := os.Lstat(filepath.Join(outside, "pinned.md")); err == nil {
		t.Fatal("the link's target became writable")
	}
	if written, err := os.ReadFile(filepath.Join(data+".moved", "pinned.md")); err != nil || string(written) != "pinned\n" {
		t.Fatalf("the checked data folder got %q, %v", written, err)
	}
}

// A launch's pinned binds come after the caller's own files: the child keeps fd 3 and up as
// the caller gave them, and bwrap reads each bind from the fd its arguments name.
func TestSandboxBindFilesFollowTheCallersOwnFiles(t *testing.T) {
	requireBwrap(t)
	useOwnTempDir(t)
	root := resolvedTempDir(t)
	own := make([]*os.File, 2)
	for index := range own {
		path := filepath.Join(t.TempDir(), "own")
		if err := os.WriteFile(path, []byte("own-"+string(rune('a'+index))), 0o644); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		own[index] = file
	}
	launch, err := sandboxed(bwrapSandbox(), sandboxPlace{workspace: root, cwd: root}, "sh", "/bin/sh", []string{"-c", `cat <&3; cat <&4; echo; touch inside && echo wrote`}, len(own))
	if err != nil {
		t.Fatal(err)
	}
	if index := slices.Index(launch.args, root); index < 2 || launch.args[index-2] != "--bind-fd" || launch.args[index-1] != strconv.Itoa(3+len(own)) {
		t.Fatalf("the workspace is not bound from fd %d after the caller's files: %q", 3+len(own), launch.args)
	}
	if output := startPinned(t, launch, own...); !strings.Contains(output, "own-aown-b") || !strings.Contains(output, "wrote") {
		t.Fatalf("output = %s", output)
	}
	if _, err := os.Stat(filepath.Join(root, "inside")); err != nil {
		t.Fatal(err)
	}
	for _, file := range launch.bindFiles {
		if err := file.Close(); err == nil {
			t.Fatal("a bind source was left open after the start")
		}
	}
}

// A launch that cannot hand files to its process, or joins an overlay run's holder, binds by
// name as before.
func TestSandboxBindsByNameWithoutFiles(t *testing.T) {
	useOwnTempDir(t)
	root := resolvedTempDir(t)
	sandbox := bwrapSandbox()
	sandbox.Executable = "/bin/true"
	launch, err := sandboxed(sandbox, sandboxPlace{workspace: root, cwd: root}, "sh", "/bin/sh", nil, sandboxBindsByName)
	if err != nil {
		t.Fatal(err)
	}
	if len(launch.bindFiles) != 0 || !strings.Contains(strings.Join(launch.args, " "), "--bind-try "+root+" "+root) || strings.Contains(strings.Join(launch.args, " "), "-fd") {
		t.Fatalf("launch = %q, %d files", launch.args, len(launch.bindFiles))
	}
}

// WS-02: a stdio MCP server started through SandboxCommand serves the whole session, so it
// never writes the profile's data folder, even in the profile's own top-level sandbox; it
// reads the profile's own folders and does not see another profile's. Its binds are pinned
// and reach it as its extra files.
func TestSandboxCommandNeverWritesTheProfileData(t *testing.T) {
	requireBwrap(t)
	f := newProfileSandboxFixture(t, `"{workspace}","{tmp}"`)
	useOwnTempDir(t)
	if f.config.Sandbox == nil || f.config.Sandbox.ProfileData == "" {
		t.Fatalf("sandbox = %+v", f.config.Sandbox)
	}
	command := profileAttempt("data", `echo hi > .jad/data/profiles/dev/coder/mcp.md`) +
		profileAttempt("readdata", `grep -q coder-notes .jad/data/profiles/dev/coder/notes.md`) +
		profileAttempt("readown", `grep -q coder-doc .jad/profile-own/dev/coder/documents/doc.md`) +
		profileAttempt("readother", `cat .jad/profile-own/dev/other/documents/doc.md`) +
		profileAttempt("readotherdata", `cat .jad/data/profiles/dev/other/notes.md`) +
		profileAttempt("workspace", `echo hi > mcp-workspace.txt`)
	file, argv0, args, dir, extraFiles, err := SandboxCommand(f.config.Sandbox, f.a, f.a, "sh", []string{"-c", command})
	if err != nil {
		t.Fatal(err)
	}
	if len(extraFiles) == 0 {
		t.Fatalf("no pinned binds in %q", args)
	}
	output := startPinned(t, sandboxLaunch{configured: argv0, resolved: file, args: args, dir: dir, bindFiles: extraFiles})
	wantProfileOutput(t, "stdio MCP server", output, "data=no", "readdata=yes", "readown=yes", "readother=no", "readotherdata=no", "workspace=yes")
	if _, err := os.Lstat(filepath.Join(f.config.Sandbox.ProfileData, "mcp.md")); err == nil {
		t.Fatal("the MCP server wrote the profile's data folder")
	}
}

// WS-02: a top-level call's language server outlives the call, so it never writes the
// profile's data folder either, and does not see another profile's.
func TestLanguageServerNeverWritesTheProfileData(t *testing.T) {
	requireBwrap(t)
	t.Cleanup(ShutdownLanguageServers)
	f := newProfileSandboxFixture(t, `"{workspace}","{tmp}"`)
	useOwnTempDir(t)
	if f.config.Sandbox == nil || f.config.Sandbox.ProfileData == "" {
		t.Fatalf("sandbox = %+v", f.config.Sandbox)
	}
	sandbox := *f.config.Sandbox
	sandbox.Tools = append(slices.Clone(sandbox.Tools), "lsp")
	writeWorkspaceFile(t, filepath.Join(f.a, "a.fk"), "x\n")
	report := filepath.Join(f.a, "lsp-report.txt")
	run := func(write, read string) string {
		t.Helper()
		ShutdownLanguageServers()
		_ = os.Remove(report)
		settings := fakeLSPSettings(t)
		settings.Servers[0].Env = map[string]string{"JAD_FAKE_LSP": "1", "JAD_FAKE_LSP_REPORT": report, "JAD_FAKE_LSP_WRITE": write, "JAD_FAKE_LSP_READ": read}
		settings.Sandbox = &sandbox
		output := callLSP(t, settings, f.a, map[string]any{"action": "symbols", "path": "a.fk"})
		if strings.Contains(output, `"error"`) {
			t.Fatalf("lsp: %s", output)
		}
		got, err := os.ReadFile(report)
		if err != nil {
			t.Fatalf("no report from the language server: %v", err)
		}
		return string(got)
	}
	data := filepath.Join(sandbox.ProfileData, "lsp.md")
	if got := run(data, filepath.Join(f.a, ".jad", "data", "profiles", "dev", "other", "notes.md")); got != "write=no\nread=no\n" {
		t.Errorf("profile data and another profile's data: %q", got)
	}
	if _, err := os.Lstat(data); err == nil {
		t.Error("the language server wrote the profile's data folder")
	}
	if got := run(filepath.Join(f.a, "lsp-workspace.txt"), filepath.Join(f.a, ".jad", "profile-own", "dev", "coder", "documents", "doc.md")); got != "write=yes\nread=yes\n" {
		t.Errorf("workspace and the profile's own folder: %q", got)
	}
}
