package native

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
)

// profileListCaller is the session key of the calling run in these tests.
const profileListCaller = "demo\x00dev/coder"

// fakeProfileLister records every listing and answers the configured result.
type fakeProfileLister struct {
	mu         sync.Mutex
	sessions   []string
	executions []tools.ExecutionContext
	result     ProfileListResult
	err        error
}

func (f *fakeProfileLister) ListProfiles(_ context.Context, execution tools.ExecutionContext, session string) (ProfileListResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = append(f.sessions, session)
	f.executions = append(f.executions, execution)
	return f.result, f.err
}

func (f *fakeProfileLister) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sessions)
}

// threeProfiles is a session with one profile per interesting status.
func threeProfiles() ProfileListResult {
	return ProfileListResult{Session: "main", Workspace: "app", Profiles: []ProfileListEntry{
		{Profile: "dev/coder", Status: "running"},
		{Profile: "review/security", Status: "done"},
		{Profile: "review/style"},
	}}
}

func newProfileListTestTool(t *testing.T, lister ProfileLister, callers ProfileCallerChecker) tools.Tool {
	t.Helper()
	tool, err := NewProfileListTool(lister, callers, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func profileListCall(t *testing.T, tool tools.Tool, arguments string) (map[string]any, string, tools.ToolMeta) {
	t.Helper()
	v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{SessionKey: profileListCaller})
	head, body := parseV2HeadAndBody(t, v2)
	return head, body, meta
}

// The sample manifest is the tool's definition, within the description budget, in agent-only
// wording and naming no setting path.
func TestProfileListManifestMatchesTheToolAndTheBudget(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "extension", "profile_list.json"))
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("manifest: %v, %d tools", err, len(document.Tools))
	}
	tool := newProfileListTestTool(t, nil, nil)
	manifest := document.Tools[0]
	if manifest.ID != extensionProfileListToolID || manifest.Source != "extension" || manifest.Name != "profile_list" || manifest.Description != tool.Definition.Description || manifest.Description != profileListDescription {
		t.Fatalf("manifest %+v differs from the tool definition %+v", manifest, tool.Definition)
	}
	if same, err := sameJSON(manifest.InputSchema, profileListInputSchema); err != nil || !same {
		t.Fatalf("manifest inputSchema differs from the in-code schema (err %v)", err)
	}
	if n := len(profileListDescription); n > toolDescriptionMaxBytes {
		t.Errorf("description is %d bytes, budget %d", n, toolDescriptionMaxBytes)
	}
	var root any
	if err := json.Unmarshal(profileListInputSchema, &root); err != nil {
		t.Fatal(err)
	}
	descriptions := schemaDescriptions(root, "inputSchema")
	for where, text := range descriptions {
		if n := len(text); n > parameterDescriptionMaxBytes {
			t.Errorf("%s is %d bytes, budget %d", where, n, parameterDescriptionMaxBytes)
		}
	}
	all := profileListDescription
	for _, text := range descriptions {
		all += "\n" + text
	}
	if found := configPathPattern.FindAllString(all, -1); len(found) > 0 {
		t.Errorf("text names setting paths %v", found)
	}
	for _, word := range []string{"user", "human", "operator"} {
		if strings.Contains(strings.ToLower(all), word) {
			t.Errorf("text is not agent-only: %q", word)
		}
	}
	for _, status := range []string{"queued", "running", "done", "failed", "timed_out", "stopped", "lost"} {
		if !strings.Contains(profileListDescription, status) || !KnownProfileStatus(status) {
			t.Errorf("status %q is not in the description or not a known status", status)
		}
	}
	var properties map[string]json.RawMessage
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Additional *bool                      `json:"additionalProperties"`
	}
	if err := json.Unmarshal(profileListInputSchema, &schema); err != nil {
		t.Fatal(err)
	}
	properties = schema.Properties
	if len(properties) != 2 || properties["session"] == nil || properties["filter"] == nil || schema.Additional == nil || *schema.Additional {
		t.Fatalf("schema takes %v, want session and filter only", properties)
	}
	if !tool.ReadOnly || tool.IgnoredArguments == nil || tool.NormalizeArguments == nil {
		t.Fatalf("tool = %+v", tool)
	}
}

