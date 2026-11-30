package native

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remote"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

const remoteSecret = "JADREMOTE_secret_0123456789abcdef0123456789"

// peerWorkspace is the one workspace the fake peer serves; every binding names it and the peer's
// backend takes it off a session again, so the tests keep writing the bare session.
const peerWorkspace = "w"

func peerBare(session string) string { return strings.TrimPrefix(session, peerWorkspace+":") }

// peerRun is a run on the fake peer that the test ends by hand.
type peerRun struct {
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
	result  remoteapi.RunResult
	stopped []string
	// stubborn makes Stop only record the request, as a remote that has not yet acted on it.
	stubborn bool
}

func newPeerRun() *peerRun               { return &peerRun{done: make(chan struct{})} }
func (r *peerRun) Done() <-chan struct{} { return r.done }
func (r *peerRun) Result() remoteapi.RunResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.result
}
func (r *peerRun) finish(result remoteapi.RunResult) {
	r.once.Do(func() { r.mu.Lock(); r.result = result; r.mu.Unlock(); close(r.done) })
}
func (r *peerRun) Stop(reason string) {
	r.mu.Lock()
	r.stopped = append(r.stopped, reason)
	stubborn := r.stubborn
	r.mu.Unlock()
	if stubborn {
		return
	}
	r.finish(remoteapi.RunResult{State: "stopped", Reason: reason, Text: "partial"})
}

// ignoreStops makes later stops only be recorded; the test ends the run with finish.
func (r *peerRun) ignoreStops() {
	r.mu.Lock()
	r.stubborn = true
	r.mu.Unlock()
}

func (r *peerRun) stops() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.stopped...)
}

type peerBackend struct {
	mu       sync.Mutex
	messages []remoteapi.MessageRequest
	subs     []remoteapi.SubagentRequest
	infos    []remoteapi.ProfileRequest
	lists    []remoteapi.SubagentListRequest
	runs     []*peerRun
	// profileNames are the profiles Profiles lists (review/reviewer when nil), profileStatuses
	// their statuses, and profileLists the sessions the profile list was asked for.
	profileNames    []string
	profileStatuses map[string]string
	profileLists    []string
	err             error
	// onSubagentStart runs after the peer accepted a sub-agent run, before it answers.
	onSubagentStart func()
	// The sub-agent run routes: the requests they got, what they answer (runErr when set instead),
	// and the transcript the run read returns.
	runLists       []remoteapi.SubagentRunsRequest
	runInfos       []remoteapi.SubagentRunRequest
	runTranscripts []remoteapi.SubagentRunTranscriptRequest
	runList        remoteapi.SubagentRunList
	runInfo        string
	runTranscript  string
	runErr         error
}

func (b *peerBackend) ListSubagentRuns(_ context.Context, r remoteapi.SubagentRunsRequest) (remoteapi.SubagentRunList, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r.Session = peerBare(r.Session)
	b.runLists = append(b.runLists, r)
	return b.runList, b.runErr
}

func (b *peerBackend) InspectSubagentRun(_ context.Context, r remoteapi.SubagentRunRequest) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r.Session = peerBare(r.Session)
	b.runInfos = append(b.runInfos, r)
	return b.runInfo, b.runErr
}

func (b *peerBackend) SubagentRunTranscript(_ context.Context, r remoteapi.SubagentRunTranscriptRequest) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	r.Session = peerBare(r.Session)
	b.runTranscripts = append(b.runTranscripts, r)
	return b.runTranscript, b.runErr
}

// ProfileInfo records the request and answers the info text of a profile with 42 tokens.
func (b *peerBackend) ProfileInfo(_ context.Context, r remoteapi.ProfileRequest) (string, error) {
	r.Session = peerBare(r.Session)
	b.mu.Lock()
	b.infos = append(b.infos, r)
	b.mu.Unlock()
	tokens := int64(42)
	return ProfileInfoText(r.Profile, &tokens), nil
}

func (b *peerBackend) Profiles(_ context.Context, session string) ([]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.profileLists = append(b.profileLists, peerBare(session))
	if b.profileNames != nil {
		return append([]string(nil), b.profileNames...), nil
	}
	return []string{"review/reviewer"}, nil
}

