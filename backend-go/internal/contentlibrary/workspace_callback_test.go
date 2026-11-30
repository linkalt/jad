package contentlibrary

import (
	"context"
	"errors"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
)

// A server that adds workspaces while it runs gives the library a callback; the library asks
// it on every request, so a workspace added after New is found, and Workspaces is not read.
func TestWorkspaceLibrariesCallbackSeesAWorkspaceAddedAfterNew(t *testing.T) {
	var mu sync.Mutex
	served := map[string]*sessionfs.Libraries{"start": {GlobalDir: t.TempDir()}}
	var asked []string
	library := New(Options{
		Workspaces:     map[string]*sessionfs.Libraries{"stale": {}},
		StartWorkspace: "stale",
		WorkspaceLibraries: func(workspace string) (*sessionfs.Libraries, error) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, workspace)
			if workspace == "" {
				workspace = "start"
			}
			if libraries := served[workspace]; libraries != nil {
				return libraries, nil
			}
			return nil, ErrUnknownWorkspace
		},
	})
	ctx := context.Background()
	if _, err := library.List(ctx, "added"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("List(added) before it is served = %v, want ErrUnknownWorkspace", err)
	}
	if _, err := library.List(ctx, "stale"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("List(stale) = %v: the static Workspaces must not be read when the callback is set", err)
	}
	mu.Lock()
	served["added"] = &sessionfs.Libraries{GlobalDir: t.TempDir()}
	mu.Unlock()
	for _, workspace := range []string{"added", ""} {
		got, err := library.options.workspaceLibraries(workspace)
		if err != nil {
			t.Fatalf("workspaceLibraries(%q) = %v", workspace, err)
		}
		want := served["added"]
		if workspace == "" {
			want = served["start"]
		}
		if got != want {
			t.Fatalf("workspaceLibraries(%q) = %p, want %p", workspace, got, want)
		}
	}
	if _, _, err := library.Read(ctx, Skill, assetID(Skill, "/nowhere/x.md"), "gone"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("Read in an unserved workspace = %v, want ErrUnknownWorkspace", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 5 || asked[3] != "" {
		t.Fatalf("callback asked %q, want every request to ask it with the workspace as named", asked)
	}
}

// Without the callback the libraries are the static ones, as before.
func TestWorkspaceLibrariesWithoutCallbackUseTheStaticWorkspaces(t *testing.T) {
	libraries := &sessionfs.Libraries{GlobalDir: t.TempDir()}
	options := Options{Workspaces: map[string]*sessionfs.Libraries{"w": libraries}, StartWorkspace: "w"}
	for _, workspace := range []string{"", "w"} {
		if got, err := options.workspaceLibraries(workspace); err != nil || got != libraries {
			t.Fatalf("workspaceLibraries(%q) = %p, %v", workspace, got, err)
		}
	}
	if _, err := options.workspaceLibraries("other"); !errors.Is(err, ErrUnknownWorkspace) {
		t.Fatalf("workspaceLibraries(other) = %v", err)
	}
}
