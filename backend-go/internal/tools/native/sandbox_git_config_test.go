package native

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

func writeGitConfigFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestGitConfigHooksPaths(t *testing.T) {
	dir := t.TempDir()
	home := "/home/alice"
	for name, test := range map[string]struct {
		text string
		want []string
	}{
		"plain":            {"[core]\n\thooksPath = .githooks\n", []string{".githooks"}},
		"case":             {"[CORE]\nHOOKSPATH=.h\n", []string{".h"}},
		"absolute":         {"[core]\n\thooksPath = /opt/hooks\n", []string{"/opt/hooks"}},
		"home":             {"[core]\n\thooksPath = ~/hooks\n", []string{"/home/alice/hooks"}},
		"quoted":           {"[core]\n\thooksPath = \".git hooks\"  \n", []string{".git hooks"}},
		"escapes":          {"[core]\n\thooksPath = \"a\\\\b\\\"c\"\n", []string{`a\b"c`}},
		"comment":          {"[core]\n\thooksPath = .h # why\n\t; other\n", []string{".h"}},
		"semicolon":        {"[core]\n\thooksPath = .h ; why\n", []string{".h"}},
		"quoted comment":   {"[core]\n\thooksPath = \".h # not\"\n", []string{".h # not"}},
		"empty":            {"[core]\n\thooksPath =\n", nil},
		"boolean":          {"[core]\n\thooksPath\n", nil},
		"same line":        {"[core] hooksPath = .h\n", []string{".h"}},
		"other section":    {"[user]\n\thooksPath = .h\n[core \"x\"]\n\thooksPath = .x\n", nil},
		"no section":       {"hooksPath = .h\n", nil},
		"later section":    {"[core]\n\tbare = false\n[alias]\n\thooksPath = .h\n", nil},
		"continuation":     {"[core]\n\thooksPath = .git\\\nhooks\n", []string{".githooks"}},
		"commented header": {"# [core]\n[user]\n\thooksPath = .h\n", nil},
		"twice":            {"[core]\n\thooksPath = .a\n\thooksPath = .b\n", []string{".a", ".b"}},
		"broken header":    {"[core\n\thooksPath = .h\n[core]\n\thooksPath = .ok\n", []string{".ok"}},
	} {
		path := filepath.Join(dir, name+".conf")
		writeGitConfigFile(t, path, test.text)
		if got := gitConfigHooksPaths([]string{path}, home); !reflect.DeepEqual(got, test.want) {
			t.Errorf("%s: got %q, want %q", name, got, test.want)
		}
	}
	if got := gitConfigHooksPaths([]string{filepath.Join(dir, "missing")}, home); got != nil {
		t.Errorf("a missing file gave %q", got)
	}
}

