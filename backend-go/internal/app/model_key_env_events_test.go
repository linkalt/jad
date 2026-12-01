package app

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
)

// AGENT-15: the model keys a profile_message caller passes down are hidden from every command a
// target run starts, not only from the three events the first test of this family probes: each
// run and tool event of the target run, two hops down (A -> B -> C), and across a remote hop. Every
// probe prints callerKeyProbe, so a hook that did not run leaves no line, and a name the filter
// misses shows its configured value. The caller dev/coder runs openai/small (CALLER_PROVIDER_KEY),
// review/reviewer openai/large (FIXTURE_KEY), review/auditor openai/spare (SPARE_PROVIDER_KEY).

// reviewerFromCaller is what the target review/reviewer sees when dev/coder called it: the caller's
// key and its own are hidden, the spare model's key and the ordinary variable are not.
const reviewerFromCaller = "C=[] F=[] S=[spare-in-env] V=[visible-in-env]"

// keyEventHooks is a hooks setting whose command for each of events writes callerKeyProbe to
// dir/prefix+event, appending (a notification command is detached and writes by rename, so a
// reader never sees half a line). A tool event matches exec only.
func keyEventHooks(dir, prefix string, events ...string) map[string]any {
	hookEnv := map[string]any{}
	for name, value := range callerKeyEnv {
		hookEnv[name] = value
	}
	hooks := map[string]any{"enabled": true, "env": hookEnv}
	for _, event := range events {
		path := filepath.Join(dir, prefix+event)
		command := callerKeyProbe + " >> " + path
		if event == "notification" {
			command = callerKeyProbe + " > " + path + ".tmp && mv " + path + ".tmp " + path
		}
		hook := map[string]any{"name": event, "argv": []string{"sh", "-c", command}}
		if event == "pre_tool" || event == "post_tool" {
			hook["match"] = "exec"
		}
		hooks[event] = []any{hook}
	}
	return hooks
}

// awaitProbeLines returns the lines of the probe file at path once it holds a whole line. A hook
// of a detached event (notification, run_end) may still be running when the caller's run ends.
func awaitProbeLines(t *testing.T, what, path string) []string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		data, err := os.ReadFile(path)
		if err == nil && bytes.HasSuffix(data, []byte("\n")) {
			return strings.Split(strings.TrimSpace(string(data)), "\n")
		}
		if time.Now().After(deadline) {
			t.Fatalf("the %s did not run: no probe line in %s", what, filepath.Base(path))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// wantProbeOnce checks that the command ran once and saw want.
func wantProbeOnce(t *testing.T, what, path, want string) {
	t.Helper()
	lines := awaitProbeLines(t, what, path)
	if len(lines) != 1 {
		t.Errorf("%s ran %d times, want once: %q", what, len(lines), lines)
		return
	}
	wantProbe(t, what, lines[0], want)
}

// runReply is the end of a run started in the background.
type runReply struct {
	status int
	body   string
	err    error
}

// postRunAsync starts a run of profile on local:demo and returns the channel its reply ends on, so
// the test can act on another run while the caller's run is open.
func postRunAsync(f *layoutFixture, profile, input string) <-chan runReply {
	done := make(chan runReply, 1)
	go func() {
		request, err := http.NewRequest(http.MethodPost, f.api.URL+"/api/sessions/local:demo/run?profile="+url.QueryEscape(profile), strings.NewReader(`{"input":"`+input+`"}`))
		if err != nil {
			done <- runReply{err: err}
			return
		}
		request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
		request.Header.Set("Content-Type", "application/json")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			done <- runReply{err: err}
			return
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		done <- runReply{status: response.StatusCode, body: string(data), err: err}
	}()
	return done
}

func awaitRunReply(t *testing.T, what string, done <-chan runReply) string {
	t.Helper()
	select {
	case reply := <-done:
		if reply.err != nil || reply.status != http.StatusOK || !strings.Contains(reply.body, "event: completed") {
			t.Fatalf("%s: status %d, error %v:\n%s", what, reply.status, reply.err, reply.body)
		}
		return reply.body
	case <-time.After(30 * time.Second):
		t.Fatalf("%s did not end", what)
	}
	return ""
}

// answerPendingInteraction attaches to the run of profile on local:demo, waits for the question
// its tool asked the user, and accepts it, so the run goes on. The stream of a session with no run
// yet says idle and ends, so the attach is retried until the run is there.
func answerPendingInteraction(t *testing.T, f *layoutFixture, profile string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if answerStreamedInteraction(t, f, profile, deadline) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("the run of %s asked no question", profile)
}

// answerStreamedInteraction reads one attached stream of the run of profile and answers the first
// question it carries; it reports false when the stream ended or said idle without one.
func answerStreamedInteraction(t *testing.T, f *layoutFixture, profile string, deadline time.Time) bool {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, f.api.URL+"/api/sessions/local:demo/run/stream?profile="+url.QueryEscape(profile), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+integrationAPIToken)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	// A stuck stream ends with a read error at the deadline rather than at the test binary's timeout.
	watchdog := time.AfterFunc(time.Until(deadline), func() { response.Body.Close() })
	defer watchdog.Stop()
	reader := bufio.NewReader(response.Body)
	var event string
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return false
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: ") && event == "interaction":
			var payload struct {
				Pending *struct {
					ID string `json:"id"`
				} `json:"pending"`
			}
			if json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &payload) != nil || payload.Pending == nil {
				continue
			}
			status, body := f.do(t, http.MethodPost, "/api/sessions/local:demo/run/interaction?profile="+url.QueryEscape(profile), `{"interaction_id":"`+payload.Pending.ID+`","decision":"accept"}`)
			if status != http.StatusOK {
				t.Fatalf("answer the question: %d %s", status, body)
			}
			return true
		}
	}
}

