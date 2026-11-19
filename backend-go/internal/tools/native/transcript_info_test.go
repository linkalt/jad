package native

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/tools"
)

// The same key, transcript, names the full path of the relevant messages.jsonl in the
// results of subagent, profile_message and transcript.

func wantTranscriptKey(t *testing.T, label, output, path string) {
	t.Helper()
	if !strings.Contains(output, "transcript: "+path+"\n") {
		t.Errorf("%s: want the line %q in:\n%s", label, "transcript: "+path, output)
	}
}

func transcriptReportingLauncher(dir string, run func(ctx context.Context) (SubagentResult, error)) *fakeLauncher {
	return &fakeLauncher{run: func(ctx context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(dir)
		return run(ctx)
	}}
}

// wantTranscriptMeta requires the transcript of the run in the call's meta and not in the model's text:
// the v2 text never names a host path.
func wantTranscriptMeta(t *testing.T, label, output, got, path string) {
	t.Helper()
	if got != path {
		t.Errorf("%s: meta transcript = %q, want %q (output %q)", label, got, path, output)
	}
	if strings.Contains(output, path) {
		t.Errorf("%s: the v2 text names the host path %q:\n%s", label, path, output)
	}
}

func TestSubagentResultNamesTheChildTranscriptInEveryOutcome(t *testing.T) {
	const want = "/kids/call-1/messages.jsonl"
	finished := transcriptReportingLauncher("/kids/call-1", func(context.Context) (SubagentResult, error) {
		return SubagentResult{Text: "the answer", Rounds: 1}, nil
	})
	catalog, _ := buildSubagentCatalogV2(t, subagentSettings(agentNamed("explore")), finished, readOnlyTool("read"))
	out, meta := subagentCallMeta(t, catalog, `{"task":"x","block_ms":5000}`)
	wantTranscriptMeta(t, "finished", out, meta.Transcript, want)

	empty := transcriptReportingLauncher("/kids/call-1", func(context.Context) (SubagentResult, error) { return SubagentResult{}, nil })
	catalog, _ = buildSubagentCatalogV2(t, subagentSettings(agentNamed("explore")), empty, readOnlyTool("read"))
	out, meta = subagentCallMeta(t, catalog, `{"task":"x","block_ms":5000}`)
	wantTranscriptMeta(t, "empty", out, meta.Transcript, want)

	failing := transcriptReportingLauncher("/kids/call-1", func(context.Context) (SubagentResult, error) {
		return SubagentResult{}, errors.New("provider exploded")
	})
	catalog, _ = buildSubagentCatalogV2(t, subagentSettings(agentNamed("explore")), failing, readOnlyTool("read"))
	out, meta = subagentCallMeta(t, catalog, `{"task":"x","block_ms":5000}`)
	wantTranscriptMeta(t, "failed", out, meta.Transcript, want)

	release := make(chan struct{})
	running := transcriptReportingLauncher("/kids/call-1", func(ctx context.Context) (SubagentResult, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return SubagentResult{Text: "late"}, nil
	})
	host := newShortBlockAsyncHost(t)
	catalog, _ = buildSubagentCatalogOn(t, host, subagentSettings(agentNamed("explore")), running, readOnlyTool("read"))
	catalog = catalog.WithResultFormat(tools.ResultFormatV2)
	out, meta = subagentCallMeta(t, catalog, `{"task":"x","block_ms":50}`)
	close(release)
	wantTranscriptMeta(t, "still running", out, meta.Transcript, want)
	id, _ := v2HeadOf(t, out)["run"].(string)
	waited, err := host.Manager().Wait(context.Background(), testSessionKey, []string{id}, 3*time.Second)
	if err != nil || len(waited.Signals) != 1 || waited.Signals[0].RefTranscript != want {
		t.Errorf("the async signal of the finished run must keep the transcript as its ref: %+v, %v", waited, err)
	}
}

func TestProfileMessageResultNamesOnlyTheTargetTranscript(t *testing.T) {
	const target = "/state/demo/review/reviewer/messages.jsonl"
	f := newProfileMessageHandleFixtureV2(t, nil, nil)
	execution := sessionCaller
	execution.CallID, execution.ResultFormat = "call", tools.ResultFormatV2
	out, meta := execToolTextMeta(t, f.message, context.Background(), map[string]any{"profile": "reviewer", "message": "check it", "block_ms": json.Number("0")}, execution)
	if strings.Contains(out, "/state/") || meta.CallerTranscript != "" {
		t.Errorf("a running handle names a host path or the caller's transcript: %q, %+v", out, meta)
	}
	f.messenger.run(t, 0).finish(ProfileMessageOutcome{Text: "the answer"})
	waited, err := f.host.Manager().Wait(context.Background(), "s1:main", []string{handleIDPattern.FindString(out)}, 5*time.Second)
	if err != nil || len(waited.Signals) != 1 || waited.Signals[0].RefTranscript != target {
		t.Errorf("the async signal must carry the target transcript as ref: %+v, %v", waited, err)
	}
	wait := f.asyncCall(t, sessionCaller, map[string]any{"action": "wait", "wait_ms": json.Number("0")})
	if strings.Contains(wait, "/state/") {
		t.Errorf("the async text names a host path:\n%s", wait)
	}
}