// ProfileStatuses answers the configured statuses, the peer's way of reporting profile status.
func (b *peerBackend) ProfileStatuses(_ context.Context, _ string, _ []string) map[string]string {
	b.mu.Lock()
	defer b.mu.Unlock()
	statuses := make(map[string]string, len(b.profileStatuses))
	for profile, status := range b.profileStatuses {
		statuses[profile] = status
	}
	return statuses
}
func (b *peerBackend) SendMessage(_ context.Context, r remoteapi.MessageRequest) (remoteapi.Run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	r.Session = peerBare(r.Session)
	b.messages = append(b.messages, r)
	run := newPeerRun()
	b.runs = append(b.runs, run)
	return run, nil
}
func (b *peerBackend) StartSubagent(_ context.Context, r remoteapi.SubagentRequest) (remoteapi.Run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return nil, b.err
	}
	if r.Agent == "ghost" {
		return nil, remoteapi.ErrUnknownTarget
	}
	r.Session = peerBare(r.Session)
	b.subs = append(b.subs, r)
	run := newPeerRun()
	b.runs = append(b.runs, run)
	if b.onSubagentStart != nil {
		b.onSubagentStart()
	}
	return run, nil
}
func (b *peerBackend) run(t *testing.T, index int) *peerRun {
	t.Helper()
	eventually(t, fmt.Sprintf("the peer to start run %d", index), func() bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		return index < len(b.runs)
	})
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.runs[index]
}

// peer is a fake remote JAD: the real remote API over a fake backend, on plain http.
type peer struct {
	backend *peerBackend
	server  *httptest.Server
	api     *remoteapi.Server
	handler *switchHandler
	dir     string
	// keyDir holds one key file per binding of dir: its token is JAD_REMOTE_PEER.
	keyDir string
}

// directory is the peer's folder of bindings as a session sees it: each binding with the key.
func (p *peer) directory(hub *remote.Hub) *remote.Directory {
	scope := remote.Scope{Keys: map[string]remote.Key{}}
	if entries, err := os.ReadDir(p.dir); err == nil {
		for _, entry := range entries {
			if name, ok := strings.CutSuffix(entry.Name(), ".json"); ok {
				file := filepath.Join(p.keyDir, name+".json")
				_ = os.WriteFile(file, []byte(`{"kind":"remote_key","binding":"`+name+`","token_env":"JAD_REMOTE_PEER"}`), 0o600)
				scope.Keys[name] = remote.Key{Name: name + "-key", File: file}
			}
		}
	}
	return hub.Directory(p.dir).Scoped(scope)
}

// switchHandler lets a test cut the connection or answer with something else.
type switchHandler struct {
	mu      sync.Mutex
	next    http.Handler
	cut     atomic.Bool
	dropped atomic.Int32
	polled  atomic.Int32
}

func (h *switchHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.cut.Load() {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				h.dropped.Add(1)
				conn.Close()
				return
			}
		}
	}
	if strings.Contains(r.URL.Path, "/runs/") && r.Method == http.MethodGet {
		h.polled.Add(1)
	}
	h.mu.Lock()
	next := h.next
	h.mu.Unlock()
	next.ServeHTTP(w, r)
}

func startPeer(t *testing.T, grant string) *peer { return startPeerWith(t, grant, nil, 0) }

