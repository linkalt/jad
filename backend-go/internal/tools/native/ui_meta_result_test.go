package native

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// renderIgnoresUIMeta fails when the text of res under either format changes once its UI-only
// metadata is dropped: those fields reach only __agent_meta.tool, never the model (D16).
func renderIgnoresUIMeta(t *testing.T, callID string, res tools.Result) {
	t.Helper()
	bare := res
	bare.Meta.Summary, bare.Meta.MS, bare.Meta.Agent, bare.Meta.Transcript = "", 0, "", ""
	bare.Meta.CallerTranscript, bare.Meta.Model, bare.Meta.Truncated, bare.Meta.Tags = "", "", false, nil
	bare.Meta.Ref, bare.Meta.RefTranscript, bare.Meta.Conversation = "", "", nil
	got, err := tools.Render(res)
	if err != nil {
		t.Fatal(err)
	}
	want, err := tools.Render(bare)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("Render(v2) reads UI-only meta:\ngot:  %q\nwant: %q", got, want)
	}
}

func TestSubagentRenderRunUIMeta(t *testing.T) {
	s := &subagentTool{}
	base := subagentRunView{
		id: "sub_1", agent: "coder", dir: "/runs/sub_1", tags: []string{"alpha", "beta"},
		elapsed: 1500 * time.Millisecond, timeoutMS: 5000,
	}
	const transcript = "/runs/sub_1/messages.jsonl"
	cases := []struct {
		name          string
		state, text   string
		reason        string // of a timed out run only: the others get "boom"
		cut           bool
		wantMS        int64
		wantTruncated bool
		wantSummary   string
	}{
		{name: "running", state: subagentRunRunning, wantMS: 1500, wantSummary: "Agent coder is still running"},
		{name: "queued", state: subagentRunQueued, wantMS: 1500, wantSummary: "Agent coder is still queued"},
		{name: "stopped cut text", state: subagentRunStopped, text: "partial", cut: true, wantTruncated: true, wantSummary: "Agent coder was stopped"},
		{name: "stopped cut without text", state: subagentRunStopped, cut: true, wantSummary: "Agent coder was stopped"},
		{name: "timed out cut text", state: subagentRunTimedOut, text: "partial", cut: true, wantTruncated: true, wantSummary: "Agent coder did not finish"},
		{name: "timed out before it started", state: subagentRunTimedOut, reason: "it did not start: no slot became free", wantSummary: "Agent coder timed out (run sub_1): it did not start: no slot became free"},
		{name: "lost uncut text", state: subagentRunLost, text: "partial", wantSummary: "Agent coder was lost"},
		{name: "failed", state: subagentRunFailed, cut: true, wantSummary: "Agent coder failed"},
		{name: "done empty", state: subagentRunDone, cut: true, wantSummary: "Agent coder finished without an answer"},
		{name: "done cut", state: subagentRunDone, text: "answer", cut: true, wantTruncated: true, wantSummary: "Agent coder finished"},
		{name: "done whole", state: subagentRunDone, text: "answer", wantSummary: "Agent coder finished"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			view := base
			view.tags = append([]string(nil), base.tags...)
			view.state, view.cut, view.reason = tc.state, tc.cut, "boom"
			if tc.state == subagentRunTimedOut {
				// A run that timed out while running has no reason; one that never started has.
				view.reason = tc.reason
			}
			view.result = SubagentResult{Text: tc.text}
			res := s.renderRun("c1", view, "")
			meta := res.Meta
			if meta.Agent != "coder" || meta.Transcript != transcript || !reflect.DeepEqual(meta.Tags, []string{"alpha", "beta"}) {
				t.Fatalf("meta agent/transcript/tags = %+v", meta)
			}
			if meta.MS != tc.wantMS || meta.Truncated != tc.wantTruncated {
				t.Fatalf("meta ms/truncated = %d/%v, want %d/%v", meta.MS, meta.Truncated, tc.wantMS, tc.wantTruncated)
			}
			if !strings.HasPrefix(meta.Summary, tc.wantSummary) {
				t.Fatalf("meta summary = %q, want prefix %q", meta.Summary, tc.wantSummary)
			}
			// The tags are the result's own copy.
			view.tags[0] = "changed"
			if meta.Tags[0] != "alpha" {
				t.Fatalf("meta tags share the run's slice: %v", meta.Tags)
			}
			renderIgnoresUIMeta(t, "c1", res)
		})
	}

	t.Run("no transcript or tags before the child has them", func(t *testing.T) {
		res := s.renderRun("c1", subagentRunView{id: "sub_2", agent: "coder", state: subagentRunRunning}, "")
		if res.Meta.Transcript != "" || res.Meta.Tags != nil || res.Meta.Agent != "coder" {
			t.Fatalf("meta = %+v", res.Meta)
		}
	})
}

