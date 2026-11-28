package sessionfs

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/sessionfs/layouttest"
)

// promptDocFixture is a catalog-layout session with default prompt document folders: g and w
// are G/system_instructions and W/.jad/system_instructions, cwd the session's working
// directory.
type promptDocFixture struct {
	layouttest.Fixture
	g, w, cwd string
}

func newPromptDocFixture(t *testing.T, spec layouttest.Spec) promptDocFixture {
	t.Helper()
	fixture := layouttest.Write(t, spec)
	return promptDocFixture{
		Fixture: fixture,
		g:       filepath.Join(fixture.GlobalDir, "system_instructions"),
		w:       filepath.Join(fixture.Workspace, ".jad", "system_instructions"),
		cwd:     fixture.CWD,
	}
}

func (f promptDocFixture) load(t *testing.T) (SessionConfig, error) {
	t.Helper()
	config, err := Load(LoadOptions{WorkingDir: f.Workspace, GlobalDir: f.GlobalDir, Environment: map[string]string{}})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	location, err := Resolve(config.Roots, f.SessionID)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	return LoadSessionSettings(location, "", "")
}

func (f promptDocFixture) mustLoad(t *testing.T) SessionConfig {
	t.Helper()
	config, err := f.load(t)
	if err != nil {
		t.Fatalf("LoadSessionSettings: %v", err)
	}
	return config
}

func wantDocuments(t *testing.T, config SessionConfig, paths []string, text string) {
	t.Helper()
	if !slices.Equal(config.PromptDocuments, paths) {
		t.Fatalf("documents = %v, want %v", config.PromptDocuments, paths)
	}
	if config.Model.PromptText != text {
		t.Fatalf("prompt = %q, want %q", config.Model.PromptText, text)
	}
}

func TestDefaultPromptDocumentsAreTheGlobalThenTheWorkspaceFolder(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{})
	writeFileT(t, filepath.Join(f.g, "b.md"), "B")
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.w, "c.md"), "C")
	writeFileT(t, filepath.Join(f.g, ".hidden.md"), "hidden")
	writeFileT(t, filepath.Join(f.g, "sub", "nested.md"), "nested")
	// A working directory file with another name is never read.
	writeFileT(t, filepath.Join(f.cwd, "README.md"), "readme")

	wantDocuments(t, f.mustLoad(t), []string{
		filepath.Join(f.g, "a.md"), filepath.Join(f.g, "b.md"), filepath.Join(f.w, "c.md"),
	}, "A\n\nB\n\nC")
}

func TestNoDefaultFolderMeansNoDefaultDocument(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{})
	config := f.mustLoad(t)
	wantDocuments(t, config, nil, "")
	if !slices.Equal(config.PromptDocumentDirs, []string{f.g, f.w}) {
		t.Fatalf("watched = %v, want both default folders", config.PromptDocumentDirs)
	}
}

func TestWorkspaceAndWorkingDirectoryFilesOverwriteTheSameNameInPlace(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{})
	writeFileT(t, filepath.Join(f.g, "a.md"), "global a")
	writeFileT(t, filepath.Join(f.g, "b.md"), "global b")
	writeFileT(t, filepath.Join(f.g, "d.md"), "global d")
	writeFileT(t, filepath.Join(f.w, "a.md"), "workspace a")
	writeFileT(t, filepath.Join(f.w, "c.md"), "workspace c")
	writeFileT(t, filepath.Join(f.w, "d.md"), "workspace d")
	writeFileT(t, filepath.Join(f.cwd, "d.md"), "cwd d")
	writeFileT(t, filepath.Join(f.cwd, "README.md"), "readme")
	// A folder in the working directory is not a file and does not take the place of one.
	if err := os.MkdirAll(filepath.Join(f.cwd, "b.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	wantDocuments(t, f.mustLoad(t), []string{
		filepath.Join(f.w, "a.md"), filepath.Join(f.g, "b.md"), filepath.Join(f.cwd, "d.md"), filepath.Join(f.w, "c.md"),
	}, "workspace a\n\nglobal b\n\ncwd d\n\nworkspace c")
}

func TestDefaultPromptDocumentsReachingOneFileAreReadOnce(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{})
	writeFileT(t, filepath.Join(f.g, "a.md"), "A")
	writeFileT(t, filepath.Join(f.g, "m.md"), "M")
	if err := os.MkdirAll(f.w, 0o755); err != nil {
		t.Fatal(err)
	}
	// The workspace's z.md is a link to the global a.md: one file, in the place of the first.
	if err := os.Symlink(filepath.Join(f.g, "a.md"), filepath.Join(f.w, "z.md")); err != nil {
		t.Fatal(err)
	}
	wantDocuments(t, f.mustLoad(t), []string{filepath.Join(f.w, "z.md"), filepath.Join(f.g, "m.md")}, "A\n\nM")
}