// startPeerWith is startPeer with the remote API's options changed by mutate and, when
// responseMax is not 0, the hub entry's max_response_bytes set to it.
func startPeerWith(t *testing.T, grant string, mutate func(*remoteapi.Options), responseMax int64) *peer {
	t.Helper()
	sum := sha256.Sum256([]byte(remoteSecret))
	parsed, err := remoteapi.ParseTokens([]byte(fmt.Sprintf(`{"tokens":[{"id":"peer","workspace":"w","sha256":%q,%s}]}`, hex.EncodeToString(sum[:]), grant)))
	if err != nil {
		t.Fatal(err)
	}
	backend := &peerBackend{}
	options := remoteapi.Options{Tokens: remoteapi.StaticTokenTable(parsed, nil), Backend: backend, WaitMax: 300 * time.Millisecond, Workspaces: []string{peerWorkspace}}
	if mutate != nil {
		mutate(&options)
	}
	api, err := remoteapi.NewServer(options)
	if err != nil {
		t.Fatal(err)
	}
	handler := &switchHandler{next: api}
	server := httptest.NewServer(handler)
	t.Cleanup(func() { server.Close(); api.Close() })
	dir := t.TempDir()
	extra := ""
	if responseMax > 0 {
		extra = fmt.Sprintf(`"max_response_bytes":%d,`, responseMax)
	}
	entry := fmt.Sprintf(`{"kind":"remote","description":"peer","remote":{"url":%q,%s"workspace":"w","timeout_ms":3000,"poll_ms":200,"lost_after_ms":1500,"retries":1}}`, server.URL, extra)
	if err := os.WriteFile(filepath.Join(dir, "peer.json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
	return &peer{backend: backend, server: server, api: api, handler: handler, dir: dir, keyDir: t.TempDir()}
}

const peerGrant = `"profiles":["*/*/*"],"actions":["message","subagent","status","stop","transcripts","profile"]`

type remoteMessageFixture struct {
	peer    *peer
	hub     *remote.Hub
	host    *AsyncHost
	message tools.Tool
	async   tools.Tool
}

// newRemoteMessageFixtureV2 is newRemoteMessageFixture whose calls render under the v2 result
// format, whatever the package default is.
func newRemoteMessageFixtureV2(t *testing.T, grant string, mutate func(*sessionfs.NativeProfileMessageSettings)) *remoteMessageFixture {
	t.Helper()
	f := newRemoteMessageFixture(t, grant, mutate)
	return f
}

func newRemoteMessageFixture(t *testing.T, grant string, mutate func(*sessionfs.NativeProfileMessageSettings)) *remoteMessageFixture {
	t.Helper()
	return newRemoteMessageFixtureOn(t, startPeer(t, grant), mutate)
}

func newRemoteMessageFixtureOn(t *testing.T, p *peer, mutate func(*sessionfs.NativeProfileMessageSettings)) *remoteMessageFixture {
	t.Helper()
	hub := remote.NewHub(func(name string) string {
		if name == "JAD_REMOTE_PEER" {
			return remoteSecret
		}
		return ""
	})
	t.Cleanup(hub.Close)
	host, err := NewAsyncHost(filepath.Join(t.TempDir(), ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	settings := sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 20_000, ResultMaxBytes: 1024, MaxQueued: 4, Remotes: []string{"peer"}}
	if mutate != nil {
		mutate(&settings)
	}
	message, err := NewProfileMessageToolWithRemotes(settings, []string{"dev/reviewer"}, &controlMessenger{}, host, p.directory(hub))
	if err != nil {
		t.Fatal(err)
	}
	async, err := NewAsyncTool(host)
	if err != nil {
		t.Fatal(err)
	}
	return &remoteMessageFixture{peer: p, hub: hub, host: host, message: message, async: async}
}

func (f *remoteMessageFixture) send(t *testing.T, target string, block int64, execution tools.ExecutionContext) string {
	t.Helper()
	if execution.CallID == "" {
		execution.CallID = "call"
	}
	out, err := execToolText(f.message, context.Background(), map[string]any{"profile": target, "message": "check it", "wait_ms": json.Number(fmt.Sprint(block))}, execution)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (f *remoteMessageFixture) asyncCall(t *testing.T, owner string, arguments map[string]any) string {
	t.Helper()
	out, err := execToolText(f.async, context.Background(), arguments, tools.ExecutionContext{CallID: "async", SessionKey: owner})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

const remoteTarget = "remote:peer/main/review/reviewer"

var remoteCaller = tools.ExecutionContext{SessionKey: "s1:main"}

func TestRemoteProfileMessageAnswersWithinWaitMs(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, nil)
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "looks fine"}) }()
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	if out != "{}\nlooks fine" {
		t.Fatalf("result:\n%s", out)
	}
	request := f.peer.backend.messages[0]
	if request.Session != "main" || request.Profile != "review/reviewer" || request.Message != "check it" || request.Hops != 1 || request.Caller != "remote:peer" {
		t.Fatalf("what the peer saw: %+v", request)
	}
	if strings.Contains(out, "transcript") || strings.Contains(out, f.peer.dir) {
		t.Fatalf("a remote result must not name a local or remote file path:\n%s", out)
	}
}

// context_trigger acts on this server's profiles only: a remote server's history is never
// changed on a caller's behalf. A reset therefore fails closed (nothing is sent, the peer is
// asked for nothing, and the error says a reset was not done), and a compact is not applied
// and the result says so; the message still goes. Off carries no note.
func TestRemoteProfileMessageContextTriggerIsNeverSilentlyIgnored(t *testing.T) {
	for _, after := range []int64{0, 5} {
		f := newRemoteMessageFixtureV2(t, peerGrant, func(s *sessionfs.NativeProfileMessageSettings) {
			s.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: sessionfs.ProfileMessageContextReset, After: after}
		})
		out := f.send(t, remoteTarget, 5000, remoteCaller)
		if code, msg := v2Error(t, out); code != "context_trigger_unsupported" || msg != "context_trigger reset cannot run on a remote profile" {
			t.Fatalf("reset after %d: result:\n%s", after, out)
		}
		if len(f.peer.backend.messages) != 0 || len(f.peer.backend.infos) != 0 {
			t.Fatalf("reset after %d: the peer was contacted: messages %+v infos %+v", after, f.peer.backend.messages, f.peer.backend.infos)
		}
	}
	for _, action := range []string{sessionfs.ProfileMessageContextCompact, sessionfs.ProfileMessageContextOff} {
		f := newRemoteMessageFixtureV2(t, peerGrant, func(s *sessionfs.NativeProfileMessageSettings) {
			s.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: action, After: 5}
		})
		go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "kept"}) }()
		out := f.send(t, remoteTarget, 5000, remoteCaller)
		if out != "{}\nkept" {
			t.Fatalf("%s: result:\n%s", action, out)
		}
		if got := f.peer.backend.messages; len(got) != 1 || got[0] != (remoteapi.MessageRequest{Session: "main", Profile: "review/reviewer", Message: "check it", Hops: 1, Caller: "remote:peer"}) {
			t.Fatalf("%s: what the peer saw: %+v", action, got)
		}
		if len(f.peer.backend.infos) != 0 {
			t.Fatalf("%s: the peer was asked for profile info: %+v", action, f.peer.backend.infos)
		}
	}
}

