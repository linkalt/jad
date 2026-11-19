package native

import (
	"context"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// cutOffLauncher reports its transcript directory, then waits to be cut off and
// returns the last text it wrote, as the real launcher does.
func cutOffLauncher(text, dir string) *fakeLauncher {
	return &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		if request.OnTranscript != nil {
			request.OnTranscript(dir)
		}
		<-ctx.Done()
		return SubagentResult{Text: text, Rounds: 3, Tokens: 700}, ctx.Err()
	}}
}

// shortBlockV2Catalog is a v2 catalog of one reader agent over a short-block async host, with the
// host: v2 text carries a run's state and text, and the host's entry carries its transcript.
func shortBlockV2Catalog(t *testing.T, settings sessionfs.NativeSubagentSettings, launcher SubagentLauncher) (*tools.Catalog, *AsyncHost) {
	t.Helper()
	host := newShortBlockAsyncHost(t)
	catalog, _ := buildSubagentCatalogOn(t, host, settings, launcher, readOnlyTool("read"))
	return catalog.WithResultFormat(tools.ResultFormatV2), host
}

func TestSubagentTimeoutSignalCarriesThePartialTextAndTheTranscript(t *testing.T) {
	agent := agentNamed("slow")
	agent.TimeoutMS = 60
	catalog, host := shortBlockV2Catalog(t, subagentSettings(agent), cutOffLauncher("found two files so far", "/tmp/kids/call-1"))
	id := runIDOf(t, subagentCall(t, catalog, `{"task":"x","block_ms":5}`))

	output := asyncWait(t, catalog)
	if !strings.Contains(output, "== "+id+" timed_out") || !strings.Contains(output, "found two files so far") {
		t.Errorf("timeout signal lacks its state or partial text:\n%s", output)
	}
	// The transcript is the entry's, not the v2 text's.
	entry, err := host.Manager().Status(testSessionKey, id)
	if err != nil || entry.State != asyncmgr.StateTimedOut || entry.OK || entry.RefTranscript != "/tmp/kids/call-1/messages.jsonl" || entry.Summary != "found two files so far" {
		t.Errorf("a timed out run's entry = %+v, %v", entry, err)
	}
}

func TestSubagentStopSignalCarriesThePartialTextAndTheTranscript(t *testing.T) {
	catalog, host := shortBlockV2Catalog(t, subagentSettings(agentNamed("explore")), cutOffLauncher("half a list", "/tmp/kids/call-2"))
	id := runIDOf(t, subagentCall(t, catalog, `{"task":"x","block_ms":5}`))
	output := asyncCall(t, catalog, `{"action":"stop","id":"`+id+`"}`)
	if !strings.HasPrefix(output, `{"state":"stopped"`) {
		t.Errorf("stop result:\n%s", output)
	}
	entry, err := host.Manager().Status(testSessionKey, id)
	if err != nil || entry.State != asyncmgr.StateStopped || entry.RefTranscript != "/tmp/kids/call-2/messages.jsonl" || entry.Summary != "half a list" {
		t.Errorf("a stopped run's entry = %+v, %v", entry, err)
	}
}

func TestSubagentCutOffWithoutTextStillNamesTheTranscript(t *testing.T) {
	agent := agentNamed("slow")
	agent.TimeoutMS = 60
	catalog, host := shortBlockV2Catalog(t, subagentSettings(agent), cutOffLauncher("", "/tmp/kids/call-3"))
	id := runIDOf(t, subagentCall(t, catalog, `{"task":"x","block_ms":5}`))

	output := asyncWait(t, catalog)
	if !strings.Contains(output, "== "+id+" timed_out") {
		t.Errorf("no timed_out signal:\n%s", output)
	}
	entry, err := host.Manager().Status(testSessionKey, id)
	if err != nil || entry.RefTranscript != "/tmp/kids/call-3/messages.jsonl" {
		t.Errorf("no transcript path: %+v, %v", entry, err)
	}
	if entry.Summary != "" {
		t.Errorf("a run with no text must not carry a summary: %+v", entry)
	}
}

func TestSubagentPartialTextIsCutToTheSummaryLimit(t *testing.T) {
	agent := agentNamed("slow")
	agent.TimeoutMS = 60
	settings := subagentSettings(agent)
	settings.ResultMaxBytes = 10
	catalog, host := shortBlockV2Catalog(t, settings, cutOffLauncher(strings.Repeat("x", 100), "/tmp/kids/call-4"))
	id := runIDOf(t, subagentCall(t, catalog, `{"task":"x","block_ms":5}`))

	output := asyncWait(t, catalog)
	if !strings.Contains(output, "== "+id+" timed_out [cut]") || strings.Contains(output, strings.Repeat("x", 11)) {
		t.Errorf("partial text was not cut to 10 bytes:\n%s", output)
	}
	if entry, err := host.Manager().Status(testSessionKey, id); err != nil || !entry.Cut || len(entry.Summary) > 10 {
		t.Errorf("the entry does not carry the cut: %+v, %v", entry, err)
	}
}

func TestSubagentRunKnowsItsTranscriptBeforeTheLauncherReturns(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	launcher := &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript("/tmp/kids/early")
		select {
		case <-release:
		case <-ctx.Done():
		}
		return SubagentResult{}, ctx.Err()
	}}
	manager := NewSubagentManager()
	defer manager.Close()
	run, err := manager.start(subagentStart{
		launcher: launcher, owner: "o", request: SubagentRequest{Agent: agentNamed("explore"), Task: "x"},
		admission: runAdmission{limit: 1, maxQueued: 1}, keep: 5, resultMax: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; run.view().dir == ""; i++ {
		if i > 2000 {
			t.Fatal("the run never learned its transcript directory")
		}
		time.Sleep(time.Millisecond)
	}
	if got := run.view().dir; got != "/tmp/kids/early" {
		t.Fatalf("dir = %q", got)
	}
}
