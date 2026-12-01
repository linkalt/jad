package app

import (
	"strings"
	"testing"
)

// A call's models narrow the profile's models; without model the first selected ID runs: here
// openai/child, before openai/parent.
func TestSubagentCallModelsRunTheChildOnTheFirstSelectedModel(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"description": "Finds facts.", "__profile_models": []string{"openai/parent", "openai/child"}, "__subagent_settings": map[string]any{"model_choice": true}})
	f.provider.parentSteps = []subagentStep{{"subagent", `{"task":"find the answer","models":["openai"]}`}}
	body := f.run(t)
	if !strings.Contains(body, "event: completed") {
		t.Fatalf("run did not complete:\n%s", body)
	}
	if len(f.provider.forModel("child-model")) == 0 {
		t.Fatal("the child did not run on the first model models selected")
	}
	parent := f.provider.forModel("parent-model")
	if !strings.Contains(string(parent[0].Parameters["subagent"]), `"models"`) {
		t.Fatalf("the schema has no models: %s", parent[0].Parameters["subagent"])
	}
	if last := parent[len(parent)-1].Text; !strings.Contains(last, "the answer is 42") {
		t.Fatalf("the parent did not get the child's answer:\n%s", last)
	}
}

// A selector that matches none of the profile's models is refused before any child starts.
func TestSubagentCallModelsTheProfileDoesNotListAreRefused(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"description": "Finds facts.", "__profile_models": []string{"openai/parent"}, "__subagent_settings": map[string]any{"model_choice": true}})
	f.provider.parentSteps = []subagentStep{{"subagent", `{"task":"find the answer","models":["openai/child"]}`}}
	f.run(t)
	if requests := f.provider.forModel("child-model"); len(requests) != 0 {
		t.Fatalf("a child ran on a model the profile does not list: %d requests", len(requests))
	}
	parent := f.provider.forModel("parent-model")
	if last := parent[len(parent)-1].Text; !strings.Contains(last, "model_unavailable") || !strings.Contains(last, "openai/child") {
		t.Fatalf("the refusal did not reach the parent:\n%s", last)
	}
}

// A call for another local profile narrows that profile's models, never the caller's: dev/other
// lists openai/parent only, so openai/beta, which the caller lists, is refused there, and
// models ["openai"] runs its agent on openai/parent in place of the agent's own beta-model.
func TestSubagentProfileModelsNarrowTheTargetsModels(t *testing.T) {
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Alpha explores.", "instructions": "ALPHA-INSTRUCTIONS", "__subagent_settings": map[string]any{"model_choice": true}})
	addOtherProfile(t, f, otherProfile{modelChoice: true})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service

	refused := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x", "models": []string{"openai/beta"}}, nil)
	if v2ResultError(refused) != "model_unavailable" || len(f.provider.forModel("beta-model")) != 0 {
		t.Fatalf("a model only the caller lists was not refused by dev/other:\n%s", refused)
	}
	out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "review it", "models": []string{"openai"}}, nil)
	if v2ResultError(out) != "" || !strings.Contains(out, `"run":"sub_`) {
		t.Fatalf("run of beta:\n%s", out)
	}
	// The calls are made directly, not by a run of dev/coder: every parent-model request is beta's.
	if len(f.provider.forModel("beta-model")) != 0 || len(f.provider.forModel("parent-model")) == 0 {
		t.Fatalf("beta did not run on dev/other's selected model: beta %d, parent %d", len(f.provider.forModel("beta-model")), len(f.provider.forModel("parent-model")))
	}

	// dev/other without model_choice does not take models: its schema refuses the argument.
	g := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Alpha explores.", "instructions": "ALPHA-INSTRUCTIONS", "__subagent_settings": map[string]any{"model_choice": true}})
	addOtherProfile(t, g, otherProfile{})
	other := startRemoteServer(t, g, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	off := profileCall(t, other, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x", "models": []string{"openai"}}, nil)
	if v2ResultError(off) != "invalid_arguments" || len(g.provider.forModel("beta-model")) != 0 {
		t.Fatalf("dev/other without model_choice took models:\n%s", off)
	}
}