// The note reaches an async handle's start result too, not only an inline answer.
func TestRemoteProfileMessageCompactNoteOnAnAsyncHandle(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, func(s *sessionfs.NativeProfileMessageSettings) {
		s.ContextTrigger = sessionfs.ProfileMessageContextTrigger{Action: sessionfs.ProfileMessageContextCompact}
	})
	out := f.send(t, remoteTarget, 1, remoteCaller)
	id := handleIDPattern.FindString(out)
	if head := v2HeadOf(t, out); id == "" || head["run"] != id {
		t.Fatalf("handle start result:\n%s", out)
	}
	if len(f.peer.backend.infos) != 0 {
		t.Fatalf("remote compact must not inspect peer profile: %+v", f.peer.backend.infos)
	}
	f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "late"})
}

func TestRemoteProfileMessageBecomesAHandleAndWaitStatusStopWork(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, nil)
	out := f.send(t, remoteTarget, 0, remoteCaller)
	id := handleIDPattern.FindString(out)
	if head := v2HeadOf(t, out); id == "" || head["run"] != id || len(head) != 1 {
		t.Fatalf("expected a handle:\n%s", out)
	}
	status := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "status", "id": id})
	if !strings.Contains(status, "== "+id+" ") || !strings.Contains(status, "remote profile") || !strings.Contains(status, "is running: ") {
		t.Fatalf("status:\n%s", status)
	}
	go func() {
		f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "the late answer"})
	}()
	waited := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "== "+id+" done\nthe late answer") {
		t.Fatalf("wait:\n%s", waited)
	}
}

