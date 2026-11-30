package native

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/tools"
)

// remoteInfoTool builds profile_info over a real peer, with the given remotes usable and a local
// inspector that must not be reached; the inspector admits every caller.
func remoteInfoTool(t *testing.T, p *peer, names []string) (tools.Tool, *fakeProfileInspector) {
	t.Helper()
	inspector := &fakeProfileInspector{}
	return remoteInfoToolWith(t, p, names, inspector, inspector), inspector
}

// remoteInfoToolWith is remoteInfoTool with the inspector and the caller checker given.
func remoteInfoToolWith(t *testing.T, p *peer, names []string, inspector ProfileInspector, callers ProfileCallerChecker) tools.Tool {
	t.Helper()
	hub := remote.NewHub(func(name string) string {
		if name == "JAD_REMOTE_PEER" {
			return remoteSecret
		}
		return ""
	})
	t.Cleanup(hub.Close)
	settings := profileInfoTestSettings()
	settings.Remotes = []string{"peer"}
	tool, err := NewProfileInfoTool(settings, inspector, callers, names, p.directory(hub))
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

const remoteInfoProfile = `{"profile":"remote:peer/main/review/reviewer"}`

// An admitted remote read is the restricted result: the addressed profile and the peer's text,
// quoted and labeled as the peer's, from one request; nothing is inspected locally.
func TestProfileInfoRemoteIsTheRestrictedPeerSummary(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool, inspector := remoteInfoTool(t, p, []string{"peer"})
	execution := tools.ExecutionContext{SessionKey: "w:main\x00dev/coder"}
	v2, meta := profileV2(t, tool, remoteInfoProfile, execution)
	requireProfileError(t, "remote", v2, meta, profileDetailUnavailableCode)
	if checks := inspector.callerChecks(); len(checks) != 1 || checks[0].SessionKey != execution.SessionKey || checks[0].AgentDepth != 0 {
		t.Fatalf("caller checks %#v, want the execution's once", checks)
	}
	tokens := int64(42)
	want := renderRemoteProfileDetailUnavailable("remote:peer/main/review/reviewer", ProfileInfoText("review/reviewer", &tokens), 16384)
	if _, body := parseV2HeadAndBody(t, v2); body != want.Body {
		t.Fatalf("remote body = %q, want %q", body, want.Body)
	}
	if len(p.backend.infos) != 1 || p.backend.infos[0].Session != "main" || p.backend.infos[0].Profile != "review/reviewer" || inspector.calls() != 0 {
		t.Fatalf("peer requests %#v, inspections %d", p.backend.infos, inspector.calls())
	}
}

// The local gates refuse before any request: no remote, an unknown one, a malformed address, a
// profile the binding's globs leave out, and a sub-agent run of those.
func TestProfileInfoRemoteGatesComeBeforeTheRequest(t *testing.T) {
	p := startPeer(t, peerGrant)
	cases := []struct {
		name      string
		names     []string
		arguments string
		depth     int
		code      string
	}{
		{"no usable remote", nil, remoteInfoProfile, 0, "remote_disabled"},
		{"unknown remote", []string{"peer"}, `{"profile":"remote:other/main/review/reviewer"}`, 0, "unknown_remote"},
		{"an agent", []string{"peer"}, `{"profile":"remote:peer/main/review/reviewer/x"}`, 0, "bad_remote_reference"},
		{"malformed", []string{"peer"}, `{"profile":"remote:peer/main"}`, 0, "bad_remote_reference"},
		{"the profile: form", []string{"peer"}, `{"profile":"remote:peer/profile:main/review/reviewer"}`, 0, "bad_remote_reference"},
		{"a sub-agent run on a profile of an unknown remote", []string{"peer"}, `{"profile":"remote:other/main/review/reviewer","subagent":"sub_0123abcd"}`, 1, "unknown_remote"},
		{"a sub-agent run on a malformed remote profile", []string{"peer"}, `{"profile":"remote:peer/main","subagent":"sub_0123abcd"}`, 0, "bad_remote_reference"},
	}
	for _, c := range cases {
		tool, inspector := remoteInfoTool(t, p, c.names)
		v2, meta := profileV2(t, tool, c.arguments, tools.ExecutionContext{AgentDepth: c.depth})
		requireProfileError(t, c.name, v2, meta, c.code)
		if inspector.calls() != 0 {
			t.Fatalf("%s was inspected locally", c.name)
		}
	}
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
	tool, _ := remoteInfoTool(t, p, []string{"peer"})
	v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{})
	requireProfileError(t, "narrowed", v2, meta, "remote_not_allowed")
	if len(p.backend.infos) != 0 {
		t.Fatalf("a refused call reached the peer: %#v", p.backend.infos)
	}
}