func TestDefaultPromptDocumentFoldersFailLoudly(t *testing.T) {
	t.Run("a default folder that is a file", func(t *testing.T) {
		f := newPromptDocFixture(t, layouttest.Spec{})
		writeFileT(t, f.g, "not a folder")
		if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "is not a directory") || !strings.Contains(err.Error(), f.g) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("a broken link in a default folder", func(t *testing.T) {
		f := newPromptDocFixture(t, layouttest.Spec{})
		if err := os.MkdirAll(f.w, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.w, "gone.md"), filepath.Join(f.w, "link.md")); err != nil {
			t.Fatal(err)
		}
		if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "link.md") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestAnEmptyPromptDocumentListOptsOutOfTheDefaults(t *testing.T) {
	for name, tc := range map[string]struct {
		extra map[string]any
		want  []string
	}{
		"omitted":  {nil, []string{"a.md"}},
		"empty":    {map[string]any{"prompt_documents": []string{}}, nil},
		"explicit": {map[string]any{"prompt_documents": []string{"mine.md"}}, []string{"mine.md"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: tc.extra})
			writeFileT(t, filepath.Join(f.g, "a.md"), "A")
			writeFileT(t, filepath.Join(f.cwd, "mine.md"), "mine")
			var want []string
			for _, file := range tc.want {
				if file == "mine.md" {
					want = append(want, filepath.Join(f.cwd, file))
				} else {
					want = append(want, filepath.Join(f.g, file))
				}
			}
			config := f.mustLoad(t)
			if !slices.Equal(config.PromptDocuments, want) {
				t.Fatalf("documents = %v, want %v", config.PromptDocuments, want)
			}
		})
	}
}

func TestAbsolutePromptDocumentsAreReadAsTheyAre(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	elsewhere := t.TempDir()
	absolute := filepath.Join(elsewhere, "rules.md")
	writeFileT(t, absolute, "absolute")
	writeFileT(t, filepath.Join(home, "home.md"), "home")
	f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: map[string]any{"prompt_documents": []string{
		absolute, "~/home.md", "{workspace}/ws.md", "{profile_own}/documents/own.md",
	}}})
	// Same names in every searched folder: an absolute path is never searched, so none is read.
	for _, dir := range []string{f.cwd, f.g, f.w} {
		writeFileT(t, filepath.Join(dir, "rules.md"), "shadow")
		writeFileT(t, filepath.Join(dir, "home.md"), "shadow")
	}
	writeFileT(t, filepath.Join(f.Workspace, "ws.md"), "workspace")
	own := filepath.Join(f.Root, "profile-own", "dev", "coder", "documents", "own.md")
	writeFileT(t, own, "own")

	wantDocuments(t, f.mustLoad(t), []string{absolute, filepath.Join(home, "home.md"), filepath.Join(f.Workspace, "ws.md"), own},
		"absolute\n\nhome\n\nworkspace\n\nown")
}

func TestRelativePromptDocumentsAreSearchedFromTheWorkingDirectoryThenTheDefaultFolders(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: map[string]any{"prompt_documents": []string{"guide.md"}}})
	cwdFile, wFile, gFile := filepath.Join(f.cwd, "guide.md"), filepath.Join(f.w, "guide.md"), filepath.Join(f.g, "guide.md")
	writeFileT(t, cwdFile, "cwd")
	writeFileT(t, wFile, "workspace")
	writeFileT(t, gFile, "global")
	wantDocuments(t, f.mustLoad(t), []string{cwdFile}, "cwd")
	if err := os.Remove(cwdFile); err != nil {
		t.Fatal(err)
	}
	wantDocuments(t, f.mustLoad(t), []string{wFile}, "workspace")
	if err := os.Remove(wFile); err != nil {
		t.Fatal(err)
	}
	config := f.mustLoad(t)
	wantDocuments(t, config, []string{gFile}, "global")
	// The folders searched before the one that had it are stamped as absent.
	if !slices.Equal(config.PromptDocumentMissed, []string{cwdFile, wFile}) {
		t.Fatalf("missed = %v", config.PromptDocumentMissed)
	}
	if err := os.Remove(gFile); err != nil {
		t.Fatal(err)
	}
	_, err := f.load(t)
	if err == nil || !strings.Contains(err.Error(), "prompt_documents[0] could not be read: "+cwdFile) ||
		!strings.Contains(err.Error(), wFile) || !strings.Contains(err.Error(), gFile) {
		t.Fatalf("err = %v, want the working directory path and the other searched ones", err)
	}
}