func TestRemoteProfileMessageStopStopsTheRemoteRun(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	out := f.send(t, remoteTarget, 0, remoteCaller)
	id := handleIDPattern.FindString(out)
	run := f.peer.backend.run(t, 0)
	stopped := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "stop", "id": id})
	if !strings.Contains(stopped, `"state":"stopped"`) {
		t.Fatalf("stop:\n%s", stopped)
	}
	eventually(t, "the remote run to be asked to stop", func() bool { return len(run.stops()) > 0 })
	if run.stops()[0] != "remote_stop" {
		t.Fatalf("the remote run was not stopped: %v", run.stops())
	}
}

func TestRemoteProfileMessageConnectionDropBecomesLost(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, nil)
	out := f.send(t, remoteTarget, 0, remoteCaller)
	id := handleIDPattern.FindString(out)
	f.peer.handler.cut.Store(true)
	began := time.Now()
	waited := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("20000")})
	if !strings.Contains(waited, "== "+id+" lost: ") {
		t.Fatalf("a dropped connection must end the handle as lost:\n%s", waited)
	}
	if elapsed := time.Since(began); elapsed < time.Second || elapsed > 10*time.Second {
		t.Fatalf("lost after %v; lost_after_ms is 1500", elapsed)
	}
	if !strings.Contains(waited, "may still be running there") {
		t.Fatalf("the text must say the run may continue:\n%s", waited)
	}
}

func TestRemoteProfileMessageRecoversFromABriefDrop(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	out := f.send(t, remoteTarget, 0, remoteCaller)
	id := handleIDPattern.FindString(out)
	f.peer.handler.cut.Store(true)
	eventually(t, "a poll to fail on the dropped connection", func() bool { return f.peer.handler.dropped.Load() > 0 })
	f.peer.handler.cut.Store(false)
	f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "survived"})
	waited := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("20000")})
	if !strings.Contains(waited, "survived") {
		t.Fatalf("a drop shorter than lost_after_ms must not lose the run:\n%s", waited)
	}
}

func TestRemoteProfileMessageRefusals(t *testing.T) {
	cases := map[string]struct {
		grant, target, want string
		mutate              func(*sessionfs.NativeProfileMessageSettings)
	}{
		"remote not enabled for the session": {peerGrant, "remote:ghost/main/review/reviewer", "unknown_remote", nil},
		"token may not reach the profile":    {`"profiles":["main/dev/*"],"actions":["message","status","stop"]`, remoteTarget, "remote_forbidden", nil},
		"token may not message":              {`"profiles":["*/*/*"],"actions":["status"]`, remoteTarget, "remote_forbidden", nil},
		"malformed reference":                {peerGrant, "remote:peer/reviewer", "invalid_profile_ref", nil},
		"path in the reference":              {peerGrant, "remote:peer/main/review/../etc", "invalid_profile_ref", nil},
		"session with two colons":            {peerGrant, "remote:peer/local:main:x/review/reviewer", "invalid_profile_ref", nil},
		"workspace without a session":        {peerGrant, "remote:peer/local:/review/reviewer", "invalid_profile_ref", nil},
		"session without a workspace":        {peerGrant, "remote:peer/:main/review/reviewer", "invalid_profile_ref", nil},
		"workspace that is not an id":        {peerGrant, "remote:peer/.l:main/review/reviewer", "invalid_profile_ref", nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			f := newRemoteMessageFixtureV2(t, c.grant, c.mutate)
			out := f.send(t, c.target, 5000, remoteCaller)
			if code, _ := v2Error(t, out); code != c.want {
				t.Fatalf("want %s:\n%s", c.want, out)
			}
			if len(f.peer.backend.messages) != 0 {
				t.Fatal("a refused message reached the peer's profile")
			}
		})
	}
}

func TestRemoteProfileMessageNotOfferedWithoutRemotesSetting(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, func(s *sessionfs.NativeProfileMessageSettings) { s.Remotes = nil })
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	if !strings.Contains(out, "remote_unavailable") {
		t.Fatalf("a session that did not enable remotes must not reach one:\n%s", out)
	}
	if len(f.peer.backend.messages) != 0 {
		t.Fatal("a message was sent")
	}
	if strings.Contains(f.message.Definition.Description, "bindings:") {
		t.Fatalf("the model is told about remotes it cannot use:\n%s", f.message.Definition.Description)
	}
}

