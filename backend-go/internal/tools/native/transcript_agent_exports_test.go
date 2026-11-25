package native

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

func storageSnapshot(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		data := []byte(nil)
		if info.Mode().IsRegular() {
			data, _ = os.ReadFile(path)
		}
		lines = append(lines, path+" "+info.Mode().String()+" "+info.ModTime().String()+" "+string(data))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// A manifest manager is the runs the manifests say, as they say them: it writes nothing, and a
// run a dead server left going is not marked lost, trimmed or deleted.
func TestManifestSubagentManagerOnlyReads(t *testing.T) {
	root := t.TempDir()
	started := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	dir := filepath.Join(root, "call_1-0a1b2c3d")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := newSubagentStore(root, nil)
	for _, manifest := range []subagentManifest{
		{Version: subagentManifestVersion, ID: "sub_aaaaaaaa", Owner: "s\x00p", Agent: "explorer", State: subagentRunRunning, StartedAt: started, Dir: dir},
		{Version: subagentManifestVersion, ID: "sub_bbbbbbbb", Owner: "s\x00p", Agent: "explorer", State: subagentRunDone, StartedAt: started, EndedAt: started.Add(time.Second)},
	} {
		if err := store.write(manifest); err != nil {
			t.Fatal(err)
		}
	}
	before := storageSnapshot(t, root)

	manager := NewManifestSubagentManager(root)
	gotDir, owner, found := manager.RunTranscript("sub_aaaaaaaa")
	if !found || gotDir != dir || owner != "s\x00p" {
		t.Fatalf("run a: %q %q %v", gotDir, owner, found)
	}
	if _, _, found := manager.RunTranscript("sub_bbbbbbbb"); !found {
		t.Fatal("run b is not held")
	}
	if _, _, found := manager.RunTranscript("sub_cccccccc"); found {
		t.Fatal("a run without a manifest is held")
	}
	for _, run := range manager.allRuns() {
		if run.id == "sub_aaaaaaaa" && run.view().state != subagentRunRunning {
			t.Fatalf("a run of the manifests was changed to %q", run.view().state)
		}
	}
	if after := storageSnapshot(t, root); after != before {
		t.Fatalf("the storage changed:\n%s\n%s", before, after)
	}
	if got := len(NewManifestSubagentManager("").allRuns()); got != 0 {
		t.Fatalf("an empty directory holds %d runs", got)
	}
	if got := len(NewManifestSubagentManager(filepath.Join(root, "absent")).allRuns()); got != 0 {
		t.Fatalf("a missing directory holds %d runs", got)
	}
}

func TestCursorHelpersReadTheCursorsTheToolsMake(t *testing.T) {
	cursor := encodeProfileTranscriptCursor(profileTranscriptCursor{Version: 1, Profile: "local:main/demo/dev/coder", Source: "backup", Mode: ptModeList, BeforeTurn: 4, BeforePart: 2})
	if profile, source, ok := ProfileTranscriptCursorTarget(cursor); !ok || profile != "local:main/demo/dev/coder" || source != "backup" {
		t.Fatalf("profile_transcript cursor: %q %q %v", profile, source, ok)
	}
	listing := encodeTranscriptsCursor(transcriptsCursor{Level: "local:main/demo/cat/name", Key: "k"})
	if path, ok := TranscriptsCursorPath(listing); !ok || path != "local:main/demo/cat/name" {
		t.Fatalf("transcripts cursor: %q %v", path, ok)
	}
	for _, bad := range []string{"", "remote:other/abc", "not a cursor!", listing} {
		if _, _, ok := ProfileTranscriptCursorTarget(bad); ok {
			t.Errorf("profile_transcript cursor %q decoded", bad)
		}
	}
	for _, bad := range []string{"", "remote:other/abc", "not a cursor!"} {
		if _, ok := TranscriptsCursorPath(bad); ok {
			t.Errorf("transcripts cursor %q decoded", bad)
		}
	}
}