func TestADefaultFolderIsNeverLeftWithDotDot(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: map[string]any{"prompt_documents": []string{"../outside.md"}}})
	// G/outside.md is above G/system_instructions: not reachable from the folder.
	writeFileT(t, filepath.Join(f.GlobalDir, "outside.md"), "outside")
	writeFileT(t, filepath.Join(f.Workspace, ".jad", "outside.md"), "outside")
	if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("err = %v, want not found", err)
	}
	// From the working directory .. is allowed, as before.
	writeFileT(t, filepath.Join(filepath.Dir(f.cwd), "outside.md"), "above cwd")
	wantDocuments(t, f.mustLoad(t), []string{filepath.Join(filepath.Dir(f.cwd), "outside.md")}, "above cwd")
}

func TestAnExistingNonFilePromptDocumentEndsTheSearch(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: map[string]any{"prompt_documents": []string{"guide.md"}}})
	if err := os.MkdirAll(filepath.Join(f.cwd, "guide.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(f.g, "guide.md"), "global")
	if _, err := f.load(t); err == nil || !strings.Contains(err.Error(), "prompt_documents[0] could not be read") || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("err = %v, want the folder reported, not skipped", err)
	}
}

func TestAnExplicitPromptDocumentListedTwiceIsReadOnce(t *testing.T) {
	f := newPromptDocFixture(t, layouttest.Spec{})
	writeFileT(t, filepath.Join(f.cwd, "a.md"), "A")
	writeFileT(t, filepath.Join(f.cwd, "b.md"), "B")
	if err := os.Symlink(filepath.Join(f.cwd, "a.md"), filepath.Join(f.cwd, "link.md")); err != nil {
		t.Fatal(err)
	}
	f2 := newPromptDocFixture(t, layouttest.Spec{CWD: f.cwd, ProfileExtra: map[string]any{"prompt_documents": []string{"a.md", "b.md", "link.md", "b.md"}}})
	// a.md and link.md are one file, b.md twice: the later path takes the earlier place.
	wantDocuments(t, f2.mustLoad(t), []string{filepath.Join(f.cwd, "link.md"), filepath.Join(f.cwd, "b.md")}, "A\n\nB")
}

func TestPromptDocumentFoldersAreOnceWhenTheWorkspaceFolderIsTheGlobalOne(t *testing.T) {
	for name, tc := range map[string]struct {
		root                    Root
		global, workspace, want string
	}{
		"none":             {Root{}, "", "", ""},
		"global only":      {Root{GlobalJadRoot: "/g"}, "/g/system_instructions", "", ""},
		"layout global":    {Root{GlobalJadRoot: "/old", Layout: &Layout{GlobalDir: "/g/", Workspace: "/w/"}}, "/g/system_instructions", "/w/.jad/system_instructions", ""},
		"workspace is G":   {Root{Layout: &Layout{GlobalDir: "/w/.jad", Workspace: "/w"}}, "/w/.jad/system_instructions", "", ""},
		"layout, no G set": {Root{GlobalJadRoot: "/g", Layout: &Layout{Workspace: "/w"}}, "/g/system_instructions", "/w/.jad/system_instructions", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dirs := defaultPromptDocumentDirs(tc.root)
			if dirs.global != tc.global || dirs.workspace != tc.workspace {
				t.Fatalf("dirs = %+v, want global %q workspace %q", dirs, tc.global, tc.workspace)
			}
		})
	}
}

