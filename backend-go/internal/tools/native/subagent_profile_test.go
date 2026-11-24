package native

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// otherProfileCall is one call a stub SubagentProfiles received.
type otherProfileCall struct {
	ownerKey, session, profile string
	arguments                  map[string]any
	execution                  tools.ExecutionContext
}

// stubOtherProfiles records the calls the tool hands another local profile and answers each with text.
type stubOtherProfiles struct {
	mu    sync.Mutex
	lists []otherProfileCall
	runs  []otherProfileCall
}

func (p *stubOtherProfiles) ListSubagents(_ context.Context, ownerKey, session, profile string) (tools.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lists = append(p.lists, otherProfileCall{ownerKey: ownerKey, session: session, profile: profile})
	return tools.Result{Body: "agents of " + profile, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
}

func (p *stubOtherProfiles) RunSubagent(_ context.Context, ownerKey, session, profile string, arguments map[string]any, execution tools.ExecutionContext) (tools.Result, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.runs = append(p.runs, otherProfileCall{ownerKey: ownerKey, session: session, profile: profile, arguments: arguments, execution: execution})
	return tools.Result{Body: "ran in " + profile, Meta: tools.ToolMeta{V: 1, OK: true, Status: tools.StatusOK}}, nil
}

var ownerProfileCaller = sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}

// profileTool builds the owner's tool for profile dev/main of session app:release. The launcher is
// the owner's own: a call that stays on the owner's profile reaches it.
// profileBody is a rendered result without its empty head line.
func profileBody(out string) string { return strings.TrimPrefix(out, "{}\n") }

func ownerProfileTool(t *testing.T, profiles SubagentProfiles) (tools.Tool, *fakeLauncher) {
	t.Helper()
	settings := subagentSettings(agentNamed("explore"))
	settings.Caller = ownerProfileCaller
	settings.MaxTags, settings.MaxTagChars = 20, 32
	launcher := &fakeLauncher{}
	tool, err := newSubagentToolProfiles(settings, withExecutors(t, readOnlyTool("read")), nil, nil, launcher, nil, nil, nil, nil, profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tool, launcher
}

func callOwnerProfileTool(t *testing.T, tool tools.Tool, execution tools.ExecutionContext, arguments string) string {
	t.Helper()
	var decoded map[string]any
	if err := json.Unmarshal([]byte(arguments), &decoded); err != nil {
		t.Fatal(err)
	}
	if execution.CallID == "" {
		execution.CallID = "call"
	}
	out, err := execToolText(tool, context.Background(), tool.NormalizeArguments(decoded), execution)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSubagentProfileSchemaProperty(t *testing.T) {
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(subagentInputSchema, &schema); err != nil || schema.Properties["profile"].Type != "string" {
		t.Fatalf("profile property: %v %+v", err, schema.Properties["profile"])
	}
}

func TestSubagentBlankProfileIsOmitted(t *testing.T) {
	for _, value := range []string{"", "   ", "\t"} {
		got := normalizeSubagentArguments(map[string]any{"task": "x", "profile": value})
		if _, present := got["profile"]; present {
			t.Fatalf("profile %q kept: %v", value, got)
		}
	}
	if got := normalizeSubagentArguments(map[string]any{"task": "x", "profile": "  dev/other "}); got["profile"] != "dev/other" {
		t.Fatalf("profile not trimmed: %v", got)
	}
}

// Without a profile, or with the caller's own in any written form, the call is the owner's: its
// launcher runs it and the other profiles' service is never asked.
func TestSubagentOwnProfileIsTheOrdinaryCall(t *testing.T) {
	for _, profile := range []string{``, `,"profile":"dev/main"`, `,"profile":"release/dev/main"`, `,"profile":"app/release/dev/main"`, `,"profile":"local:app/release/dev/main"`} {
		t.Run(profile, func(t *testing.T) {
			profiles := &stubOtherProfiles{}
			tool, launcher := ownerProfileTool(t, profiles)
			out := callOwnerProfileTool(t, tool, tools.ExecutionContext{SessionKey: "app:release\x00dev/main"}, `{"task":"look","agent":"explore","wait_ms":5000`+profile+`}`)
			if launcher.count() != 1 || !strings.Contains(out, "found it") {
				t.Fatalf("the owner did not run the call:\n%s", out)
			}
			if len(profiles.runs)+len(profiles.lists) != 0 {
				t.Fatal("the caller's own profile was handed to the other-profile service")
			}
			if listing := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, `{`+strings.TrimPrefix(profile, ",")+`}`); !strings.Contains(listing, "explore") || len(profiles.lists) != 0 {
				t.Fatalf("the own list:\n%s", listing)
			}
		})
	}
}

func TestSubagentInvalidProfileNeverFallsBack(t *testing.T) {
	for _, profile := range []string{"nonsense", "a/b/c/d/e", "dev//main", "../x/y", "dev/main/", "local:app", "one two/x"} {
		for _, task := range []string{``, `"task":"look","agent":"explore",`} {
			profiles := &stubOtherProfiles{}
			tool, launcher := ownerProfileTool(t, profiles)
			out := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, `{`+task+`"profile":"`+profile+`"}`)
			if !strings.HasPrefix(out, `{"error":"invalid_profile_ref"`) || !strings.Contains(out, "remote:<binding>") {
				t.Fatalf("profile %q task %q:\n%s", profile, task, out)
			}
			if launcher.count() != 0 || len(profiles.runs)+len(profiles.lists) != 0 {
				t.Fatalf("profile %q fell back or reached a service", profile)
			}
		}
	}
}

