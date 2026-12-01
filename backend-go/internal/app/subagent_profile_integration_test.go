package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// otherProfile is the second profile of a subagent profile test: dev/other, with a subagent tool
// of its own (the user's subagent2.json) whose one agent, beta, runs on its own model (beta-model).
// The fixture's dev/coder keeps its own agent, explore, on child-model (subagent1.json).
type otherProfile struct {
	// access, when set, is the profile file's access.
	access string
	// sandbox, when set, is the profile's own sandbox setting.
	sandbox map[string]any
	// noSubagent leaves tools.native.subagent out of the profile's toolset.
	noSubagent bool
	// modelChoice turns on the profile's tools.native.subagent.model_choice.
	modelChoice bool
}

// newProfileSubagentFixture is the sub-agent fixture with dev/other added as other describes, and
// the beta-model file beta runs on.
func newProfileSubagentFixture(t *testing.T, other otherProfile) subagentFixture {
	t.Helper()
	f := newSubagentFixture(t, map[string]any{"model": "child.json", "description": "Alpha explores.", "instructions": "ALPHA-INSTRUCTIONS"})
	addOtherProfile(t, f, other)
	return f
}

// addOtherProfile writes dev/other (its profile file, its toolset coding/other and the model of
// its agent) into a fixture's layout and lists it in the session's scope when the session has one.
func addOtherProfile(t *testing.T, f subagentFixture, other otherProfile) {
	t.Helper()
	global := filepath.Dir(filepath.Dir(f.modelsDir))
	var parent map[string]any
	raw, err := os.ReadFile(filepath.Join(f.modelsDir, "parent.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &parent); err != nil {
		t.Fatal(err)
	}
	parent["model"] = "beta-model"
	writeJSON(t, filepath.Join(f.modelsDir, "beta.json"), parent)
	profile := map[string]any{"models": []string{"openai/parent"}, "model_default": "openai/parent", "toolset": "coding/other"}
	if other.access != "" {
		profile["access"] = other.access
	}
	if other.sandbox != nil {
		profile["settings"] = map[string]any{"sandbox": other.sandbox}
	}
	// Profiles are the workspace's: W/.jad/profiles, beside the sessions folder.
	writeJSON(t, filepath.Join(filepath.Dir(filepath.Dir(f.sessionFile)), "profiles", "dev", "other.json"), profile)
	native := map[string]any{"async": map[string]any{}}
	if !other.noSubagent {
		native["subagent"] = map[string]any{"max_tags": 1, "agents": map[string]any{"beta": map[string]any{
			"model": "openai/beta", "description": "Beta reviews.", "instructions": "BETA-INSTRUCTIONS", "tools": []string{"skill"}}}}
		if other.modelChoice {
			native["subagent"].(map[string]any)["model_choice"] = true
		}
	}
	writeJSON(t, filepath.Join(global, "tools", "coding", "other.json"), map[string]any{"native": native, "extension": map[string]any{"skill": map[string]any{}}})
	var session map[string]any
	raw, err = os.ReadFile(f.sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &session); err != nil {
		t.Fatal(err)
	}
	if scope, ok := session["scope"].(map[string]any); ok {
		scope["profiles"] = []string{"dev/coder", "dev/other"}
		writeJSON(t, f.sessionFile, session)
	}
}

// profileCall runs one call of a profile's own tool, as a run of that profile in session demo
// makes it, and returns the rendered output.
func profileCall(t *testing.T, service *Service, profile, tool string, arguments map[string]any, environment *tools.Environment) string {
	t.Helper()
	catalog, execution := profileRun(t, service, profile)
	if environment != nil {
		execution.Environment = environment
	}
	encoded, _ := json.Marshal(arguments)
	call, _ := json.Marshal(map[string]any{"type": "function_call", "call_id": "call-" + tool, "name": tool, "arguments": string(encoded)})
	output, _, err := catalog.ExecuteFunctionCallWithMeta(context.Background(), call, execution)
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(output, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

// profileRun is the registered catalog of a profile of session demo and the context a run of it
// gives its calls.
func profileRun(t *testing.T, service *Service, profile string) (*tools.Catalog, tools.ExecutionContext) {
	t.Helper()
	ctx := context.Background()
	resolved, err := service.resolver.Resolve(ctx, "local:demo", profile, "")
	if err != nil {
		t.Fatal(err)
	}
	bound := resolved.Runner.(boundRunner)
	config, err := remoteSubagentBase(bound.config)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := service.resolver.buildRegisteredCatalog(ctx, config, nil)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, tools.ExecutionContext{
		CallID: "call", WorkspaceRoot: config.WorkingDir, SessionDir: config.StateDir, WorkspaceDir: config.WorkspaceDir, ProfileStateDir: config.ProfileStateDir,
		SessionKey: sessionKey(resolved.Reference, resolved.Profile), Environment: runEnvironment(config),
		Run: buildProfileRunInfo(config, bound.layout, bound.requestedModel, bound.reference),
	}
}

var subagentRunID = regexp.MustCompile(`sub_[A-Za-z0-9_-]+`)

// The user's example: dev/coder (subagent1: agent explore on child-model) lists and runs the agents
// of dev/other (subagent2: agent beta on beta-model) with dev/other's settings, never its own, and
// a name only its own settings know is unknown there.
func TestSubagentProfileUsesTheTargetProfilesSettings(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	service := server.service

	own := profileCall(t, service, "dev/coder", "subagent", map[string]any{}, nil)
	if !strings.Contains(own, "explore") || strings.Contains(own, "beta") {
		t.Fatalf("own list:\n%s", own)
	}
	list := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other"}, nil)
	if list != "{}\nbeta: Beta reviews." {
		t.Fatalf("dev/other's list:\n%s", list)
	}
	// Written as a session address too.
	if again := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "demo/dev/other"}, nil); !strings.Contains(again, "beta: Beta reviews.") {
		t.Fatalf("session form:\n%s", again)
	}

	out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "review it"}, nil)
	if v2ResultError(out) != "" || !strings.Contains(out, "the answer is 42") {
		t.Fatalf("run of beta:\n%s", out)
	}
	if len(f.provider.forModel("beta-model")) == 0 || len(f.provider.forModel("child-model")) != 0 {
		t.Fatalf("beta did not run on its own model: beta %d, child %d requests", len(f.provider.forModel("beta-model")), len(f.provider.forModel("child-model")))
	}
	// dev/other's own limits: its max_tags is 1, dev/coder's the default.
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x", "tags": []string{"a", "b"}}, nil); v2ResultError(out) != "invalid_tags" {
		t.Fatalf("dev/other's max_tags did not apply:\n%s", out)
	}

	unknown := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "explore", "task": "x"}, nil)
	if v2ResultError(unknown) != "unknown_agent" || !strings.Contains(unknown, "beta") {
		t.Fatalf("explore through dev/other:\n%s", unknown)
	}
}