// The listing is bound to the caller's execution, and an omitted, blank or padded session is
// what the lister gets after trimming: an empty session is the caller's own.
func TestProfileListPassesTheSessionAndTheCallersExecution(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	tool := newProfileListTestTool(t, lister, nil)
	for arguments, want := range map[string]string{
		`{}`:                      "",
		`{"session":""}`:          "",
		`{"session":"   "}`:       "",
		`{"session":" main "}`:    "main",
		`{"session":"app/main"}`:  "app/main",
		`{"session":"a.b-c/s_1"}`: "a.b-c/s_1",
	} {
		lister.sessions, lister.executions = nil, nil
		_, _, meta := profileListCall(t, tool, arguments)
		if !meta.OK || len(lister.sessions) != 1 || lister.sessions[0] != want {
			t.Fatalf("%s: ok %v, sessions %q, want %q", arguments, meta.OK, lister.sessions, want)
		}
		if got := lister.executions[0]; got.SessionKey != profileListCaller || got.AgentDepth != 0 {
			t.Fatalf("%s: execution %+v", arguments, got)
		}
	}
	execution := tools.ExecutionContext{SessionKey: "demo\x00dev/coder", AgentDepth: 2, RemoteHops: 1}
	lister.executions = nil
	if _, meta := profileV2(t, tool, `{}`, execution); !meta.OK || lister.executions[0].AgentDepth != 2 || lister.executions[0].RemoteHops != 1 {
		t.Fatalf("a sub-agent caller's execution was not passed on: %+v", lister.executions)
	}
}

// A session that is none of the forms, a session or filter that is not of the right type and a
// filter that does not compile are refused before the lister (or any caller check) is reached.
func TestProfileListRefusesBeforeListing(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	callers := &fakeProfileInspector{}
	tool := newProfileListTestTool(t, lister, callers)
	for arguments, code := range map[string]string{
		`{"session":"local:app/main"}`:        "invalid_session",
		`{"session":"app:main"}`:              "invalid_session",
		`{"session":"a/b/c"}`:                 "invalid_session",
		`{"session":"app/main/dev/coder"}`:    "invalid_session",
		`{"session":"app/"}`:                  "invalid_session",
		`{"session":"/main"}`:                 "invalid_session",
		`{"session":"-main"}`:                 "invalid_session",
		`{"session":"ma in"}`:                 "invalid_session",
		`{"session":5}`:                       "validation_failed",
		`{"session":null}`:                    "validation_failed",
		`{"filter":"dev"}`:                    "validation_failed",
		`{"filter":null}`:                     "validation_failed",
		`{"filter":[5]}`:                      "validation_failed",
		`{"filter":[""]}`:                     "invalid_filter",
		`{"filter":["  "]}`:                   "invalid_filter",
		`{"filter":["dev","!"]}`:              "invalid_filter",
		`{"filter":["a&&b"]}`:                 "invalid_filter",
		`{"filter":["a&"]}`:                   "invalid_filter",
		`{"session":"local:x","filter":[""]}`: "invalid_filter",
	} {
		v2, meta := profileV2(t, tool, arguments, tools.ExecutionContext{SessionKey: profileListCaller})
		requireProfileError(t, arguments, v2, meta, code)
	}
	for _, direct := range []map[string]any{{"session": 5}, {"session": nil}, {"session": []any{"x"}}} {
		res, err := tool.ExecuteResult(context.Background(), direct, tools.ExecutionContext{SessionKey: profileListCaller})
		if err != nil || res.Meta.OK || res.Error != "invalid_input" {
			t.Fatalf("direct %v: %+v, %v", direct, res, err)
		}
	}
	for _, direct := range []map[string]any{{"filter": "dev"}, {"filter": nil}, {"filter": []any{5}}, {"filter": []string{" "}}, {"filter": []any{}, "session": "app:x"}} {
		res, err := tool.ExecuteResult(context.Background(), direct, tools.ExecutionContext{SessionKey: profileListCaller})
		want := "invalid_filter"
		if _, bad := direct["session"]; bad {
			want = "invalid_session"
		}
		if err != nil || res.Meta.OK || res.Error != want {
			t.Fatalf("direct %v: %+v, %v; want %s", direct, res, err, want)
		}
	}
	if lister.calls() != 0 || len(callers.callerChecks()) != 0 {
		t.Fatalf("a refused call listed %d times and checked its caller %d times", lister.calls(), len(callers.callerChecks()))
	}
}