// useRequestDraft lets the fixture's toolsets name the request_draft tool (its definition file is
// not one of the fixture's), which takes a new service over the same folders.
func useRequestDraft(t *testing.T, f *layoutFixture, extra map[string]string) {
	t.Helper()
	definition, err := filepath.Abs(filepath.Join("..", "..", "..", "sample", "tools", "extension", "request_draft.json"))
	if err != nil {
		t.Fatal(err)
	}
	file := f.path("global.json")
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatal(err)
	}
	libraries, _ := root["libraries"].(map[string]any)
	paths, _ := libraries["tool_definition_paths"].([]any)
	libraries["tool_definition_paths"] = append(paths, definition)
	if data, err = json.Marshal(root); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	f.service.Close()
	f.api.Close()
	f.startService(t, nil, callerKeyConfigure(extra))
}

// Every run and tool event of a profile_message target's run runs its commands with the caller's
// key hidden: session_start, prompt_submit, run_start, pre_tool, post_tool, notification (the
// target's request_draft asks the user, who accepts), stop, run_end and subagent_stop (the
// target's finder ends). Each command sees the target's own key hidden too, the spare model's key
// and the ordinary variable shown, so a command that never ran, or ran with the filter missing,
// fails here.
func TestAProfileMessageTargetsEveryRunEventHidesTheCallersModelKey(t *testing.T) {
	dir := t.TempDir()
	events := []string{"session_start", "prompt_submit", "run_start", "pre_tool", "post_tool", "notification", "stop", "run_end", "subagent_stop"}
	hooks := keyEventHooks(dir, "", events...)
	hooks["stop_max_continues"] = 1
	f := callerKeyFixture(t, map[string]any{"hooks": hooks})
	f.overwrite(t, "tools/review/keys.json", `{"extension":{"request_draft":{}},"native":{"exec":{"spill":{"enabled":false},"env":{"CALLER_PROVIDER_KEY":"caller-in-env","FIXTURE_KEY":"fixture-in-env","SPARE_PROVIDER_KEY":"spare-in-env","KEY_TEST_VISIBLE":"visible-in-env"}},"async":{},`+
		`"subagent":{"agents":{"finder":{"description":"Runs a command."}}}},"mcp":{}}`)
	useRequestDraft(t, f, nil)
	f.script = func(model, body string) string {
		last := lastInputItem(t, body)
		switch model {
		case "model-small":
			if !strings.Contains(body, "function_call_output") {
				return layoutCall("call-pm", "profile_message", map[string]any{"profile": "review/reviewer", "message": "pm-run"})
			}
		case "model-large":
			switch {
			case strings.Contains(last, "function_call_output"):
				switch {
				case strings.Contains(last, `"call-target-exec"`):
					return layoutCall("call-target-draft", "request_draft", map[string]any{"title": "Confirm the plan", "draft": map[string]any{"goal": "ship"}})
				case strings.Contains(last, `"call-target-draft"`):
					return layoutCall("call-target-sub", "subagent", map[string]any{"agent": "finder", "task": "child-go"})
				}
			case strings.Contains(last, "child-go"):
				// The finder answers at once.
			case strings.Contains(last, "pm-run"):
				return execCall("call-target-exec", probeTo(filepath.Join(dir, "target-exec")))
			}
		}
		return ""
	}

	caller := postRunAsync(f, "dev/coder", "start the chain")
	answerPendingInteraction(t, f, "review/reviewer")
	awaitRunReply(t, "the caller's run", caller)
	awaitTargetSessionFree(t, f)

	wantProbeOnce(t, "the target's exec", filepath.Join(dir, "target-exec"), reviewerFromCaller)
	for _, event := range events {
		wantProbeOnce(t, "the target's "+event+" command", filepath.Join(dir, event), reviewerFromCaller)
	}
}