func TestRemoteProfileMessageDescriptionListsTheRemotes(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	if !strings.Contains(f.message.Definition.Description, "one binding per server workspace (bindings: peer)") {
		t.Fatalf("description:\n%s", f.message.Definition.Description)
	}
}

func TestRemoteProfileMessageClientAllowListNarrows(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	entry, err := os.ReadFile(filepath.Join(f.peer.dir, "peer.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file map[string]any
	_ = json.Unmarshal(entry, &file)
	file["remote"].(map[string]any)["profiles"] = []string{"dev/*"}
	narrowed, _ := json.Marshal(file)
	if err := os.WriteFile(filepath.Join(f.peer.dir, "peer.json"), narrowed, 0o600); err != nil {
		t.Fatal(err)
	}
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	if !strings.Contains(out, "remote_not_allowed") || len(f.peer.backend.messages) != 0 {
		t.Fatalf("the entry's profiles list must narrow what a model reaches:\n%s", out)
	}
}

func TestRemoteProfileMessageHopsAreSentAndTheRemoteLimitIsReported(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	execution := remoteCaller
	execution.RemoteHops = 3
	out := f.send(t, remoteTarget, 5000, execution)
	if !strings.Contains(out, "remote_hop_limit") || !strings.Contains(out, "too many JAD servers") {
		t.Fatalf("hop limit:\n%s", out)
	}
	if len(f.peer.backend.messages) != 0 {
		t.Fatal("a message past the hop limit reached the peer's profile")
	}
	execution.RemoteHops = 2
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "ok"}) }()
	f.send(t, remoteTarget, 5000, execution)
	if f.peer.backend.messages[0].Hops != 3 {
		t.Fatalf("hops sent = %d, want the caller's 2 plus one", f.peer.backend.messages[0].Hops)
	}
}

func TestRemoteProfileMessageBusyAndTokenErrorsNeverContainTheToken(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	f.peer.backend.err = remoteapi.ErrBusy
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	if !strings.Contains(out, "profile_busy") {
		t.Fatalf("busy:\n%s", out)
	}
	f.peer.backend.err = nil
	wrong := newRemoteMessageFixture(t, peerGrant, nil)
	wrong.hub.Close()
	closedHub := remote.NewHub(func(string) string { return "JADREMOTE_other_0123456789abcdef0123456789abcd" })
	t.Cleanup(closedHub.Close)
	tool, err := NewProfileMessageToolWithRemotes(sessionfs.NativeProfileMessageSettings{Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}, TimeoutMs: 5000, ResultMaxBytes: 1024, Remotes: []string{"peer"}}, []string{"dev/reviewer"}, &controlMessenger{}, nil, f.peer.directory(closedHub))
	if err != nil {
		t.Fatal(err)
	}
	result, _ := execToolText(tool, context.Background(), map[string]any{"profile": remoteTarget, "message": "x"}, tools.ExecutionContext{CallID: "c"})
	if !strings.Contains(result, "did not accept this server's token") {
		t.Fatalf("wrong token:\n%s", result)
	}
	for _, text := range []string{out, result} {
		if strings.Contains(text, remoteSecret) || strings.Contains(text, "JADREMOTE_other") || strings.Contains(text, "Bearer") {
			t.Fatalf("token in a result:\n%s", text)
		}
	}
}

func TestRemoteProfileMessageRunsInlineWithoutAHandleOwner(t *testing.T) {
	f := newRemoteMessageFixture(t, peerGrant, nil)
	go func() { f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "inline answer"}) }()
	out := f.send(t, remoteTarget, 5000, tools.ExecutionContext{})
	if !strings.Contains(out, "inline answer") {
		t.Fatalf("inline:\n%s", out)
	}
}

func TestRemoteProfileMessageLocalTimeoutStopsTheRemoteRun(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, func(s *sessionfs.NativeProfileMessageSettings) { s.TimeoutMs = 400 })
	out := f.send(t, remoteTarget, 0, remoteCaller)
	id := handleIDPattern.FindString(out)
	run := f.peer.backend.run(t, 0)
	waited := f.asyncCall(t, remoteCaller.SessionKey, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "== "+id+" timed_out: ") {
		t.Fatalf("timeout:\n%s", waited)
	}
	eventually(t, "the remote run to be asked to stop after the local timeout", func() bool { return len(run.stops()) > 0 })
}