// The result is labelled lines, every text quoted, with each profile's status from the seven run
// states or null; the head counts what is shown.
func TestProfileListRendersTheProfilesAndTheirStatus(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	tool := newProfileListTestTool(t, lister, nil)
	head, body, meta := profileListCall(t, tool, `{}`)
	want := "session: \"main\"\nworkspace: \"app\"\n" +
		"\"dev/coder\" | status: \"running\"\n" +
		"\"review/security\" | status: \"done\"\n" +
		"\"review/style\" | status: null"
	if !meta.OK || body != want {
		t.Fatalf("body = %q\nwant %q (meta %+v)", body, want, meta)
	}
	if head["count"] != float64(3) || head["total"] != nil || len(head) != 1 {
		t.Fatalf("head = %v, want count 3 only", head)
	}
	for _, status := range []string{"queued", "running", "done", "failed", "timed_out", "stopped", "lost"} {
		lister.result = ProfileListResult{Session: "main", Workspace: "app", Profiles: []ProfileListEntry{{Profile: "dev/coder", Status: status}}}
		_, body, meta := profileListCall(t, tool, `{}`)
		if !meta.OK || !strings.Contains(body, `"dev/coder" | status: "`+status+`"`) {
			t.Fatalf("status %s: %q", status, body)
		}
	}
	// A status that is none of the seven is null: nothing a source invents reaches the output.
	lister.result = ProfileListResult{Session: "main", Workspace: "app", Profiles: []ProfileListEntry{
		{Profile: "dev/coder", Status: "paused"}, {Profile: "dev/x", Status: "running\nstatus: \"done\""}, {Profile: "dev/y", Status: "RUNNING"},
	}}
	_, body, _ = profileListCall(t, tool, `{}`)
	if strings.Count(body, "| status: null") != 3 || strings.Contains(body, "paused") || strings.Contains(body, "RUNNING") || strings.Count(body, "\n") != 4 {
		t.Fatalf("unknown statuses: %q", body)
	}
}

// A session with no profile and a filter that keeps none are notes, not empty bodies.
func TestProfileListEmptyResults(t *testing.T) {
	lister := &fakeProfileLister{result: ProfileListResult{Session: "main", Workspace: "app"}}
	tool := newProfileListTestTool(t, lister, nil)
	head, body, meta := profileListCall(t, tool, `{}`)
	if !meta.OK || body != "session: \"main\"\nworkspace: \"app\"\n(no profiles)" || head["count"] != nil {
		t.Fatalf("no profiles: %v %q", head, body)
	}
	if _, body, _ := profileListCall(t, tool, `{"filter":["running"]}`); !strings.HasSuffix(body, "(no profiles)") {
		t.Fatalf("a filter over no profiles: %q", body)
	}
	lister.result = threeProfiles()
	head, body, meta = profileListCall(t, tool, `{"filter":["nothing"]}`)
	if !meta.OK || !strings.HasSuffix(body, "workspace: \"app\"\n(no matching profiles)") || head["count"] != nil || head["total"] != float64(3) {
		t.Fatalf("no match: %v %q", head, body)
	}
}