// T5-1: a profile without a subagent tool answers subagent_unavailable, locally for a list and a
// run, and through the remote API's list route (400).
func TestSubagentProfileWithoutSubagentToolIsUnavailable(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{noSubagent: true})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	for _, arguments := range []map[string]any{{"profile": "dev/other"}, {"profile": "dev/other", "agent": "beta", "task": "x"}} {
		if out := profileCall(t, server.service, "dev/coder", "subagent", arguments, nil); v2ResultError(out) != "subagent_unavailable" {
			t.Fatalf("%v:\n%s", arguments, out)
		}
	}
	status, body := server.call(t, "GET", remoteapi.Prefix+"/subagents?session=demo&profile=dev/other", remoteTestSecret, nil)
	if status != 400 || !strings.Contains(strings.ToLower(jsonText(body)), "subagent_unavailable") {
		t.Fatalf("remote list: %d %v", status, body)
	}
}

func jsonText(value any) string {
	data, _ := json.Marshal(value)
	return string(data)
}

// The target's access admits the caller or refuses it as profile_denied; a profile the session
// does not have is unknown, and the answer names no other profile.
func TestSubagentProfileFollowsTheTargetsAccess(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{access: sessionfs.AccessNone})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	for _, arguments := range []map[string]any{{"profile": "dev/other"}, {"profile": "dev/other", "agent": "beta", "task": "x"}} {
		if out := profileCall(t, service, "dev/coder", "subagent", arguments, nil); v2ResultError(out) != "profile_denied" {
			t.Fatalf("access none, %v:\n%s", arguments, out)
		}
	}
	if len(f.provider.forModel("beta-model")) != 0 {
		t.Fatal("a refused call ran beta")
	}
	out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/ghost", "agent": "beta", "task": "x"}, nil)
	if v2ResultError(out) != "unknown_profile" || strings.Contains(out, "dev/other") {
		t.Fatalf("unknown profile:\n%s", out)
	}
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "nosuch/dev/other"}, nil); v2ResultError(out) != "unknown_profile" {
		t.Fatalf("unknown session:\n%s", out)
	}
}

