package app

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/transcript"
)

// v2SubagentSession is the setting that makes a subagent fixture's session render its tool
// results as v2 (no status line, no INFORMATION section).
var v2SubagentSession = map[string]any{"tools": map[string]any{"result_format": "v2"}}

// persistedSubagentToolMeta is the __agent_meta.tool of the session's only subagent result,
// failing when the output still reads as v1.
func persistedSubagentToolMeta(t *testing.T, f subagentFixture) *transcript.ToolMeta {
	t.Helper()
	for _, line := range readLines(t, filepath.Join(f.stateDir, "messages.jsonl")) {
		var record struct {
			Type   string `json:"type"`
			Output string `json:"output"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Type != "function_call_output" {
			continue
		}
		if strings.Contains(record.Output, "--- INFORMATION ---") {
			t.Fatalf("the subagent result is not v2:\n%s", line)
		}
		meta := transcript.ReadMeta([]byte(line)).Tool
		if meta == nil {
			t.Fatalf("the subagent result has no __agent_meta.tool:\n%s", line)
		}
		return meta
	}
	t.Fatal("the session has no subagent result")
	return nil
}

// toolResultStatuses lists the status of every tool_result part in a served snapshot.
func toolResultStatuses(t *testing.T, body []byte) []string {
	t.Helper()
	var decoded struct {
		Messages []struct {
			Parts []map[string]any `json:"parts"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode snapshot: %v\n%s", err, body)
	}
	var statuses []string
	for _, message := range decoded.Messages {
		for _, part := range message.Parts {
			if part["type"] == "tool_result" {
				status, _ := part["status"].(string)
				statuses = append(statuses, status)
			}
		}
	}
	return statuses
}

// TestV2SubagentResultHasTheSameSummaryLiveAndOnReplay: with tools.result_format v2 the
// subagent result carries none of the v1 text the web UI used to read; its status and
// summary (agent, steps) come from __agent_meta.tool, live and after a reload alike, and
// the child's host transcript path never reaches the browser.
func TestV2SubagentResultHasTheSameSummaryLiveAndOnReplay(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "instructions": "You are the explorer.", "description": "Finds facts.", "__session": v2SubagentSession})
	live := f.run(t)
	if !strings.Contains(live, "event: completed") {
		t.Fatalf("run did not complete:\n%s", live)
	}
	meta := persistedSubagentToolMeta(t, f)
	if !meta.OK || meta.Agent != "explore" || meta.Transcript == "" {
		t.Fatalf("persisted tool meta = %+v, want an ok explore run with its transcript", meta)
	}
	if !strings.Contains(live, `"status":"success","subagent":{"agent":"explore","steps":2}`) {
		t.Fatalf("the live stream carries no successful subagent result with its summary:\n%s", live)
	}
	snapshot := f.sessionSnapshot(t)
	summaries, results := subagentSnapshotOf(t, snapshot)
	if results != 1 || len(summaries) != 1 || !reflect.DeepEqual(summaries[0], map[string]any{"agent": "explore", "steps": float64(2)}) {
		t.Fatalf("replayed tool results = %d, summaries = %v, want one {agent explore, steps 2}", results, summaries)
	}
	if statuses := toolResultStatuses(t, snapshot); !reflect.DeepEqual(statuses, []string{"success"}) {
		t.Fatalf("replayed tool result statuses = %v, want [success]", statuses)
	}
	for name, body := range map[string]string{"live": live, "snapshot": string(snapshot)} {
		if strings.Contains(body, meta.Transcript) || strings.Contains(body, filepath.ToSlash(meta.Transcript)) {
			t.Fatalf("the %s body names the child's host transcript path %s:\n%s", name, meta.Transcript, body)
		}
	}
}

// TestV2HandedOffChildHasASummaryLiveAndOnReplay: a v2 result that handed a child off is
// read as handed off from its meta state (running), so it has a zero-step summary marked
// as omitting the child's last text, live and on replay, now naming the agent too.
func TestV2HandedOffChildHasASummaryLiveAndOnReplay(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "__session": v2SubagentSession})
	f.provider.handoffOnly = true
	f.provider.childBlocks = true
	f.provider.childEntered = make(chan struct{}, 1)
	f.provider.childCancelled = make(chan struct{}, 1)
	f.provider.childRelease = make(chan struct{})
	t.Cleanup(func() { close(f.provider.childRelease) })

	live := f.run(t)
	meta := persistedSubagentToolMeta(t, f)
	if meta.State != "running" && meta.State != "queued" {
		t.Fatalf("persisted tool meta = %+v, want a handed-off run", meta)
	}
	if !strings.Contains(live, `"subagent":{"agent":"explore","steps":0,"omitsLastText":true}`) {
		t.Fatalf("the live tool result of a handed-off v2 child has no zero-step summary:\n%s", live)
	}
	summaries, results := subagentSnapshotOf(t, f.sessionSnapshot(t))
	if results != 1 || len(summaries) != 1 || !reflect.DeepEqual(summaries[0], map[string]any{"agent": "explore", "steps": float64(0), "omitsLastText": true}) {
		t.Fatalf("replayed tool results = %d, summaries = %v, want one {agent explore, steps 0, omitsLastText}", results, summaries)
	}
}