// The automatic pre_compact command of a target's run hides the caller's key. The target's
// completed response reports more input tokens than compaction.trigger_tokens, so the run compacts
// its history by itself before it goes on, and the event fires inside the message run.
func TestAProfileMessageTargetsAutomaticPreCompactCommandHidesTheCallersModelKey(t *testing.T) {
	dir := t.TempDir()
	f := callerKeyFixture(t, map[string]any{
		"compaction": map[string]any{"auto_enabled": true, "trigger_tokens": 1, "keepbatch": map[string]any{"turn": map[string]any{"type": "assistant_final", "keep": 1}}},
		"hooks":      keyEventHooks(dir, "", "pre_compact"),
	})
	f.usage = `"usage":{"input_tokens":100},`
	f.script = func(model, body string) string {
		if model == "model-small" && !strings.Contains(body, "function_call_output") {
			return layoutCall("call-pm", "profile_message", map[string]any{"profile": "review/reviewer", "message": "pm-run"})
		}
		return ""
	}
	if body := runMixedChain(t, f); !strings.Contains(body, "event: completed") {
		t.Fatalf("caller run did not complete:\n%s", body)
	}
	awaitTargetSessionFree(t, f)
	wantProbeOnce(t, "the target's automatic pre_compact command", filepath.Join(dir, "pre_compact"), reviewerFromCaller)
}