func TestGitConfigIncludes(t *testing.T) {
	dir := t.TempDir()
	home := t.TempDir()
	writeGitConfigFile(t, filepath.Join(dir, "main"), "[include]\n\tpath = sub/extra.conf\n[includeIf \"gitdir:/x/\"]\n\tpath = ~/cond.conf\n[core]\n\thooksPath = .main\n")
	writeGitConfigFile(t, filepath.Join(dir, "sub", "extra.conf"), "[core]\n\thooksPath = .extra\n[include]\n\tpath = deeper.conf\n")
	writeGitConfigFile(t, filepath.Join(dir, "sub", "deeper.conf"), "[core]\n\thooksPath = .deeper\n")
	writeGitConfigFile(t, filepath.Join(home, "cond.conf"), "[core]\n\thooksPath = .cond\n")
	want := []string{".extra", ".deeper", ".cond", ".main"}
	if got := gitConfigHooksPaths([]string{filepath.Join(dir, "main")}, home); !reflect.DeepEqual(got, want) {
		t.Fatalf("includes: got %q, want %q", got, want)
	}

	// A cycle is read once; a chain deeper than the bound stops.
	writeGitConfigFile(t, filepath.Join(dir, "a"), "[include]\n\tpath = b\n[core]\n\thooksPath = .a\n")
	writeGitConfigFile(t, filepath.Join(dir, "b"), "[include]\n\tpath = a\n[core]\n\thooksPath = .b\n")
	if got, want := gitConfigHooksPaths([]string{filepath.Join(dir, "a")}, home), []string{".b", ".a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cycle: got %q, want %q", got, want)
	}
	for index := 0; index <= gitConfigIncludeDepth+2; index++ {
		next := ""
		if index <= gitConfigIncludeDepth+1 {
			next = "[include]\n\tpath = chain" + string(rune('0'+index+1)) + "\n"
		}
		writeGitConfigFile(t, filepath.Join(dir, "chain"+string(rune('0'+index))), next+"[core]\n\thooksPath = .c"+string(rune('0'+index))+"\n")
	}
	got := gitConfigHooksPaths([]string{filepath.Join(dir, "chain0")}, home)
	if len(got) != gitConfigIncludeDepth+1 || got[0] != "."+"c"+string(rune('0'+gitConfigIncludeDepth)) {
		t.Fatalf("depth bound: got %q", got)
	}
}