// A profile of another session of the workspace is reached with its session address, and runs
// there with its own settings.
func TestSubagentProfileReachesAnotherSession(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	raw, err := os.ReadFile(f.sessionFile)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(filepath.Dir(f.sessionFile), "second.json"), raw)
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "second/dev/other"}, nil); !strings.Contains(out, "beta: Beta reviews.") {
		t.Fatalf("list in session second:\n%s", out)
	}
	out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "second/dev/other", "agent": "beta", "task": "review it"}, nil)
	if v2ResultError(out) != "" || !strings.Contains(out, "the answer is 42") {
		t.Fatalf("run in session second:\n%s", out)
	}
	stateDir := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(f.stateDir))), "second", "dev", "other")
	if _, err := os.Stat(stateDir); err != nil {
		t.Fatalf("the run did not use session second's profile state folder: %v", err)
	}
}

// A sandboxed caller never runs another profile's agents outside its sandbox: a target whose own
// sandbox reaches more is refused, and one without a sandbox runs inside the caller's.
func TestSubagentProfileStaysInsideTheCallersSandbox(t *testing.T) {
	caller := &tools.Environment{Sandbox: &sessionfs.SandboxSettings{Backend: "command", Command: []string{"env"}, Tools: []string{"exec"}, ReadPaths: []string{"/"}, WritablePaths: []string{"{tmp}"}, PlanWritablePaths: []string{"{tmp}"}}}
	wide := newProfileSubagentFixture(t, otherProfile{sandbox: map[string]any{"enabled": true, "backend": "command", "command": []string{"env"}, "network": true}})
	service := startRemoteServer(t, wide, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x"}, caller)
	if v2ResultError(out) != "sandbox_widens" {
		t.Fatalf("a target that reaches more:\n%s", out)
	}
	if len(wide.provider.forModel("beta-model")) != 0 {
		t.Fatal("a refused target ran")
	}
	// Without the caller's sandbox the same target runs.
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x"}, nil); v2ResultError(out) != "" {
		t.Fatalf("unsandboxed caller:\n%s", out)
	}

	plain := newProfileSubagentFixture(t, otherProfile{})
	service = startRemoteServer(t, plain, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "x"}, caller); v2ResultError(out) != "" || !strings.Contains(out, "the answer is 42") {
		t.Fatalf("a target without a sandbox inside the caller's:\n%s", out)
	}
}

// A run started on another profile is the caller's: a handle the caller's async tool collects, and
// a run the caller resumes through the same profile. The target's own runs stay the target's.
func TestSubagentProfileRunIsTheCallersHandleAndResume(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	started := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "agent": "beta", "task": "review it", "wait_ms": 0}, nil)
	id := subagentRunID.FindString(started)
	if v2ResultError(started) != "" || id == "" {
		t.Fatalf("start:\n%s", started)
	}
	collected := profileCall(t, service, "dev/coder", "async", map[string]any{"action": "wait", "wait_ms": 10000}, nil)
	if !strings.Contains(collected, id) || !strings.Contains(collected, "the answer is 42") {
		t.Fatalf("the caller's async wait:\n%s", collected)
	}
	// The handle is the caller's: dev/coder lists it, dev/other's own async tool does not.
	if mine := profileCall(t, service, "dev/coder", "async", map[string]any{"action": "list", "state": "all"}, nil); !strings.Contains(mine, id) {
		t.Fatalf("dev/coder does not list its handle:\n%s", mine)
	}
	if theirs := profileCall(t, service, "dev/other", "async", map[string]any{"action": "list", "state": "all"}, nil); strings.Contains(theirs, id) || v2ResultError(theirs) != "" {
		t.Fatalf("dev/other sees the caller's handle:\n%s", theirs)
	}
	resumed := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "resume": id, "task": "go on"}, nil)
	if v2ResultError(resumed) != "" || !strings.Contains(resumed, "the answer is 42") {
		t.Fatalf("resume through dev/other:\n%s", resumed)
	}
	// Not without the profile: the run is not in dev/coder's own manager.
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"resume": id, "task": "go on"}, nil); v2ResultError(out) == "" {
		t.Fatalf("resume without the profile:\n%s", out)
	}

	theirs := profileCall(t, service, "dev/other", "subagent", map[string]any{"agent": "beta", "task": "their own"}, nil)
	theirID := subagentRunID.FindString(theirs)
	if v2ResultError(theirs) != "" || theirID == "" {
		t.Fatalf("dev/other's own run:\n%s", theirs)
	}
	if out := profileCall(t, service, "dev/coder", "subagent", map[string]any{"profile": "dev/other", "resume": theirID, "task": "take it over"}, nil); v2ResultError(out) == "" {
		t.Fatalf("dev/coder resumed dev/other's own run:\n%s", out)
	}
}