// The filter is the shared engine over the profile ID and the shown status: every operator, its
// precedence, the escapes, case-insensitivity and null as a status.
func TestProfileListFilterOperators(t *testing.T) {
	lister := &fakeProfileLister{result: ProfileListResult{Session: "main", Workspace: "app", Profiles: []ProfileListEntry{
		{Profile: "dev/coder", Status: "running"},
		{Profile: "review/security", Status: "done"},
		{Profile: "review/style", Status: "failed"},
		{Profile: "ops/night-1", Status: "queued"},
		{Profile: "ops/night_2"},
	}}}
	tool := newProfileListTestTool(t, lister, nil)
	for _, c := range []struct {
		filter string
		want   []string
	}{
		{`[]`, []string{"dev/coder", "review/security", "review/style", "ops/night-1", "ops/night_2"}},
		{`["review"]`, []string{"review/security", "review/style"}},
		{`["REVIEW/Sec"]`, []string{"review/security"}},
		{`["running"]`, []string{"dev/coder"}},
		{`["done","queued"]`, []string{"review/security", "ops/night-1"}},
		{`["review&failed"]`, []string{"review/style"}},
		{`["review&!failed"]`, []string{"review/security"}},
		{`["!review"]`, []string{"dev/coder", "ops/night-1", "ops/night_2"}},
		{`["!review&!ops"]`, []string{"dev/coder"}},
		{`["review/*"]`, []string{"review/security", "review/style"}},
		{`["*/s?yle"]`, []string{"review/style"}},
		{`["dev/*&running"]`, []string{"dev/coder"}},
		{`["dev&done","ops&!queued"]`, []string{"ops/night_2"}},
		{`["null"]`, []string{"ops/night_2"}},
		{`["!null&ops"]`, []string{"ops/night-1"}},
		{`["done"]`, []string{"review/security"}},
		{`["done*"]`, []string{"review/security"}},
		{`["dev/c?der"]`, []string{"dev/coder"}},
		{`["\\*"]`, nil},
		{`["night-?"]`, nil},
		{`["ops/night-?"]`, []string{"ops/night-1"}},
		{`["*night-?"]`, []string{"ops/night-1"}},
		{`["\\!review"]`, nil},
		{`[" review/style "]`, []string{"review/style"}},
	} {
		_, body, meta := profileListCall(t, tool, `{"filter":`+c.filter+`}`)
		if !meta.OK {
			t.Fatalf("%s: %q", c.filter, body)
		}
		var got []string
		for _, line := range strings.Split(body, "\n")[2:] {
			if profile, _, found := strings.Cut(line, " | "); found {
				got = append(got, strings.Trim(profile, `"`))
			}
		}
		if !slices.Equal(got, c.want) && (len(got) != 0 || len(c.want) != 0) {
			t.Errorf("filter %s kept %v, want %v", c.filter, got, c.want)
		}
	}
	// A pipe is no operator: the element is a substring nobody contains.
	if _, body, _ := profileListCall(t, tool, `{"filter":["dev|ops"]}`); !strings.HasSuffix(body, "(no matching profiles)") {
		t.Fatalf("a pipe is literal: %q", body)
	}
}

