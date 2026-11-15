package contentlibrary

import (
	"context"
	"testing"
)

// The expectations below were captured from the code before the kind table replaced validKind
// and the directoryList switch: each kind selects its own folder list, anything else selects none,
// and an unsupported kind is refused before the request context is looked at.

func TestDirectoryListSelectsTheFolderListOfEachKindByIdentity(t *testing.T) {
	directories := libraryDirectories{
		prompts:   []string{"p1", "p2"},
		templates: []string{"t1"},
		skills:    []string{"s1", "s2", "s3"},
		commands:  []string{"c1"},
	}
	for _, test := range []struct {
		kind Kind
		want []string
	}{
		{Prompt, directories.prompts},
		{Template, directories.templates},
		{Skill, directories.skills},
		{Command, directories.commands},
	} {
		got := directoryList(directories, test.kind)
		if len(got) != len(test.want) || &got[0] != &test.want[0] {
			t.Fatalf("directoryList(%q) = %v (not the %q field itself)", test.kind, got, test.kind)
		}
	}
}

func TestDirectoryListIsNilForAnUnknownKind(t *testing.T) {
	directories := libraryDirectories{
		prompts: []string{"p"}, templates: []string{"t"}, skills: []string{"s"}, commands: []string{"c"},
	}
	for _, kind := range []Kind{"", "Prompt", "prompts", "mcp", "resource"} {
		if got := directoryList(directories, kind); got != nil {
			t.Fatalf("directoryList(%q) = %v, want nil", kind, got)
		}
	}
}

func TestReadRefusesAnUnsupportedKindBeforeLookingAtTheContext(t *testing.T) {
	library := newTestLibrary(t.TempDir(), nil)
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var noContext context.Context
	for _, kind := range []Kind{"", "Prompt", "prompts", "mcp", "resource"} {
		asset, found, err := library.Read(noContext, kind, id, "w")
		if found || err != nil || asset.ID != "" {
			t.Fatalf("Read(nil ctx, %q) = %+v, %v, %v; want empty, false, nil", kind, asset, found, err)
		}
	}
}

func TestReadOfASupportedKindStillNeedsAContext(t *testing.T) {
	library := newTestLibrary(t.TempDir(), nil)
	id := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var noContext context.Context
	for _, kind := range []Kind{Prompt, Template, Skill, Command} {
		_, found, err := library.Read(noContext, kind, id, "w")
		if found || err == nil || err.Error() != "root library request context is required" {
			t.Fatalf("Read(nil ctx, %q) = %v, %v; want the context error", kind, found, err)
		}
	}
}