// A refused or failed read is an error with its class, never a summary and never the peer's own
// text; the request counts the hop it makes.
func TestProfileInfoRemoteFailuresAreClassesNotSummaries(t *testing.T) {
	hop := startPeerWith(t, peerGrant, func(o *remoteapi.Options) { o.MaxHops = 1 }, 0)
	tool, _ := remoteInfoTool(t, hop, []string{"peer"})
	if v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{}); meta.Code != profileDetailUnavailableCode {
		t.Fatalf("a first hop = %s", v2)
	}
	v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{RemoteHops: 1})
	requireProfileError(t, "second hop", v2, meta, "remote_hop_limit")
	if len(hop.backend.infos) != 1 {
		t.Fatalf("peer requests %#v", hop.backend.infos)
	}
	closed := startPeer(t, `"profiles":["*/*/*"],"actions":["message"]`)
	tool, _ = remoteInfoTool(t, closed, []string{"peer"})
	v2, meta = profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{})
	requireProfileError(t, "forbidden", v2, meta, "remote_forbidden")
	requireNoText(t, "forbidden", v2, "answered", "context tokens", remoteSecret)
	unreachable := (&profileInfoTool{}).remoteFailed("peer", os.ErrDeadlineExceeded)
	if unreachable.Error != "remote_unreachable" || !unreachable.Retry || strings.Contains(unreachable.Msg, "deadline") {
		t.Fatalf("unreachable = %+v", unreachable)
	}
	unavailable := (&profileInfoTool{}).remoteUnavailable("peer", os.ErrPermission)
	if unavailable.Error != "remote_unavailable" || !unavailable.Retry || strings.Contains(unavailable.Msg, "permission") {
		t.Fatalf("unavailable = %+v", unavailable)
	}
}

// The caller is admitted before any remote binding is consulted: a caller the checker refuses and
// a tool without a checker never reach an admitted peer, nor inspect a local profile, and no
// answer tells the checker's own text. A sub-agent is checked like any caller.
func TestProfileInfoRemoteAdmitsTheCallerFirst(t *testing.T) {
	p := startPeer(t, peerGrant)
	cases := []struct {
		name      string
		names     []string
		callerErr error
		code      string
	}{
		{"no caller", []string{"peer"}, &ProfileInspectionError{Class: ProfileInspectionNoCaller}, "profile_caller_unknown"},
		{"no caller without remotes", nil, &ProfileInspectionError{Class: ProfileInspectionNoCaller}, "profile_caller_unknown"},
		{"a failed check", []string{"peer"}, errors.New("checker secret /host/path"), "profile_unavailable"},
	}
	for _, c := range cases {
		inspector := &fakeProfileInspector{callerErr: c.callerErr}
		tool := remoteInfoToolWith(t, p, c.names, inspector, inspector)
		v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{SessionKey: "w:ghost\x00dev/coder"})
		requireProfileError(t, c.name, v2, meta, c.code)
		requireNoText(t, c.name, v2, "secret", "/host/path", "ghost", remoteSecret)
		if len(inspector.callerChecks()) != 1 || inspector.calls() != 0 {
			t.Fatalf("%s: caller checks %d, inspections %d", c.name, len(inspector.callerChecks()), inspector.calls())
		}
	}
	inspector := &fakeProfileInspector{}
	tool := remoteInfoToolWith(t, p, []string{"peer"}, inspector, nil)
	v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{SessionKey: "w:main\x00dev/coder"})
	requireProfileError(t, "no checker", v2, meta, "profile_unavailable")
	if inspector.calls() != 0 {
		t.Fatal("a tool without a checker inspected locally")
	}
	if len(p.backend.infos) != 0 {
		t.Fatalf("a refused caller reached the peer: %#v", p.backend.infos)
	}
}