// A remote profile through a binding of the session: the list and the run go to the remote API of
// the server (here the same one), whose token row has no agents key, and use dev/other's settings.
func TestSubagentRemoteProfileUsesTheTargetProfilesSettings(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	server := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant)))
	if strings.Contains(server.table, "agents") {
		t.Fatalf("the token table names agents: %s", server.table)
	}
	global := filepath.Dir(filepath.Dir(f.modelsDir))
	writeFile(t, filepath.Join(global, "remotes", "peer.json"), []byte(`{"kind":"remote","remote":{"url":"`+server.url+`","workspace":"local","timeout_ms":5000,"poll_ms":100,"lost_after_ms":3000,"retries":1}}`))
	writeFile(t, filepath.Join(global, "auth", "keys", "peer-key.json"), []byte(`{"kind":"remote_key","binding":"peer","token":"`+remoteTestSecret+`"}`))
	// dev/coder's own key for the binding; the profile file is read at each call.
	setJSONKey(t, filepath.Join(filepath.Dir(filepath.Dir(f.sessionFile)), "profiles", "dev", "coder.json"), "remote_keys", []string{"peer-key"})

	list := profileCall(t, server.service, "dev/coder", "subagent", map[string]any{"profile": "remote:peer/demo/dev/other"}, nil)
	if list != "{}\nbeta: Beta reviews." {
		t.Fatalf("remote list:\n%s", list)
	}
	out := profileCall(t, server.service, "dev/coder", "subagent", map[string]any{"profile": "remote:peer/demo/dev/other", "agent": "beta", "task": "review it"}, nil)
	if v2ResultError(out) != "" || !strings.Contains(out, "the answer is 42") {
		t.Fatalf("remote run:\n%s", out)
	}
	if len(f.provider.forModel("beta-model")) == 0 || len(f.provider.forModel("child-model")) != 0 {
		t.Fatal("the remote run did not use dev/other's agent")
	}
	if out := profileCall(t, server.service, "dev/coder", "subagent", map[string]any{"profile": "remote:peer/demo/dev/other", "agent": "explore", "task": "x"}, nil); v2ResultError(out) == "" {
		t.Fatalf("explore on the remote dev/other:\n%s", out)
	}
}

// The call's arguments are checked against the target's own subagent schema before its tool runs.
func TestSubagentProfileChecksTheArgumentsAgainstTheTargetsSchema(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	_, execution := profileRun(t, service, "dev/coder")
	messenger := profileMessenger{resolver: service.resolver}
	res, err := messenger.RunSubagent(context.Background(), execution.SessionKey, "", "dev/other", map[string]any{"agent": "beta", "task": "x", "wait_ms": "soon"}, execution)
	if err != nil || res.Error != "invalid_arguments" || !strings.Contains(res.Msg, "wait_ms") {
		t.Fatalf("%+v %v", res, err)
	}
	if len(f.provider.forModel("beta-model")) != 0 {
		t.Fatal("a refused call ran beta")
	}
}

// The caller's tools.deny is the run's ceiling on the other profile too: beta's child is not
// given a tool the caller's run denies.
func TestSubagentProfileKeepsTheCallersDenyCeiling(t *testing.T) {
	f := newProfileSubagentFixture(t, otherProfile{})
	service := startRemoteServer(t, f, tokenTable(tokenRow("peer", remoteTestSecret, fullGrant))).service
	_, execution := profileRun(t, service, "dev/coder")
	execution.Deny = []string{"skill"}
	res, err := profileMessenger{resolver: service.resolver}.RunSubagent(context.Background(), execution.SessionKey, "", "dev/other", map[string]any{"agent": "beta", "task": "x"}, execution)
	if err != nil || res.Error != "" {
		t.Fatalf("%+v %v", res, err)
	}
	requests := f.provider.forModel("beta-model")
	if len(requests) == 0 {
		t.Fatal("beta did not run")
	}
	for _, request := range requests {
		if slices.Contains(request.Tools, "skill") {
			t.Fatalf("beta's child was given a tool the caller denies: %v", request.Tools)
		}
	}
}