func TestSubagentLocalProfileListAndRun(t *testing.T) {
	cases := map[string]struct{ profile, session string }{
		"same session":       {"dev/other", ""},
		"other session":      {"nightly/dev/other", "nightly"},
		"other workspace":    {"app2/nightly/dev/other", "app2:nightly"},
		"canonical local":    {"local:app2/nightly/dev/other", "app2:nightly"},
		"own session, local": {"app/release/dev/other", ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			profiles := &stubOtherProfiles{}
			tool, launcher := ownerProfileTool(t, profiles)
			execution := tools.ExecutionContext{SessionKey: "app:release\x00dev/main", RemoteHops: 2, AgentDepth: 0}
			if out := callOwnerProfileTool(t, tool, execution, `{"profile":"`+c.profile+`"}`); profileBody(out) != "agents of dev/other" {
				t.Fatalf("list:\n%s", out)
			}
			out := callOwnerProfileTool(t, tool, execution, `{"task":"look","agent":"explore","tags":["A"],"resume":"sub_x","profile":"`+c.profile+`"}`)
			if profileBody(out) != "ran in dev/other" {
				t.Fatalf("run:\n%s", out)
			}
			if launcher.count() != 0 {
				t.Fatal("the owner's launcher ran another profile's call")
			}
			list, run := profiles.lists[0], profiles.runs[0]
			if list.ownerKey != execution.SessionKey || list.session != c.session || list.profile != "dev/other" {
				t.Fatalf("list call: %+v", list)
			}
			if run.ownerKey != execution.SessionKey || run.session != c.session || run.profile != "dev/other" || run.execution.RemoteHops != 2 {
				t.Fatalf("run call: %+v", run)
			}
			if _, kept := run.arguments["profile"]; kept {
				t.Fatalf("the target's tool would read profile again: %v", run.arguments)
			}
			if run.arguments["task"] != "look" || run.arguments["agent"] != "explore" || run.arguments["resume"] != "sub_x" {
				t.Fatalf("arguments: %v", run.arguments)
			}
		})
	}
}

// The target's own tag limits decide: the owner does not judge the tags of a call it hands on.
func TestSubagentLocalProfileLeavesTagsToTheTarget(t *testing.T) {
	profiles := &stubOtherProfiles{}
	tool, _ := ownerProfileTool(t, profiles)
	tags := `["a","b","c","d","e","f","g","h","i","j","k","l","m","n","o","p","q","r","s","t","u"]`
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, `{"task":"look","tags":`+tags+`,"profile":"dev/other"}`); profileBody(out) != "ran in dev/other" {
		t.Fatalf("a call for another profile was judged by the owner's tag limits:\n%s", out)
	}
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, `{"task":"look","tags":`+tags+`}`); !strings.Contains(out, "invalid_tags") {
		t.Fatalf("the owner's own limits:\n%s", out)
	}
}

func TestSubagentLocalProfileWithoutServiceIsUnavailable(t *testing.T) {
	tool, launcher := ownerProfileTool(t, nil)
	for _, arguments := range []string{`{"profile":"dev/other"}`, `{"task":"look","agent":"explore","profile":"dev/other"}`} {
		out := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, arguments)
		if !strings.HasPrefix(out, `{"error":"profile_unavailable"`) || launcher.count() != 0 {
			t.Fatalf("%s:\n%s", arguments, out)
		}
	}
}