// A -> B -> C by profile_message: B's exec and commands hide A's key and B's own; C's hide A's,
// B's and C's own, which is every key the chain's callers and C itself use. B's command sees C's
// key (S), as nothing in B's run answers with it; the ordinary variable is visible at both.
func TestATwoHopProfileMessageChainHidesEveryCallersModelKey(t *testing.T) {
	dir := t.TempDir()
	const events = "run_start prompt_submit pre_tool run_end"
	f := callerKeyFixtureEnv(t, map[string]any{"hooks": keyEventHooks(dir, "b-", strings.Fields(events)...)}, map[string]string{"SPARE_PROVIDER_KEY": "spare-provider-key"})
	execSetting := `"exec":{"spill":{"enabled":false},"env":{"CALLER_PROVIDER_KEY":"caller-in-env","FIXTURE_KEY":"fixture-in-env","SPARE_PROVIDER_KEY":"spare-in-env","KEY_TEST_VISIBLE":"visible-in-env"}}`
	f.overwrite(t, "tools/coding/none.json", `{"native":{"profile_message":{"max_chain":3}},"mcp":{}}`)
	f.overwrite(t, "tools/review/keys.json", `{"native":{`+execSetting+`,"async":{},"profile_message":{"max_chain":3}},"mcp":{}}`)
	settingsC, err := json.Marshal(map[string]any{"models": []string{"openai/spare"}, "toolset": "review/keys", "settings": map[string]any{"hooks": keyEventHooks(dir, "c-", strings.Fields(events)...)}})
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(t, "profiles/review/auditor.json", string(settingsC))
	f.script = func(model, body string) string {
		last := lastInputItem(t, body)
		switch model {
		case "model-small":
			if !strings.Contains(body, "function_call_output") {
				return layoutCall("call-pm-b", "profile_message", map[string]any{"profile": "review/reviewer", "message": "pm-b"})
			}
		case "model-large":
			switch {
			case strings.Contains(last, "function_call_output"):
				if strings.Contains(last, `"call-b-exec"`) {
					return layoutCall("call-pm-c", "profile_message", map[string]any{"profile": "review/auditor", "message": "pm-c"})
				}
			case strings.Contains(last, "pm-b"):
				return execCall("call-b-exec", probeTo(filepath.Join(dir, "b-exec")))
			}
		case "model-spare":
			if strings.Contains(last, "pm-c") {
				return execCall("call-c-exec", probeTo(filepath.Join(dir, "c-exec")))
			}
		}
		return ""
	}
	if body := runMixedChain(t, f); !strings.Contains(body, "event: completed") {
		t.Fatalf("caller run did not complete:\n%s", body)
	}
	awaitTargetSessionFree(t, f)

	const atB = "C=[] F=[] S=[spare-in-env] V=[visible-in-env]"
	const atC = "C=[] F=[] S=[] V=[visible-in-env]"
	wantProbeOnce(t, "B's exec", filepath.Join(dir, "b-exec"), atB)
	wantProbeOnce(t, "C's exec", filepath.Join(dir, "c-exec"), atC)
	for _, event := range strings.Fields(events) {
		wantProbeOnce(t, "B's "+event+" command", filepath.Join(dir, "b-"+event), atB)
		wantProbeOnce(t, "C's "+event+" command", filepath.Join(dir, "c-"+event), atC)
	}
}

// wireRecorder keeps every request that reaches the server it wraps: method, path, headers, body.
type wireRecorder struct {
	next    http.Handler
	mu      sync.Mutex
	entries []string
}

func newWireRecorder(next http.Handler) *wireRecorder { return &wireRecorder{next: next} }

func (w *wireRecorder) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	var entry strings.Builder
	entry.WriteString(r.Method + " " + r.URL.String() + "\n")
	for name, values := range r.Header {
		entry.WriteString(name + ": " + strings.Join(values, ",") + "\n")
	}
	entry.Write(body)
	w.mu.Lock()
	w.entries = append(w.entries, entry.String())
	w.mu.Unlock()
	w.next.ServeHTTP(rw, r)
}

func (w *wireRecorder) all() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.entries...)
}