func TestSubagentRenderRemoteOutcomeUIMeta(t *testing.T) {
	target := remote.Target{Remote: "peer", Session: "main", Profile: "review/reviewer", Agent: "explore"}
	s := &subagentTool{
		settings: sessionfs.NativeSubagentSettings{ResultMaxBytes: 32},
		remotes:  remoteAgentSettings{timeout: 5000 * time.Millisecond},
	}
	long := strings.Repeat("x", 60)
	cases := []struct {
		name          string
		outcome       ProfileMessageOutcome
		tags          []string
		wantTruncated bool
		wantSummary   string
	}{
		{name: "done cut", outcome: ProfileMessageOutcome{Text: long}, tags: []string{"prod"}, wantTruncated: true, wantSummary: "Agent " + target.String() + " finished"},
		{name: "done whole", outcome: ProfileMessageOutcome{Text: "ok"}, wantSummary: "Agent " + target.String() + " finished"},
		{name: "done cut by remote", outcome: ProfileMessageOutcome{Text: "ok", Cut: true}, wantTruncated: true, wantSummary: "Agent " + target.String() + " finished"},
		{name: "stopped cut", outcome: ProfileMessageOutcome{Text: long, Err: ErrProfileStopped}, tags: []string{"prod"}, wantTruncated: true, wantSummary: "Agent " + target.String() + " was stopped"},
		{name: "timeout cut partial", outcome: ProfileMessageOutcome{Text: long, Err: ErrProfileTimeout}, wantTruncated: true, wantSummary: "Agent " + target.String() + " did not finish"},
		{name: "failed cut text not shown", outcome: ProfileMessageOutcome{Text: long, Err: errors.New("x")}, wantSummary: "Agent " + target.String() + " failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := s.renderRemoteOutcome("c1", target, "peer/rr_0123456789abcdef", tc.tags, tc.outcome)
			meta := res.Meta
			if meta.Agent != target.String() || meta.Transcript != "" || !reflect.DeepEqual(meta.Tags, tc.tags) {
				t.Fatalf("meta = %+v", meta)
			}
			if meta.Truncated != tc.wantTruncated {
				t.Fatalf("meta truncated = %v, want %v", meta.Truncated, tc.wantTruncated)
			}
			if !strings.HasPrefix(meta.Summary, tc.wantSummary) {
				t.Fatalf("meta summary = %q, want prefix %q", meta.Summary, tc.wantSummary)
			}
			renderIgnoresUIMeta(t, "c1", res)
		})
	}
	// A run that failed to start has no outcome: its failure names the agent all the same.
	res := s.renderRemoteFailure("c1", target, &RemoteFailedError{Code: "remote_unavailable", Message: "down"})
	if res.Meta.Agent != target.String() || res.Meta.Summary != "down" {
		t.Fatalf("start failure meta = %+v", res.Meta)
	}
}

func TestProfileMessageRenderOutcomeUIMeta(t *testing.T) {
	p := &profileMessageTool{settings: sessionfs.NativeProfileMessageSettings{ResultMaxBytes: 4}}
	information := []tools.Information{
		{Key: "note", Value: "n"},
		{Key: "transcript", Value: "review/reviewer/messages.jsonl"},
		{Key: "model", Value: "m-1"},
	}
	cases := []struct {
		name          string
		outcome       ProfileMessageOutcome
		wantTruncated bool
		wantSummary   string
	}{
		{name: "answered cut", outcome: ProfileMessageOutcome{Text: "longer answer"}, wantTruncated: true, wantSummary: "Profile review/reviewer answered"},
		{name: "answered cut by run", outcome: ProfileMessageOutcome{Text: "ok", Cut: true}, wantTruncated: true, wantSummary: "Profile review/reviewer answered"},
		{name: "answered whole", outcome: ProfileMessageOutcome{Text: "ok"}, wantSummary: "Profile review/reviewer answered"},
		{name: "failed", outcome: ProfileMessageOutcome{Err: errors.New("x")}, wantSummary: "Profile review/reviewer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := p.renderOutcome("c1", "review/reviewer", tc.outcome, information)
			if err != nil {
				t.Fatal(err)
			}
			meta := res.Meta
			if meta.Transcript != "review/reviewer/messages.jsonl" || meta.Model != "m-1" || meta.CallerTranscript != "" {
				t.Fatalf("meta = %+v", meta)
			}
			if meta.Truncated != tc.wantTruncated {
				t.Fatalf("meta truncated = %v, want %v", meta.Truncated, tc.wantTruncated)
			}
			if !strings.HasPrefix(meta.Summary, tc.wantSummary) {
				t.Fatalf("meta summary = %q, want prefix %q", meta.Summary, tc.wantSummary)
			}
			renderIgnoresUIMeta(t, "c1", res)
		})
	}
	if meta := withProfileMessageMeta(tools.ToolMeta{}, []tools.Information{{Key: "caller_transcript", Value: "me/messages.jsonl"}}); meta.CallerTranscript != "me/messages.jsonl" {
		t.Fatalf("caller transcript = %+v", meta)
	}
}
