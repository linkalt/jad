package native

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// ListSubagents makes the fake peer a server that lists the sub-agents of a profile.
func (b *peerBackend) ListSubagents(_ context.Context, r remoteapi.SubagentListRequest) (string, error) {
	r.Session = peerBare(r.Session)
	b.mu.Lock()
	b.lists = append(b.lists, r)
	b.mu.Unlock()
	return "explore: reads the code of " + r.Profile, nil
}

const remoteProfile = "remote:peer/main/review/reviewer"

func (f *remoteSubagentFixture) callProfile(t *testing.T, execution tools.ExecutionContext, arguments map[string]any) string {
	t.Helper()
	if execution.CallID == "" {
		execution.CallID = "call"
	}
	out, err := execToolText(f.tool, context.Background(), f.tool.NormalizeArguments(arguments), execution)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRemoteProfileListsTheRemoteProfilesAgents(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	execution := remoteCaller
	execution.RemoteHops = 1
	out := f.callProfile(t, execution, map[string]any{"profile": remoteProfile})
	if profileBody(out) != "explore: reads the code of review/reviewer" {
		t.Fatalf("list:\n%s", out)
	}
	if got := f.peer.backend.lists; len(got) != 1 || got[0] != (remoteapi.SubagentListRequest{Session: "main", Profile: "review/reviewer"}) {
		t.Fatalf("what the peer saw: %+v", got)
	}
	if f.local.count() != 0 || len(f.peer.backend.subs) != 0 {
		t.Fatal("a list started a run")
	}
}

func TestRemoteProfileRunsAPlainAgent(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, func(s *sessionfs.NativeSubagentSettings) { s.MaxTags, s.MaxTagChars = 5, 20 })
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "the answer is 42"}) }()
	out := f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile, "agent": "explore", "task": "find the answer", "tags": []any{"x"}, "wait_ms": json.Number("5000")})
	if !strings.HasPrefix(out, `{"remote_run":"peer/rr_`) || !strings.HasSuffix(out, "\nthe answer is 42") {
		t.Fatalf("result:\n%s", out)
	}
	request := f.peer.backend.subs[0]
	if request.Session != "main" || request.Profile != "review/reviewer" || request.Agent != "explore" || request.Task != "find the answer" || request.Hops != 1 || request.Caller != "remote:peer" || len(request.Tags) != 1 {
		t.Fatalf("what the peer saw: %+v", request)
	}
	if f.local.count() != 0 {
		t.Fatal("a remote profile's run started a local child")
	}
}

// profile and the legacy remote agent reference reach the same remote run.
func TestRemoteProfileAndLegacyAgentReferenceAreTheSameCall(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	go func() {
		f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "one"})
		f.peer.backend.run(t, 1).finish(remoteapi.RunResult{State: "done", Text: "two"})
	}()
	f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile, "agent": "explore", "task": "t", "wait_ms": json.Number("5000")})
	f.callProfile(t, remoteCaller, map[string]any{"agent": remoteAgent, "task": "t", "wait_ms": json.Number("5000")})
	subs := f.peer.backend.subs
	if len(subs) != 2 {
		t.Fatalf("requests: %+v", subs)
	}
	key := func(r remoteapi.SubagentRequest) string {
		return fmt.Sprint(r.Session, "|", r.Profile, "|", r.Agent, "|", r.Task, "|", r.Hops, "|", r.Caller)
	}
	if key(subs[0]) != key(subs[1]) {
		t.Fatalf("the two forms differ: %+v", subs)
	}
}

func TestRemoteProfileResumeSendsTheRunId(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "more"}) }()
	f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile, "agent": "explore", "task": "go on", "resume": "peer/rr_0123456789abcdef", "wait_ms": json.Number("5000")})
	if got := f.peer.backend.subs[0].Resume; got != "rr_0123456789abcdef" {
		t.Fatalf("resume = %q", got)
	}
	out := f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile, "agent": "explore", "task": "go on", "resume": "other/rr_0123456789abcdef"})
	if !strings.Contains(out, "bad_resume") || len(f.peer.backend.subs) != 1 {
		t.Fatalf("a resume of another remote's run:\n%s", out)
	}
}

func TestRemoteProfileRefusals(t *testing.T) {
	cases := map[string]struct {
		arguments map[string]any
		want      string
	}{
		"unknown remote, list":        {map[string]any{"profile": "remote:ghost/main/review/reviewer"}, "unknown_remote"},
		"unknown remote, run":         {map[string]any{"profile": "remote:ghost/main/review/reviewer", "agent": "explore", "task": "t"}, "unknown_remote"},
		"profile reference too long":  {map[string]any{"profile": remoteProfile + "/explore"}, "bad_remote_reference"},
		"profile reference too short": {map[string]any{"profile": "remote:peer/main/review"}, "bad_remote_reference"},
		"path in the reference":       {map[string]any{"profile": "remote:peer/main/review/.."}, "bad_remote_reference"},
		"agent missing":               {map[string]any{"profile": remoteProfile, "task": "t"}, "bad_remote_reference"},
		"agent is a path":             {map[string]any{"profile": remoteProfile, "agent": "../x", "task": "t"}, "bad_remote_reference"},
		"agent is a remote reference": {map[string]any{"profile": remoteProfile, "agent": remoteAgent, "task": "t"}, "bad_remote_reference"},
		"agent is a remote, list":     {map[string]any{"profile": remoteProfile, "agent": remoteAgent}, "bad_remote_reference"},
		"model named":                 {map[string]any{"profile": remoteProfile, "agent": "explore", "task": "t", "model": "openai/x"}, "model_unavailable"},
		"sandbox named":               {map[string]any{"profile": remoteProfile, "agent": "explore", "task": "t", "sandbox": "narrow"}, "sandbox_unavailable"},
		"unknown agent on the remote": {map[string]any{"profile": remoteProfile, "agent": "ghost", "task": "t"}, "remote_unknown_target"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRemoteSubagentFixture(t, peerGrant, nil)
			out := f.callProfile(t, remoteCaller, c.arguments)
			if !strings.HasPrefix(out, `{"error":"`+c.want+`"`) {
				t.Fatalf("want %s:\n%s", c.want, out)
			}
			if len(f.peer.backend.subs) != 0 || len(f.peer.backend.lists) != 0 {
				t.Fatal("a refused call reached the peer")
			}
		})
	}
}

