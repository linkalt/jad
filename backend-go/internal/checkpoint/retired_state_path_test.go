package checkpoint

import (
	"context"
	"path/filepath"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// The state-context sidecar and its storage path were removed. An old sidecar left at the
// default place, staging/statecontext.jsonl, stays out of checkpoints because the staging
// directory is harness-owned. A file at a place an old setting once named for the sidecar is
// no longer harness-owned: a checkpoint covers it like any workspace file.
func TestARetiredStateSidecarPathIsExcludedOnlyThroughStaging(t *testing.T) {
	f := newFixture(t, nil)
	staging := filepath.Join(f.workspace, ".state", "staging")
	config := sessionfs.SessionConfig{
		WorkingDir:   f.workspace,
		StoragePaths: sessionfs.SessionStoragePaths{Messages: filepath.Join(f.workspace, ".state", "messages.jsonl"), Staging: staging},
	}
	f.service = NewService(Options{
		Settings: defaultSettings(), Workspace: f.workspace, StagingDir: f.staging,
		HarnessPaths: HarnessPaths(config), Durability: "process",
	})
	const orphan, former = ".state/staging/statecontext.jsonl", "notes/state.jsonl"
	if paths := HarnessPaths(config); !containsPath(paths, staging) || containsPath(paths, f.path(former)) {
		t.Fatalf("HarnessPaths = %v, want staging and not %s", paths, former)
	}

	f.seed(t)
	f.write(t, orphan, "old0\n")
	f.write(t, former, "f0\n")
	id := f.begin(t, "turn-1", 1)
	f.write(t, orphan, "old1\n")
	f.write(t, former, "f1\n")
	f.service.Finish(id)

	if _, err := f.service.Restore(context.Background(), id, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := f.read(t, orphan); got != "old1\n" {
		t.Fatalf("%s = %q, want it left out of the checkpoint", orphan, got)
	}
	if got := f.read(t, former); got != "f0\n" {
		t.Fatalf("%s = %q, want it restored like any workspace file", former, got)
	}
}