// A key the call does not take is ignored, not refused: the catalog names what it stripped and a
// direct call names its own extra keys, on a successful result only.
func TestProfileListIgnoresUnknownKeys(t *testing.T) {
	lister := &fakeProfileLister{result: threeProfiles()}
	tool := newProfileListTestTool(t, lister, nil)
	for arguments, ignored := range map[string]string{
		`{"profile":"dev/coder"}`:                `["profile"]`,
		`{"filters":["dev"],"limit":2}`:          `["filters","limit"]`,
		`{"session":"","cursor":"x"}`:            `["cursor"]`,
		`{"session":"app/main","subagent":"x"}`:  `["subagent"]`,
		`{"filter":["dev"],"workspace":"other"}`: `["workspace"]`,
	} {
		head, _, meta := profileListCall(t, tool, arguments)
		got, _ := json.Marshal(head["ignored"])
		if !meta.OK || string(got) != ignored {
			t.Fatalf("%s: ignored %s, ok %v", arguments, got, meta.OK)
		}
	}
	lister.sessions = nil
	profileListCall(t, tool, `{"session":"app/main","subagent":"x"}`)
	if !slices.Equal(lister.sessions, []string{"app/main"}) {
		t.Fatalf("an ignored key changed the session: %q", lister.sessions)
	}
	direct, err := tool.ExecuteResult(context.Background(), map[string]any{"session": "", "limit": 3, "cursor": "x"}, tools.ExecutionContext{SessionKey: profileListCaller})
	if err != nil || !direct.Meta.OK || len(direct.Head) != 2 || direct.Head[1].Key != "ignored" || !slices.Equal(direct.Head[1].Value.([]string), []string{"cursor", "limit"}) {
		t.Fatalf("direct = %+v, %v", direct, err)
	}
	if plain, err := tool.ExecuteResult(context.Background(), map[string]any{"filter": []any{"dev"}}, tools.ExecutionContext{SessionKey: profileListCaller}); err != nil || tools.HasHeadKey(plain.Head, "ignored") {
		t.Fatalf("a call with no extra key names ignored: %+v, %v", plain, err)
	}
	v2, meta := profileV2(t, tool, `{"session":"a:b","limit":1}`, tools.ExecutionContext{})
	requireProfileError(t, "an error with an ignored key", v2, meta, "invalid_session")
}

// Each failure class of the lister is one answer with no text of the cause.
func TestProfileListAnswersEachListerFailure(t *testing.T) {
	for _, c := range []struct {
		err  error
		code string
	}{
		{&ProfileListError{Class: ProfileListInvalidSession}, "invalid_session"},
		{&ProfileListError{Class: ProfileListNoCaller}, "profile_caller_unknown"},
		{&ProfileListError{Class: ProfileListNotFound}, "session_not_found"},
		{&ProfileListError{Class: ProfileListUnavailable}, "profile_unavailable"},
		{&ProfileListError{Class: "other"}, "profile_unavailable"},
		{errors.New("open /secret/path: boom"), "profile_unavailable"},
	} {
		tool := newProfileListTestTool(t, &fakeProfileLister{err: c.err}, nil)
		v2, meta := profileV2(t, tool, `{"session":"app/main"}`, tools.ExecutionContext{SessionKey: profileListCaller})
		requireProfileError(t, c.err.Error(), v2, meta, c.code)
		requireNoText(t, c.code, v2, "/secret", "boom")
	}
	if v2, meta := profileV2(t, newProfileListTestTool(t, nil, nil), `{}`, tools.ExecutionContext{}); meta.OK {
		t.Fatalf("no lister: %s", v2)
	} else {
		requireProfileError(t, "no lister", v2, meta, "profile_unavailable")
	}
	notFound := newProfileListTestTool(t, &fakeProfileLister{err: &ProfileListError{Class: ProfileListNotFound}}, nil)
	if _, meta := profileV2(t, notFound, `{}`, tools.ExecutionContext{}); meta.Status != tools.StatusNotFound {
		t.Fatalf("not found status = %s", meta.Status)
	}
}

// The tool's own schema takes session and filter as the manifest says: a filter array of strings.
func TestProfileListSchemaValidates(t *testing.T) {
	tool := newProfileListTestTool(t, &fakeProfileLister{}, nil)
	for _, valid := range []string{`{}`, `{"session":"main"}`, `{"session":""}`, `{"filter":[]}`, `{"filter":["a","b"]}`} {
		if issues, err := tool.Validator.Validate([]byte(valid)); err != nil || len(issues) != 0 {
			t.Errorf("%s: %v %v", valid, issues, err)
		}
	}
	for _, invalid := range []string{`{"session":1}`, `{"session":null}`, `{"filter":"a"}`, `{"filter":[1]}`, `{"filter":null}`, `{"extra":1}`, `[]`} {
		if issues, err := tool.Validator.Validate([]byte(invalid)); err != nil || len(issues) == 0 {
			t.Errorf("%s validated", invalid)
		}
	}
}

