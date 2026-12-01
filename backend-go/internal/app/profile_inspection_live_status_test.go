package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
)

// manifestState is the state a run's manifest on disk holds.
func manifestState(t *testing.T, storage, id string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(storage, ".runs", id+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest.State
}

// TestProfileInfoSubagentStatusLiveBeatsDisk (T-095 TEST-06): the status of a sub-agent run is the
// live manager's while it holds the run, and the manifest's only where no manager holds it. A run
// started through the sub-agent tool is held at the child's model request; its manifest on disk
// is then changed to another state and neither InspectSubagent nor profile_info follows it, not
// while the run is running and not once it is done and retained
// (TestProfileInfoSubagentStatusFallsBackToDisk is the case with no manager).
func TestProfileInfoSubagentStatusLiveBeatsDisk(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "__profile_tools": true})
	f.provider.childGate = make(chan struct{}, 8)
	f.provider.childAtGate = make(chan struct{}, 8)
	t.Cleanup(func() { close(f.provider.childGate) })
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service

	started := profileCall(t, service, "dev/coder", "subagent", map[string]any{"agent": "explore", "task": "find the answer", "wait_ms": 0}, nil)
	id := subagentRunID.FindString(started)
	if v2ResultError(started) != "" || id == "" {
		t.Fatalf("start:\n%s", started)
	}
	select {
	case <-f.provider.childAtGate:
	case <-time.After(10 * time.Second):
		t.Fatal("the child never reached the provider")
	}
	resolved, err := service.resolver.Resolve(context.Background(), "local:demo", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	storage := resolved.Runner.(boundRunner).config.NativeSubagent.StorageDir
	if service.resolver.existingSubagentManager(storage) == nil {
		t.Fatal("dev/coder has no live manager")
	}
	inspect := func(service *Service) native.SubagentInspection {
		t.Helper()
		_, execution := profileRun(t, service, "dev/coder")
		got, err := profileMessenger{resolver: service.resolver}.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: execution, Subagent: id, TranscriptDenied: (&inspectionGuard{}).denied})
		if err != nil || got.ID != id {
			t.Fatalf("inspect: %+v, %v", got, err)
		}
		return got
	}
	info := func(service *Service) string {
		t.Helper()
		return profileCall(t, service, "dev/coder", "profile_info", map[string]any{"subagent": id}, nil)
	}
	wantStatus := func(form string, service *Service, want string) {
		t.Helper()
		if got := inspect(service).Status; got != want {
			t.Errorf("%s: InspectSubagent status %q, want %q", form, got, want)
		}
		if out := info(service); !strings.Contains(out, `status: "`+want+`"`) {
			t.Errorf("%s: profile_info has no status %q:\n%s", form, want, out)
		}
	}

	// Running: the manager holds it and the manifest the start wrote says so too; then the
	// manifest alone is changed.
	if got := manifestState(t, storage, id); got != "running" {
		t.Fatalf("the manifest before the change: %q", got)
	}
	wantStatus("running, disk agrees", service, "running")
	setRunState(t, storage, id, "failed")
	if got := manifestState(t, storage, id); got != "failed" {
		t.Fatalf("the manifest was not changed: %q", got)
	}
	wantStatus("live running over disk failed", service, "running")

	// Done: the run ends and the manager keeps it; its terminal manifest is overwritten again.
	// The child reads a skill, then answers: two requests, each let through once.
	f.provider.childGate <- struct{}{}
	f.provider.childGate <- struct{}{}
	collected := profileCall(t, service, "dev/coder", "async", map[string]any{"action": "wait", "wait_ms": 10000}, nil)
	if !strings.Contains(collected, id) || !strings.Contains(collected, "the answer is 42") {
		t.Fatalf("the run did not finish:\n%s", collected)
	}
	if got := manifestState(t, storage, id); got != "done" {
		t.Fatalf("the manifest after the run: %q", got)
	}
	wantStatus("live done, disk agrees", service, "done")
	setRunState(t, storage, id, "stopped")
	wantStatus("live retained done over disk stopped", service, "done")
}

// TestProfileInfoSubagentStatusFallsBackToDisk: a run of a profile that no manager holds in this
// service (the run of an earlier process, or one nothing has started here) has the status of its
// manifest. The run is made on dev/other by dev/coder, its manifest changed on disk, and asked
// for as dev/coder through a fresh service over the same folders, which has no manager for
// dev/other. The first service still holds the run and answers with its own state.
func TestProfileInfoSubagentStatusFallsBackToDisk(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Alpha explores.", "instructions": "ALPHA-INSTRUCTIONS", "__profile_tools": true})
	addOtherProfile(t, f, otherProfile{})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	started := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "review it"}, nil)
	id := subagentRunID.FindString(started)
	if v2ResultError(started) != "" || id == "" || !strings.Contains(started, "the answer is 42") {
		t.Fatalf("start:\n%s", started)
	}
	resolved, err := service.resolver.Resolve(context.Background(), "local:demo", "dev/other", "")
	if err != nil {
		t.Fatal(err)
	}
	storage := resolved.Runner.(boundRunner).config.NativeSubagent.StorageDir
	if got := manifestState(t, storage, id); got != "done" {
		t.Fatalf("the manifest after the run: %q", got)
	}
	setRunState(t, storage, id, "stopped")
	// The call is that of dev/coder in the first service; a fresh service builds dev/coder's
	// catalog only to answer for it, and that catalog builds dev/other's manager too, so the
	// fresh service is asked through the messenger and the profile_info tool alone.
	_, execution := profileRun(t, service, "dev/coder")
	inspect := func(service *Service) native.SubagentInspection {
		t.Helper()
		got, err := profileMessenger{resolver: service.resolver}.InspectSubagent(context.Background(), native.SubagentInspectionRequest{Execution: execution, Profile: "dev/other", Subagent: id, TranscriptDenied: (&inspectionGuard{}).denied})
		if err != nil || got.ID != id {
			t.Fatalf("inspect: %+v, %v", got, err)
		}
		return got
	}
	info := func(service *Service) string {
		t.Helper()
		m := profileMessenger{resolver: service.resolver}
		tool, err := native.NewProfileInfoTool(sessionfs.ExtensionProfileInfoSettings{ResponseMaxBytes: 1 << 20}, m, m, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := tool.ExecuteResult(context.Background(), map[string]any{"profile": "dev/other", "subagent": id}, execution)
		if err != nil {
			t.Fatal(err)
		}
		out, err := tools.Render(res)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := inspect(service).Status; got != "done" {
		t.Errorf("live service: InspectSubagent status %q, want done", got)
	}
	if out := info(service); !strings.Contains(out, `status: "done"`) {
		t.Errorf("live service: profile_info has no status done:\n%s", out)
	}

	fresh, err := NewService(f.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fresh.Close)
	if fresh.resolver.existingSubagentManager(storage) != nil {
		t.Fatal("a fresh service already has a manager for dev/other")
	}
	// The messenger alone does not build a manager: what answers here is the manifest.
	if got := inspect(fresh).Status; got != "stopped" {
		t.Errorf("fresh service: InspectSubagent status %q, want stopped", got)
	}
	if fresh.resolver.existingSubagentManager(storage) != nil {
		t.Error("the fresh service built a manager for dev/other: the manifest was not what answered")
	}
	// The tool checks its caller first, which may build the managers of the caller's catalog;
	// the run it then finds was loaded from the same manifest.
	if out := info(fresh); !strings.Contains(out, `status: "stopped"`) {
		t.Errorf("fresh service: profile_info has no status stopped:\n%s", out)
	}
}