// The rules for core.hooksPath: read-only inside a writable folder, existing or missing,
// resolved through links, and none where they would make a writable root read-only.
func TestSandboxHooksPathRules(t *testing.T) {
	root := gitRepository(t)
	common := filepath.Join(root, ".git")
	write := func(file, text string) {
		t.Helper()
		writeGitConfigFile(t, filepath.Join(common, file), text)
	}
	place := sandboxPlace{workspace: root}
	rules := func(writable ...string) []sandboxRule {
		t.Helper()
		return sandboxHooksPathRules(place, common, common, writable, nil)
	}

	write("config", "[core]\n\thooksPath = .githooks\n")
	got := rules(root)
	want := []sandboxRule{{kind: sandboxReadOnly, path: filepath.Join(root, ".githooks"), dir: true, missing: true}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("missing: %+v", got)
	}
	if err := os.Mkdir(filepath.Join(root, ".githooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got = rules(root); !reflect.DeepEqual(got, []sandboxRule{{kind: sandboxReadOnly, path: filepath.Join(root, ".githooks"), dir: true}}) {
		t.Fatalf("existing: %+v", got)
	}
	if got = rules(filepath.Join(root, "src")); got != nil {
		t.Fatalf("outside the writable folders: %+v", got)
	}

	// Relative to the checkout's top folder, not the workspace folder inside it.
	write("config", "[core]\n\thooksPath = .githooks\n")
	nested := filepath.Join(root, "keep")
	if got = sandboxHooksPathRules(sandboxPlace{workspace: nested}, common, common, []string{root}, nil); len(got) != 1 || got[0].path != filepath.Join(root, ".githooks") {
		t.Fatalf("from a folder inside the checkout: %+v", got)
	}

	// A missing path below a missing folder, and one below a file, which cannot be made.
	write("config", "[core]\n\thooksPath = a/b/c\n")
	if got = rules(root); len(got) != 1 || !got[0].missing || got[0].path != filepath.Join(root, "a", "b", "c") {
		t.Fatalf("nested missing: %+v", got)
	}
	write("config", "[core]\n\thooksPath = a.txt/hooks\n")
	if got = rules(root); got != nil {
		t.Fatalf("below a file: %+v", got)
	}

	// The root itself or a folder holding a writable root cannot be kept without losing it.
	write("config", "[core]\n\thooksPath = .\n")
	if got = rules(root); got != nil {
		t.Fatalf("the writable root itself: %+v", got)
	}
	write("config", "[core]\n\thooksPath = keep\n")
	if got = rules(root, filepath.Join(root, "keep", "inner")); got != nil {
		t.Fatalf("a folder that holds a writable root: %+v", got)
	}

	// A link is followed to where it leads; one to nowhere is left alone.
	write("config", "[core]\n\thooksPath = link\n")
	if err := os.Symlink("keep", filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if got = rules(root); len(got) != 1 || got[0].path != filepath.Join(root, "keep") || got[0].missing {
		t.Fatalf("a link: %+v", got)
	}
	write("config", "[core]\n\thooksPath = dangling\n")
	if err := os.Symlink("nowhere", filepath.Join(root, "dangling")); err != nil {
		t.Fatal(err)
	}
	if got = rules(root); got != nil {
		t.Fatalf("a dangling link: %+v", got)
	}

	// The worktree's own files count too, and an earlier rule that keeps the folder read-only
	// makes another one needless (a missing one could not even be made there).
	write("config", "")
	write("config.worktree", "[core]\n\thooksPath = wt-hooks\n")
	if got = rules(root); len(got) != 1 || got[0].path != filepath.Join(root, "wt-hooks") {
		t.Fatalf("config.worktree: %+v", got)
	}
	earlier := []sandboxRule{{kind: sandboxReadOnly, path: root, dir: true}}
	if got = sandboxHooksPathRules(place, common, common, []string{root}, earlier); got != nil {
		t.Fatalf("under a read-only rule: %+v", got)
	}
	earlier = []sandboxRule{{kind: sandboxReadOnly, path: root, dir: true, inner: []string{filepath.Join(root, "wt-hooks")}}}
	if got = sandboxHooksPathRules(place, common, common, []string{root}, earlier); len(got) != 1 {
		t.Fatalf("under a read-only rule that binds the folder writable again: %+v", got)
	}
}

// The configured worktree folder is hidden but for the call's own run, in a repository or not;
// the repository's own jad-worktrees folder is not hidden twice.
func TestSandboxWorktreeDirRule(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "mine"), 0o755); err != nil {
		t.Fatal(err)
	}
	all := func(string) bool { return true }
	sandbox := &sessionfs.SandboxSettings{WorktreeDir: dir}
	mine := filepath.Join(dir, "mine")

	rules := sandboxFixedRules(sandboxPlace{workspace: mine}, []string{mine}, sandbox, nil, all)
	var found *sandboxRule
	for index := range rules {
		if rules[index].kind == sandboxHide && rules[index].path == dir {
			found = &rules[index]
		}
	}
	if found == nil || len(found.keep) != 1 || found.keep[0].path != mine || !found.keep[0].write {
		t.Fatalf("a run's own worktree is kept: %+v", rules)
	}

	// A session outside the folder keeps nothing of it.
	rules = sandboxFixedRules(sandboxPlace{workspace: t.TempDir()}, nil, sandbox, nil, all)
	found = nil
	for index := range rules {
		if rules[index].path == dir {
			found = &rules[index]
		}
	}
	if found == nil || found.kind != sandboxHide || len(found.keep) != 0 {
		t.Fatalf("the folder is hidden whole: %+v", rules)
	}

	for name, test := range map[string]struct {
		dir     string
		place   string
		visible func(string) bool
	}{
		"unset":     {"", t.TempDir(), all},
		"missing":   {filepath.Join(dir, "none"), t.TempDir(), all},
		"a file":    {filepath.Join(dir, "mine", "f"), t.TempDir(), all},
		"unseen":    {dir, t.TempDir(), func(string) bool { return false }},
		"workspace": {dir, dir, all},
	} {
		if name == "a file" {
			writeGitConfigFile(t, test.dir, "x")
		}
		got := sandboxFixedRules(sandboxPlace{workspace: test.place}, nil, &sessionfs.SandboxSettings{WorktreeDir: test.dir}, nil, test.visible)
		for _, rule := range got {
			if rule.path == dir || (test.dir != "" && rule.path == test.dir) {
				t.Errorf("%s: a rule for the folder: %+v", name, rule)
			}
		}
	}
}