func TestRemoteProfileRefusedWhereTheTokenOrSessionForbids(t *testing.T) {
	forbidden := newRemoteSubagentFixture(t, `"profiles":["main/dev/*"],"actions":["subagent","status","stop"]`, nil)
	for name, arguments := range map[string]map[string]any{
		"list": {"profile": remoteProfile},
		"run":  {"profile": remoteProfile, "agent": "explore", "task": "t"},
	} {
		if out := forbidden.callProfile(t, remoteCaller, arguments); !strings.Contains(out, "forbidden") {
			t.Fatalf("%s the token may not reach:\n%s", name, out)
		}
	}
	noRemotes := newRemoteSubagentFixture(t, peerGrant, nil)
	noRemotes.tool = mustWithoutRemotes(t)
	for name, arguments := range map[string]map[string]any{
		"list": {"profile": remoteProfile},
		"run":  {"profile": remoteProfile, "agent": "explore", "task": "t"},
	} {
		if out := noRemotes.callProfile(t, remoteCaller, arguments); !strings.HasPrefix(out, `{"error":"remote_unavailable"`) {
			t.Fatalf("%s with no remotes:\n%s", name, out)
		}
	}
}

func mustWithoutRemotes(t *testing.T) tools.Tool {
	t.Helper()
	tool, err := NewSubagentTool(subagentSettings(agentNamed("explore")), withExecutors(t, readOnlyTool("read")), &fakeLauncher{})
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// The binding's profiles globs name category/name, and gate list and run alike.
func TestRemoteProfileFollowsTheBindingsProfilesGlobs(t *testing.T) {
	for _, c := range []struct {
		globs   string
		allowed bool
	}{{`["review/*"]`, true}, {`["review/reviewer"]`, true}, {`["dev/*"]`, false}} {
		f := newRemoteSubagentFixture(t, peerGrant, nil)
		rewriteBindingProfiles(t, f.peer.dir, c.globs)
		list := f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile})
		run := f.callProfile(t, remoteCaller, map[string]any{"profile": remoteProfile, "agent": "explore", "task": "t", "wait_ms": json.Number("0")})
		listBlocked, runBlocked := strings.Contains(list, "remote_not_allowed"), strings.Contains(run, "remote_not_allowed")
		if listBlocked == c.allowed || runBlocked == c.allowed {
			t.Fatalf("globs %s: list:\n%s\nrun:\n%s", c.globs, list, run)
		}
		if !c.allowed && (len(f.peer.backend.lists) != 0 || len(f.peer.backend.subs) != 0) {
			t.Fatalf("globs %s: a refused call reached the peer", c.globs)
		}
	}
}

func TestRemoteProfileHooks(t *testing.T) {
	f := newRemoteSubagentFixtureWith(t, func(peerURL string) map[string]string {
		return map[string]string{"near": peerURL, "far": "http://192.0.2.7:8080"}
	}, func(s *sessionfs.NativeSubagentSettings) { s.Remotes = []string{"peer", "near", "far"} })
	for name, want := range map[string]bool{"near": true, "far": false, "peer": false} {
		run := map[string]any{"task": "x", "agent": "explore", "profile": "remote:" + name + "/main/review/reviewer"}
		if got := f.tool.MayChangeFiles(run); got != want {
			t.Errorf("remote %s: MayChangeFiles = %v, want %v", name, got, want)
		}
		if f.tool.MayChangeFiles(map[string]any{"profile": "remote:" + name + "/main/review/reviewer"}) {
			t.Errorf("remote %s: a list writes nothing", name)
		}
	}
	if got := f.tool.PlanModeRefusal(map[string]any{"task": "x", "agent": "explore", "profile": remoteProfile}, nil); !strings.Contains(got, "remote agent") {
		t.Fatalf("plan refusal = %q", got)
	}
	if got := f.tool.PlanModeRefusal(map[string]any{"profile": remoteProfile}, nil); got != "" {
		t.Fatalf("a list is refused in plan mode: %q", got)
	}
}

// rewriteBindingProfiles sets the profiles globs of the fixture's peer binding.
func rewriteBindingProfiles(t *testing.T, dir, globs string) {
	t.Helper()
	path := filepath.Join(dir, "peer.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	var list []string
	if err := json.Unmarshal([]byte(globs), &list); err != nil {
		t.Fatal(err)
	}
	file["remote"].(map[string]any)["profiles"] = list
	data, _ = json.Marshal(file)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteProfileDescriptionNamesTheRemoteForm(t *testing.T) {
	f := newRemoteSubagentFixture(t, peerGrant, nil)
	if !strings.Contains(f.tool.Definition.Description, "\nprofile uses another profile's agents and settings: remote:<binding>/<session>/<category>/<name>. Omit it for yours.") {
		t.Fatalf("description:\n%s", f.tool.Definition.Description)
	}
}