func TestSettingsStampSeesTheDefaultPromptDocumentFolders(t *testing.T) {
	setup := func(t *testing.T) (promptDocFixture, SettingsStamp) {
		f := newPromptDocFixture(t, layouttest.Spec{})
		writeFileT(t, filepath.Join(f.g, "a.md"), "A")
		backdateTree(t, f.Root, f.GlobalDir, f.cwd)
		config, stamp := stampedLoad(t, f.Fixture)
		wantDocuments(t, config, []string{filepath.Join(f.g, "a.md")}, "A")
		return f, stamp
	}
	t.Run("a created workspace folder", func(t *testing.T) {
		f, stamp := setup(t)
		writeFileT(t, filepath.Join(f.w, "c.md"), "C")
		if stamp.Current() {
			t.Error("stamp is current after the missing workspace folder was created")
		}
	})
	t.Run("a file added to a folder", func(t *testing.T) {
		f, stamp := setup(t)
		writeFileT(t, filepath.Join(f.g, "b.md"), "B")
		if stamp.Current() {
			t.Error("stamp is current after a default document was added")
		}
	})
	t.Run("a file removed from a folder", func(t *testing.T) {
		f, stamp := setup(t)
		if err := os.Remove(filepath.Join(f.g, "a.md")); err != nil {
			t.Fatal(err)
		}
		if stamp.Current() {
			t.Error("stamp is current after a default document was removed")
		}
	})
	t.Run("a default document edited", func(t *testing.T) {
		f, stamp := setup(t)
		writeFileT(t, filepath.Join(f.g, "a.md"), "A, longer")
		if stamp.Current() {
			t.Error("stamp is current after a default document was edited")
		}
	})
	t.Run("a working directory file with the same name", func(t *testing.T) {
		f, stamp := setup(t)
		writeFileT(t, filepath.Join(f.cwd, "a.md"), "shadow")
		if stamp.Current() {
			t.Error("stamp is current after a file that takes the place of a default document was created")
		}
	})
	t.Run("an unrelated working directory file", func(t *testing.T) {
		f, stamp := setup(t)
		writeFileT(t, filepath.Join(f.cwd, "README.md"), "readme")
		if !stamp.Current() {
			t.Error("stamp is not current after a file no default document names was created")
		}
	})
	t.Run("a relative entry's higher folders", func(t *testing.T) {
		f := newPromptDocFixture(t, layouttest.Spec{ProfileExtra: map[string]any{"prompt_documents": []string{"guide.md"}}})
		writeFileT(t, filepath.Join(f.g, "guide.md"), "global")
		backdateTree(t, f.Root, f.GlobalDir, f.cwd)
		_, stamp := stampedLoad(t, f.Fixture)
		writeFileT(t, filepath.Join(f.w, "guide.md"), "workspace")
		if stamp.Current() {
			t.Error("stamp is current after a workspace file took the place of the global document")
		}
	})
}

// A link in a default folder to another profile's private document is refused for a profile
// that reads it, by the default list or by a relative entry, selected or not.
func TestPrivateDocumentGuardCoversTheDefaultFolders(t *testing.T) {
	f := newWSFixture(t)
	w := f.workspace(t, "proj", `{}`)
	secret := filepath.Join(w, ".jad", "profile-own", "dev", "coder", "documents", "secret.md")
	wsPut(t, secret, "secret")
	defaults := filepath.Join(f.global, "system_instructions")
	wsPut(t, filepath.Join(defaults, "plain.md"), "plain")
	if err := os.Symlink(secret, filepath.Join(defaults, "linked.md")); err != nil {
		t.Fatal(err)
	}
	profiles := filepath.Join(w, ".jad", "profiles", "dev")
	wsPut(t, filepath.Join(profiles, "defaults.json"), `{"models":["openai/default"]}`)
	wsPut(t, filepath.Join(profiles, "relative.json"), `{"models":["openai/default"],"prompt_documents":["linked.md"]}`)
	wsPut(t, filepath.Join(profiles, "optout.json"), `{"models":["openai/default"],"prompt_documents":[]}`)
	config := wsMustLoad(t, f, w)

	for _, name := range []string{"dev/defaults", "dev/relative"} {
		if _, err := wsSession(t, config, "proj:s1", name); err == nil || !strings.Contains(err.Error(), "another profile's private folder") {
			t.Fatalf("%s selected = %v", name, err)
		}
	}
	// The profile whose folder it is, and the one that reads nothing, may use the link.
	for _, name := range []string{"dev/coder", "dev/optout"} {
		session, err := wsSession(t, config, "proj:s1", name)
		if err != nil {
			t.Fatalf("%s selected = %v", name, err)
		}
		if name == "dev/coder" {
			if len(session.PromptDocuments) != 2 || session.PromptDocuments[1] != filepath.Join(defaults, "plain.md") {
				t.Fatalf("own documents = %v", session.PromptDocuments)
			}
		} else if len(session.PromptDocuments) != 0 {
			t.Fatalf("opted out = %v", session.PromptDocuments)
		}
		for _, left := range []string{"dev/defaults", "dev/relative"} {
			if slices.Contains(session.Profiles, left) {
				t.Fatalf("%s is offered to %s: %v", left, name, session.Profiles)
			}
		}
		if !slices.Contains(session.Profiles, "dev/optout") {
			t.Fatalf("dev/optout is not offered: %v", session.Profiles)
		}
	}
}
