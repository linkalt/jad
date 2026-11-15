package contentlibrary

import (
	"reflect"
	"testing"
)

// unsupportedKindSamples are values that must never be accepted as a root-library kind.
var unsupportedKindSamples = []Kind{"", "Prompt", "PROMPT", "prompts", " prompt", "prompt ", "mcp", "resource", "agent"}

func TestKindsAreTheFourRootLibraryKindsInOrderWithoutDuplicates(t *testing.T) {
	want := []Kind{"prompt", "template", "skill", "command"}
	got := make([]Kind, 0, len(kinds))
	seen := map[Kind]bool{}
	for _, descriptor := range kinds {
		if seen[descriptor.kind] {
			t.Fatalf("kind %q appears twice in kinds", descriptor.kind)
		}
		seen[descriptor.kind] = true
		if descriptor.directories == nil {
			t.Fatalf("kind %q has no directories callback", descriptor.kind)
		}
		got = append(got, descriptor.kind)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds order = %v, want %v", got, want)
	}
}

func TestSupportsKindAgreesWithDescriptorFor(t *testing.T) {
	for _, descriptor := range kinds {
		found, ok := descriptorFor(descriptor.kind)
		if !ok || found.kind != descriptor.kind {
			t.Fatalf("descriptorFor(%q) = (%q, %v), want its own entry", descriptor.kind, found.kind, ok)
		}
		if !SupportsKind(descriptor.kind) {
			t.Fatalf("SupportsKind(%q) = false, want true", descriptor.kind)
		}
	}
	for _, kind := range unsupportedKindSamples {
		if _, ok := descriptorFor(kind); ok {
			t.Fatalf("descriptorFor(%q) found an entry, want none", kind)
		}
		if SupportsKind(kind) {
			t.Fatalf("SupportsKind(%q) = true, want false", kind)
		}
	}
}

// stringSliceFields returns the indexes of the []string folder fields of libraryDirectories.
func stringSliceFields(t *testing.T) []int {
	t.Helper()
	structType := reflect.TypeOf(libraryDirectories{})
	var indexes []int
	for i := 0; i < structType.NumField(); i++ {
		if structType.Field(i).Type == reflect.TypeOf([]string(nil)) {
			indexes = append(indexes, i)
		}
	}
	return indexes
}

func TestKindsCoverEveryFolderFieldOfLibraryDirectories(t *testing.T) {
	fields := stringSliceFields(t)
	if len(fields) == 0 {
		t.Fatal("libraryDirectories has no []string folder fields; the reflection count is broken")
	}
	if len(kinds) != len(fields) {
		t.Fatalf("kinds has %d entries but libraryDirectories has %d []string folder fields; every folder field needs exactly one kind entry", len(kinds), len(fields))
	}
}

func TestEachKindReturnsItsOwnFolderFieldByIdentity(t *testing.T) {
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
		{"prompt", directories.prompts},
		{"template", directories.templates},
		{"skill", directories.skills},
		{"command", directories.commands},
	} {
		descriptor, ok := descriptorFor(test.kind)
		if !ok {
			t.Fatalf("descriptorFor(%q) found no entry", test.kind)
		}
		got := descriptor.directories(directories)
		if len(got) != len(test.want) || &got[0] != &test.want[0] {
			t.Fatalf("kind %q returned %v, want the %v field itself", test.kind, got, test.want)
		}
	}
}