// ---- remote sessions ----

func remoteListTool(t *testing.T, p *peer, names []string, callers ProfileCallerChecker) tools.Tool {
	t.Helper()
	hub := remote.NewHub(func(name string) string {
		if name == "JAD_REMOTE_PEER" {
			return remoteSecret
		}
		return ""
	})
	t.Cleanup(hub.Close)
	tool, err := NewProfileListTool(&fakeProfileLister{}, callers, names, p.directory(hub))
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

// A remote session is read on its peer with one request for the binding's workspace and session;
// the peer's names and statuses are shown labelled and quoted, from the remote: header.
func TestProfileListRemoteShowsThePeersProfilesAndStatuses(t *testing.T) {
	p := startPeer(t, peerGrant)
	p.backend.profileNames = []string{"review/reviewer", "dev/coder", "ops/night"}
	p.backend.profileStatuses = map[string]string{"review/reviewer": "running", "dev/coder": "timed_out", "ops/night": "lost"}
	callers := &fakeProfileInspector{}
	tool := remoteListTool(t, p, []string{"peer"}, callers)
	execution := tools.ExecutionContext{SessionKey: profileListCaller}
	v2, meta := profileV2(t, tool, `{"session":"remote:peer/main"}`, execution)
	head, body := parseV2HeadAndBody(t, v2)
	want := "session: \"main\"\nremote: \"peer\"\n" +
		"\"review/reviewer\" | status: \"running\"\n" +
		"\"dev/coder\" | status: \"timed_out\"\n" +
		"\"ops/night\" | status: \"lost\""
	if !meta.OK || body != want || head["count"] != float64(3) {
		t.Fatalf("remote list: %s", v2)
	}
	if got := p.backend.profileLists; !slices.Equal(got, []string{"main"}) {
		t.Fatalf("the peer was asked for %q, want its session main once", got)
	}
	if checks := callers.callerChecks(); len(checks) != 1 || checks[0].SessionKey != profileListCaller {
		t.Fatalf("caller checks %#v, want the execution's once", checks)
	}
	_, body, _ = parseV2Of(t, tool, `{"session":"remote:peer/main","filter":["timed_out|x","review&running"]}`, execution)
	if !strings.Contains(body, "review/reviewer") || strings.Contains(body, "dev/coder") {
		t.Fatalf("remote filter: %q", body)
	}
	_, body, _ = parseV2Of(t, tool, `{"session":"remote:peer/main","filter":["!running"]}`, execution)
	if strings.Contains(body, "review/reviewer") || !strings.Contains(body, "dev/coder") {
		t.Fatalf("remote negated filter: %q", body)
	}
}

func parseV2Of(t *testing.T, tool tools.Tool, arguments string, execution tools.ExecutionContext) (map[string]any, string, tools.ToolMeta) {
	t.Helper()
	v2, meta := profileV2(t, tool, arguments, execution)
	head, body := parseV2HeadAndBody(t, v2)
	return head, body, meta
}

// A peer that reports no statuses (an older one) gives null for each profile, and a status or a
// name it makes up never reaches the output: not a status of the seven, not a plain profile ID.
func TestProfileListRemoteDistrustsThePeer(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool := remoteListTool(t, p, []string{"peer"}, &fakeProfileInspector{})
	execution := tools.ExecutionContext{SessionKey: profileListCaller}
	_, body, meta := parseV2Of(t, tool, `{"session":"remote:peer/main"}`, execution)
	if !meta.OK || !strings.HasSuffix(body, "\"review/reviewer\" | status: null") {
		t.Fatalf("a peer with no statuses: %q", body)
	}
	p.backend.profileNames = []string{"review/reviewer", "bad name/x", "../x/y", "a/b/c", "dev/coder", "dev/coder", "x"}
	p.backend.profileStatuses = map[string]string{"review/reviewer": "running\nstatus: \"done\"", "dev/coder": "done", "x": "running"}
	_, body, meta = parseV2Of(t, tool, `{"session":"remote:peer/main"}`, execution)
	want := "session: \"main\"\nremote: \"peer\"\n\"review/reviewer\" | status: null\n\"dev/coder\" | status: \"done\""
	if !meta.OK || body != want {
		t.Fatalf("an untrusted peer: %q\nwant %q", body, want)
	}
	// What the filter matches is what is shown: a status the peer made up matches nothing.
	_, body, _ = parseV2Of(t, tool, `{"session":"remote:peer/main","filter":["running"]}`, execution)
	if !strings.HasSuffix(body, "(no matching profiles)") {
		t.Fatalf("an invented status matched a filter: %q", body)
	}
}

// The binding's profiles globs leave profiles out, and a session of which none is left is the
// same answer as a session the peer does not have.
func TestProfileListRemoteHonorsTheBindingsProfileGlobs(t *testing.T) {
	p := startPeer(t, peerGrant)
	p.backend.profileNames = []string{"review/reviewer", "dev/coder"}
	entry, err := os.ReadFile(filepath.Join(p.dir, "peer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	_ = json.Unmarshal(entry, &file)
	file["remote"].(map[string]any)["profiles"] = []string{"dev/*"}
	narrowed, _ := json.Marshal(file)
	if err := os.WriteFile(filepath.Join(p.dir, "peer.json"), narrowed, 0o600); err != nil {
		t.Fatal(err)
	}
	tool := remoteListTool(t, p, []string{"peer"}, &fakeProfileInspector{})
	execution := tools.ExecutionContext{SessionKey: profileListCaller}
	_, body, meta := parseV2Of(t, tool, `{"session":"remote:peer/main"}`, execution)
	if !meta.OK || strings.Contains(body, "review/reviewer") || !strings.Contains(body, "dev/coder") {
		t.Fatalf("narrowed list: %q", body)
	}
	p.backend.profileNames = []string{"review/reviewer"}
	v2, meta := profileV2(t, tool, `{"session":"remote:peer/main"}`, execution)
	requireProfileError(t, "all left out", v2, meta, "session_not_found")
	if meta.Status != tools.StatusNotFound {
		t.Fatalf("status = %s", meta.Status)
	}
}

// The local gates refuse before any request: no caller, no usable remote, an unknown one and a
// malformed address.
func TestProfileListRemoteGatesComeBeforeTheRequest(t *testing.T) {
	p := startPeer(t, peerGrant)
	execution := tools.ExecutionContext{SessionKey: profileListCaller}
	cases := []struct {
		name      string
		names     []string
		callers   ProfileCallerChecker
		arguments string
		code      string
	}{
		{"no usable remote", nil, &fakeProfileInspector{}, `{"session":"remote:peer/main"}`, "remote_disabled"},
		{"unknown remote", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:other/main"}`, "unknown_remote"},
		{"no binding", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:/main"}`, "invalid_session"},
		{"no session", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:peer"}`, "invalid_session"},
		{"empty session", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:peer/"}`, "invalid_session"},
		{"a profile", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:peer/main/review/reviewer"}`, "invalid_session"},
		{"a workspace form", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:peer/w:main"}`, "invalid_session"},
		{"a bad session", []string{"peer"}, &fakeProfileInspector{}, `{"session":"remote:peer/-x"}`, "invalid_session"},
		{"no caller checker", []string{"peer"}, nil, `{"session":"remote:peer/main"}`, "profile_unavailable"},
		{"caller refused", []string{"peer"}, &fakeProfileInspector{callerErr: &ProfileInspectionError{Class: ProfileInspectionNoCaller}}, `{"session":"remote:peer/main"}`, "profile_caller_unknown"},
		{"caller check failed", []string{"peer"}, &fakeProfileInspector{callerErr: errors.New("boom /secret")}, `{"session":"remote:peer/main"}`, "profile_unavailable"},
	}
	for _, c := range cases {
		tool := remoteListTool(t, p, c.names, c.callers)
		v2, meta := profileV2(t, tool, c.arguments, execution)
		requireProfileError(t, c.name, v2, meta, c.code)
		requireNoText(t, c.name, v2, "/secret", "boom")
	}
	if len(p.backend.profileLists) != 0 {
		t.Fatalf("a refused call reached the peer: %v", p.backend.profileLists)
	}
	// An unknown remote names the ones that are available.
	tool := remoteListTool(t, p, []string{"peer"}, &fakeProfileInspector{})
	v2, _ := profileV2(t, tool, `{"session":"remote:other/main"}`, execution)
	if !strings.Contains(v2, "one_of") || !strings.Contains(v2, "peer") {
		t.Fatalf("unknown_remote does not name the available remotes: %s", v2)
	}
}

// A refused or failed read is an error with its class, never the peer's own text; the request
// counts the hop it makes, and a session the peer shows the token no profile of is the peer's no_session.
func TestProfileListRemoteFailuresAreClasses(t *testing.T) {
	execution := tools.ExecutionContext{SessionKey: profileListCaller}
	hop := startPeerWith(t, peerGrant, func(o *remoteapi.Options) { o.MaxHops = 1 }, 0)
	tool := remoteListTool(t, hop, []string{"peer"}, &fakeProfileInspector{})
	if v2, meta := profileV2(t, tool, `{"session":"remote:peer/main"}`, execution); !meta.OK {
		t.Fatalf("a first hop = %s", v2)
	}
	execution.RemoteHops = 1
	v2, meta := profileV2(t, tool, `{"session":"remote:peer/main"}`, execution)
	requireProfileError(t, "second hop", v2, meta, "remote_hop_limit")

	execution.RemoteHops = 0
	wrongAction := startPeer(t, `"profiles":["*/*/*"],"actions":["status"]`)
	v2, meta = profileV2(t, remoteListTool(t, wrongAction, []string{"peer"}, &fakeProfileInspector{}), `{"session":"remote:peer/main"}`, execution)
	requireProfileError(t, "token without the action", v2, meta, "remote_forbidden")

	onlyProfile := startPeer(t, `"profiles":["*/review/*"],"actions":["profile"]`)
	onlyProfile.backend.profileNames = []string{"review/reviewer", "dev/coder"}
	_, body, meta := parseV2Of(t, remoteListTool(t, onlyProfile, []string{"peer"}, &fakeProfileInspector{}), `{"session":"remote:peer/main"}`, execution)
	if !meta.OK || strings.Contains(body, "dev/coder") || !strings.Contains(body, "review/reviewer") {
		t.Fatalf("a profile-action token sees its own profiles: %q", body)
	}

	missing := startPeer(t, peerGrant)
	missing.backend.profileNames = []string{}
	v2, meta = profileV2(t, remoteListTool(t, missing, []string{"peer"}, &fakeProfileInspector{}), `{"session":"remote:peer/main"}`, execution)
	requireProfileError(t, "no profile visible", v2, meta, "remote_no_session")
	requireNoText(t, "peer text", v2, "that session does not exist on this server")

	down := startPeer(t, peerGrant)
	down.server.Close()
	v2, meta = profileV2(t, remoteListTool(t, down, []string{"peer"}, &fakeProfileInspector{}), `{"session":"remote:peer/main"}`, execution)
	if head := requireProfileError(t, "unreachable", v2, meta, "remote_unreachable"); head["retry"] != true {
		t.Fatalf("an unreachable remote is retryable: %s", v2)
	}
}