// remoteServerOf serves the workspace of f as a remote-API server (token e2eToken, every grant),
// behind a recorder of the requests it receives.
func remoteServerOf(t *testing.T, f *layoutFixture, extra map[string]string) (string, *wireRecorder) {
	t.Helper()
	environment := map[string]string{"JAD_API_TOKEN": integrationAPIToken, "FIXTURE_KEY": "k", "JAD_REMOTE_E2E": e2eToken}
	config, err := LoadConfig(sessionfs.LoadOptions{WorkingDir: f.cwd, GlobalDir: f.global, Environment: environment})
	if err != nil {
		t.Fatal(err)
	}
	callerKeyConfigure(extra)(&config)
	table := filepath.Join(t.TempDir(), "tokens.json")
	if err := os.WriteFile(table, []byte(tokenTable(tokenRow("client", e2eToken, fullGrant))), 0o600); err != nil {
		t.Fatal(err)
	}
	openToRemotes(t, config.Roots)
	config.RemoteAPI = sessionfs.RemoteAPISettings{Enabled: true, TokensFile: table, MaxHops: 3, MaxRuns: 16, RunTimeoutMs: 60_000, RunRetentionMs: 60_000, WaitMaxMs: 5_000, BodyMaxBytes: 1 << 20, ResultMaxBytes: 64 << 10}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	recorder := newWireRecorder(service.HandlersFor(config).Main)
	server := httptest.NewServer(recorder)
	t.Cleanup(server.Close)
	return server.URL, recorder
}

// A caller on one server messages a profile of another over the remote API. The caller's key is
// not sent (a remote start has no local caller, so none is passed down): it is on no request the
// second server receives, header or body. The second server's target hides the keys of the models
// that may answer it, its own and its model_fallback model's, from its exec and its commands,
// and shows the ordinary variable.
func TestARemoteProfileMessageSendsNoCallerKeyAndTheTargetHidesItsOwnModelKeys(t *testing.T) {
	const callerSecret = "server-one-caller-secret"
	dir := t.TempDir()
	second := callerKeyFixture(t, map[string]any{
		"model_fallback": map[string]any{"models": []string{"openai/spare"}},
		"hooks":          keyEventHooks(dir, "", "run_start", "pre_tool", "run_end"),
	})
	second.captureBodies = true
	second.script = func(model, body string) string {
		last := lastInputItem(t, body)
		if model == "model-large" && strings.Contains(last, "remote-pm") && !strings.Contains(last, "function_call_output") {
			return execCall("call-remote-exec", probeTo(filepath.Join(dir, "exec")))
		}
		return ""
	}
	serverURL, wire := remoteServerOf(t, second, map[string]string{"SPARE_PROVIDER_KEY": "spare-provider-key"})

	first := callerKeyFixtureEnv(t, nil, map[string]string{"CALLER_PROVIDER_KEY": callerSecret})
	first.bindRemote(t, "peer", serverURL)
	first.script = func(model, body string) string {
		if model == "model-small" && !strings.Contains(body, "function_call_output") {
			return layoutCall("call-pm", "profile_message", map[string]any{"profile": "remote:peer/demo/review/reviewer", "message": "remote-pm", "wait_ms": 20000})
		}
		return ""
	}
	if body := runMixedChain(t, first); !strings.Contains(body, "event: completed") {
		t.Fatalf("caller run did not complete:\n%s", body)
	}

	const atSecond = "C=[caller-in-env] F=[] S=[] V=[visible-in-env]"
	wantProbeOnce(t, "the remote target's exec", filepath.Join(dir, "exec"), atSecond)
	for _, event := range []string{"run_start", "pre_tool", "run_end"} {
		wantProbeOnce(t, "the remote target's "+event+" command", filepath.Join(dir, event), atSecond)
	}
	requests := wire.all()
	if len(requests) == 0 {
		t.Fatal("the second server received no request")
	}
	started := false
	for _, request := range requests {
		started = started || strings.Contains(request, "remote-pm")
		for _, secret := range []string{callerSecret, "CALLER_PROVIDER_KEY"} {
			if strings.Contains(request, secret) {
				t.Errorf("a request to the second server carries %q:\n%s", secret, request)
			}
		}
	}
	if !started {
		t.Errorf("no request to the second server carried the message; the wire check saw nothing of the call:\n%s", strings.Join(requests, "\n---\n"))
	}
	for _, body := range second.capturedBodies() {
		if strings.Contains(body, callerSecret) {
			t.Errorf("a request of the second server's model carries the caller's key:\n%s", body)
		}
	}
}