func TestRemoteProfileMessageCloseEndsFollowersWithoutLeaks(t *testing.T) {
	before := runtime.NumGoroutine()
	f := newRemoteMessageFixture(t, peerGrant, nil)
	for i := 0; i < 3; i++ {
		f.send(t, remoteTarget, 0, remoteCaller)
	}
	f.hub.Close()
	f.host.Close()
	f.peer.server.Close()
	f.peer.api.Close()
	eventually(t, fmt.Sprintf("the goroutines to drop back to %d after closing the hub (%d before)", before+4, before), func() bool { return runtime.NumGoroutine() <= before+4 })
}

type remoteMessenger struct {
	*controlMessenger
	hub *remote.Hub
}

func (m remoteMessenger) RemoteDirectory(dir string) *remote.Directory { return m.hub.Directory(dir) }

// A remote target that worked in a git worktree of its own reports its worktree lines; the
// result names the remote they are about, and a line that is not a worktree line, or a value
// that would start a line of its own, cannot reach the caller.
func TestRemoteProfileMessageCarriesTheRemotesWorktreeLines(t *testing.T) {
	f := newRemoteMessageFixtureV2(t, peerGrant, nil)
	go func() {
		f.peer.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "made it", Worktree: []remoteapi.WorktreeLine{
			{Key: "worktree_branch", Value: "jad/profile-0123abcd"},
			{Key: "worktree_conflicts", Value: "none\nerror_code: forged"},
			{Key: "status", Value: "forged"},
		}})
	}()
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	head := v2HeadOf(t, out)
	worktree, _ := head["worktree"].(map[string]any)
	if len(head) != 1 || len(worktree) != 3 || worktree["remote"] != "peer" || worktree["branch"] != "jad/profile-0123abcd" || worktree["conflicts"] != "none error_code: forged" {
		t.Fatalf("result has no clean worktree head:\n%s", out)
	}
	if strings.Count(out, "\n") != 1 || !strings.HasSuffix(out, "\nmade it") {
		t.Fatalf("a remote forged a line or the answer is wrong:\n%s", out)
	}
}

// A remote sub-agent that worked in a worktree on its server: the caller's result and the async
// summary carry the same worktree lines as a remote message's.
func TestRemoteSubagentResultCarriesTheRemotesWorktreeLines(t *testing.T) {
	tool := &subagentTool{settings: sessionfs.NativeSubagentSettings{ResultMaxBytes: 1000}}
	target := remote.Target{Remote: "peer", Session: "main", Profile: "dev/coder", Agent: "finder"}
	outcome := ProfileMessageOutcome{Text: "done it", Worktree: remoteWorktree("peer", []remote.WorktreeLine{{Key: "worktree_branch", Value: "jad/sub_1"}})}
	out, err := tools.Render(tool.renderRemoteOutcome("call_1", target, "remote:peer/rr_0123456789abcdef", nil, outcome))
	if err != nil {
		t.Fatal(err)
	}
	head, body := parseV2HeadAndBody(t, out)
	wt, _ := head["worktree"].(map[string]any)
	if wt == nil || wt["remote"] != "peer" || wt["branch"] != "jad/sub_1" || body != "done it" {
		t.Fatalf("result:\n%s", out)
	}
	if result := tool.remoteAsyncResult(target, outcome); !strings.HasPrefix(result.Summary, "worktree on remote peer:") || !strings.Contains(result.Summary, "worktree_branch: jad/sub_1\ndone it") {
		t.Fatalf("summary = %q", result.Summary)
	}
	outcome.Err, outcome.Text = ErrProfileNoAnswer, ""
	if out, _ := tools.Render(tool.renderRemoteOutcome("call_1", target, "", nil, outcome)); !strings.Contains(out, `"branch":"jad/sub_1"`) {
		t.Fatalf("failure:\n%s", out)
	}
	if remoteWorktree("peer", nil) != nil {
		t.Fatal("a run without worktree lines has a worktree")
	}
}