// A sub-agent is admitted as any caller is: its remote profile read is checked once and reads the
// peer's summary.
func TestProfileInfoRemoteReadsForASubagent(t *testing.T) {
	p := startPeer(t, peerGrant)
	tool, inspector := remoteInfoTool(t, p, []string{"peer"})
	v2, meta := profileV2(t, tool, remoteInfoProfile, tools.ExecutionContext{SessionKey: "w:main\x00dev/coder", AgentDepth: 1, ProcessOwner: "sub_0123abcd"})
	requireProfileError(t, "a sub-agent", v2, meta, profileDetailUnavailableCode)
	if len(inspector.callerChecks()) != 1 || inspector.calls() != 0 || len(p.backend.infos) != 1 {
		t.Fatalf("checks %d, inspections %d, peer requests %d", len(inspector.callerChecks()), inspector.calls(), len(p.backend.infos))
	}
}

// A sub-agent run named on a remote profile passes the caller and remote gates, then is one request
// for the peer's summary of that run, shown as the peer's own text with the profile and run id
// quoted; nothing is inspected locally. A caller that cannot be established gets no request.
func TestProfileInfoRemoteSubagentIsThePeersSummaryFromOneRequest(t *testing.T) {
	p := startPeer(t, peerGrant)
	p.backend.runInfo = "subagent id: \"sub_0123abcd\"\nstatus: \"done\""
	tool, inspector := remoteInfoTool(t, p, []string{"peer"})
	v2, meta := profileV2(t, tool, `{"profile":"remote:peer/main/review/reviewer","subagent":"sub_0123abcd"}`, tools.ExecutionContext{SessionKey: "w:main\x00dev/coder"})
	requireProfileError(t, "remote subagent", v2, meta, profileDetailUnavailableCode)
	_, body := parseV2HeadAndBody(t, v2)
	if want := renderRemoteSubagentSummary("remote:peer/main/review/reviewer", "sub_0123abcd", p.backend.runInfo, 16384).Body; body != want {
		t.Fatalf("body = %q, want %q", body, want)
	}
	if !strings.Contains(body, "untrusted") || !strings.Contains(body, `status: \"done\"`) {
		t.Fatalf("the peer's text is labeled and quoted: %q", body)
	}
	if len(inspector.callerChecks()) != 1 || inspector.calls() != 0 || len(inspector.subagentRequests) != 0 || len(p.backend.infos) != 0 {
		t.Fatalf("checks %d, inspections %d/%d, profile requests %d", len(inspector.callerChecks()), inspector.calls(), len(inspector.subagentRequests), len(p.backend.infos))
	}
	if len(p.backend.runInfos) != 1 || p.backend.runInfos[0].ID != "sub_0123abcd" || p.backend.runInfos[0].Session != "main" || p.backend.runInfos[0].Profile != "review/reviewer" {
		t.Fatalf("peer run requests %#v", p.backend.runInfos)
	}
	// A remote run id goes to the peer as written.
	if _, meta := profileV2(t, tool, `{"profile":"remote:peer/main/review/reviewer","subagent":"rr_0123456789abcdef"}`, tools.ExecutionContext{}); meta.Code != profileDetailUnavailableCode {
		t.Fatalf("meta = %+v", meta)
	}
	if got := p.backend.runInfos[len(p.backend.runInfos)-1].ID; got != "rr_0123456789abcdef" {
		t.Fatalf("remote run id sent as %q", got)
	}
	refused := &fakeProfileInspector{callerErr: &ProfileInspectionError{Class: ProfileInspectionNoCaller}}
	tool = remoteInfoToolWith(t, p, []string{"peer"}, refused, refused)
	v2, meta = profileV2(t, tool, `{"profile":"remote:peer/main/review/reviewer","subagent":"sub_0123abcd"}`, tools.ExecutionContext{SessionKey: "w:ghost\x00dev/coder"})
	requireProfileError(t, "no caller", v2, meta, "profile_caller_unknown")
}