func TestSubagentLocalProfileRefusals(t *testing.T) {
	profiles := &stubOtherProfiles{}
	tool, _ := ownerProfileTool(t, profiles)
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{AgentDepth: 1}, `{"task":"more","resume":"sub_x","profile":"dev/other"}`); !strings.Contains(out, "resume_in_child") {
		t.Fatalf("a child's resume:\n%s", out)
	}
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{PlanGuarded: true}, `{"task":"look","profile":"dev/other"}`); !strings.Contains(out, "plan_mode") {
		t.Fatalf("plan-guarded run:\n%s", out)
	}
	if len(profiles.runs) != 0 {
		t.Fatal("a refused call reached the service")
	}
	// A list reads only, so plan mode and depth do not refuse it.
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{PlanGuarded: true, AgentDepth: 1}, `{"profile":"dev/other"}`); profileBody(out) != "agents of dev/other" {
		t.Fatalf("list:\n%s", out)
	}
}

// Without the layout there is no address grammar: a profile cannot be written, and nothing falls back.
func TestSubagentProfileOutsideTheLayoutIsInvalid(t *testing.T) {
	settings := subagentSettings(agentNamed("explore"))
	profiles := &stubOtherProfiles{}
	tool, err := newSubagentToolProfiles(settings, withExecutors(t, readOnlyTool("read")), nil, nil, &fakeLauncher{}, nil, nil, nil, nil, profiles, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out := callOwnerProfileTool(t, tool, tools.ExecutionContext{}, `{"profile":"dev/other"}`); !strings.HasPrefix(out, `{"error":"invalid_profile_ref"`) {
		t.Fatalf("%s", out)
	}
}

func TestSubagentProfileHooks(t *testing.T) {
	tool, _ := ownerProfileTool(t, &stubOtherProfiles{})
	write := func(arguments string) bool {
		var decoded map[string]any
		_ = json.Unmarshal([]byte(arguments), &decoded)
		return tool.MayChangeFiles(tool.NormalizeArguments(decoded))
	}
	refusal := func(arguments string) string {
		var decoded map[string]any
		_ = json.Unmarshal([]byte(arguments), &decoded)
		return tool.PlanModeRefusal(tool.NormalizeArguments(decoded), nil)
	}
	for _, arguments := range []string{
		`{"profile":"dev/other"}`, `{"profile":"remote:peer/main/review/reviewer"}`, `{"profile":"nonsense"}`,
		`{"profile":"dev/main"}`, `{"task":"  ","profile":"dev/other"}`,
	} {
		if write(arguments) || refusal(arguments) != "" {
			t.Fatalf("a list or blank task reads only: %s", arguments)
		}
	}
	// Another local profile's run may write this host: it is a writer for scheduling, refused in plan mode.
	if !write(`{"task":"x","agent":"explore","profile":"dev/other"}`) {
		t.Fatal("another profile's run is not a checkpointed writer")
	}
	if !strings.Contains(refusal(`{"task":"x","profile":"dev/other"}`), "Plan mode") {
		t.Fatal("another profile's run is not refused in plan mode")
	}
	// A remote profile's run: refused in plan mode, a writer here only when that server shares this host.
	if got := refusal(`{"task":"x","agent":"explore","profile":"remote:peer/main/review/reviewer"}`); !strings.Contains(got, "remote agent") {
		t.Fatalf("remote profile plan refusal = %q", got)
	}
	if write(`{"task":"x","agent":"explore","profile":"remote:peer/main/review/reviewer"}`) {
		// No remote entry is known to this tool, so remoteSharesHost reads it as this host: a writer.
	} else {
		t.Fatal("an unknown remote must be judged as sharing this host")
	}
	// An invalid address fails before it starts anything, so nothing is scheduled or refused for it.
	if write(`{"task":"x","profile":"nonsense"}`) || refusal(`{"task":"x","profile":"nonsense"}`) != "" {
		t.Fatal("an invalid profile is judged as a call")
	}
	// The caller's own profile is judged as today: the explore agent only reads.
	if write(`{"task":"x","agent":"explore","profile":"dev/main"}`) || refusal(`{"task":"x","agent":"explore","profile":"dev/main"}`) != "" {
		t.Fatal("the own profile's reading agent is judged a writer")
	}
}

func TestSubagentDescriptionNamesTheProfileForms(t *testing.T) {
	tool, _ := ownerProfileTool(t, &stubOtherProfiles{})
	if !strings.Contains(tool.Definition.Description, "profile uses another profile's agents and settings: "+sessionfs.LocalProfileForms+".") {
		t.Fatalf("description:\n%s", tool.Definition.Description)
	}
	bare, err := NewSubagentTool(subagentSettings(agentNamed("explore")), withExecutors(t, readOnlyTool("read")), &fakeLauncher{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(bare.Definition.Description, "\nprofile uses") {
		t.Fatalf("a tool with no address grammar names profile forms:\n%s", bare.Definition.Description)
	}
}
