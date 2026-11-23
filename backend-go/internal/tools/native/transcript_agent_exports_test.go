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
	cursor := encodeTranscriptCursor(transcriptCursor{Selector: "subagent:sub_aaaaaaaa", Source: "messages", Offset: 4, End: 9})
	if selector, source, ok := TranscriptCursorTarget(cursor); !ok || selector != "subagent:sub_aaaaaaaa" || source != "messages" {
		t.Fatalf("transcript cursor: %q %q %v", selector, source, ok)
	}
	listing := encodeTranscriptsCursor(transcriptsCursor{Level: "local:main/demo/cat/name", Key: "k"})
	if path, ok := TranscriptsCursorPath(listing); !ok || path != "local:main/demo/cat/name" {
		t.Fatalf("transcripts cursor: %q %v", path, ok)
	}
	for _, bad := range []string{"", "remote:other/abc", "not a cursor!"} {
		if _, _, ok := TranscriptCursorTarget(bad); ok {
			t.Errorf("transcript cursor %q decoded", bad)
		}
		if _, ok := TranscriptsCursorPath(bad); ok {
			t.Errorf("transcripts cursor %q decoded", bad)
		}
	}
}
