package native

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"jad/backend-go/internal/tools"
)

// A run's node keeps the depth and lineage it was reserved with, and hands out copies of the
// lineage, so no caller changes what the tree holds.
func TestRunTreeNodeKeepsItsDepthAndLineage(t *testing.T) {
	var tree RunTree
	lineage := []string{"outer", "inner"}
	node, err := tree.Reserve(RunReservation{Session: "s", Kind: RunNodeProfileMessage, State: RunNodeQueued, MaxPerRoot: 3, Depth: 2, Lineage: lineage})
	if err != nil {
		t.Fatal(err)
	}
	defer node.Release()
	lineage[0] = "changed"
	if node.Depth() != 2 || !reflect.DeepEqual(node.Lineage(), []string{"outer", "inner"}) {
		t.Fatalf("node depth %d lineage %v", node.Depth(), node.Lineage())
	}
	node.Lineage()[0] = "changed"
	infos := tree.Nodes()
	if len(infos) != 1 || infos[0].Depth != 2 || !reflect.DeepEqual(infos[0].Lineage, []string{"outer", "inner"}) || infos[0].RootCap != 3 {
		t.Fatalf("nodes = %+v", infos)
	}
	infos[0].Lineage[0] = "changed"
	if got := tree.Nodes()[0].Lineage; got[0] != "outer" {
		t.Fatalf("Nodes handed out the tree's own lineage: %v", got)
	}
	var none *RunNode
	if none.Depth() != 0 || none.Lineage() != nil {
		t.Fatal("a nil node has a depth or lineage")
	}
}

// A sub-agent run's manifest keeps its depth (AgentDepth), its depth across both kinds of run
// (the ChainDepth its calls had, which max_depth is checked on) and its caller's lineage; a
// restart restores the depths, and the run's node holds the same depth.
func TestSubagentManifestKeepsTheRunDepthsAndLineage(t *testing.T) {
	root := t.TempDir()
	transcript := writeTranscript(t, root, "call-depth", "done")
	manager := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = manager.Close() })
	var seen tools.ExecutionContext
	var nodeDepth int
	launcher := &fakeLauncher{run: func(_ context.Context, request SubagentRequest) (SubagentResult, error) {
		request.OnTranscript(transcript)
		seen = request.Execution
		for _, node := range manager.runTree().Nodes() {
			if node.ID == request.Execution.RunNode {
				nodeDepth = node.Depth
			}
		}
		return SubagentResult{Text: "done"}, nil
	}}
	settings := subagentSettings(agentNamed("explore"))
	settings.StorageDir, settings.PersistRuns, settings.KeepFinished, settings.MaxDepth = root, true, 10, 3
	parent := withExecutors(t, readOnlyTool("read"))
	tool, err := NewSubagentToolWithManager(settings, parent, launcher, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog(append(parent, tool))
	if err != nil {
		t.Fatal(err)
	}
	// The call comes from a profile_message target's run: AgentDepth 0, ChainDepth 1.
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_9", "name": "subagent", "arguments": `{"task":"t"}`})
	ctx := WithRunLineage(context.Background(), []string{"caller-key"})
	if _, err := catalog.ExecuteFunctionCall(ctx, call, tools.ExecutionContext{WorkspaceRoot: "/work", SessionDir: "/sess", SessionKey: "alpha", ChainDepth: 1}); err != nil {
		t.Fatal(err)
	}
	views := manager.list("alpha")
	if len(views) != 1 {
		t.Fatalf("runs = %d", len(views))
	}
	id := views[0].id
	if seen.AgentDepth != 1 || seen.ChainDepth != 2 || nodeDepth != 2 {
		t.Fatalf("child AgentDepth %d ChainDepth %d node depth %d; want 1, 2, 2", seen.AgentDepth, seen.ChainDepth, nodeDepth)
	}
	manifest := manifestOf(t, root, id)
	if manifest.Depth != 1 || manifest.ChainDepth != 2 || !reflect.DeepEqual(manifest.Lineage, []string{"caller-key"}) {
		t.Fatalf("manifest depth %d chain depth %d lineage %v; want 1, 2, [caller-key]", manifest.Depth, manifest.ChainDepth, manifest.Lineage)
	}
	_ = manager.Close()
	restarted := NewPersistentSubagentManager(SubagentManagerOptions{StorageDir: root, Keep: 10})
	t.Cleanup(func() { _ = restarted.Close() })
	restored := restarted.byID(id)
	if restored == nil || restored.depth != 1 || restored.chainDepth != 2 || restored.lineage != nil {
		t.Fatalf("restored run = %+v; want depth 1, chain depth 2 and no lineage", restored)
	}
}
