package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

type fakeMessenger struct {
	owner, target, message string
	reply                  func(ctx context.Context) (string, error)
	onCall                 func(request ProfileMessageRequest)
	contextTrigger         sessionfs.ProfileMessageContextTrigger
	request                ProfileMessageRequest
	prepareErr             error
	// deniedTargets are the targets whose access refuses the caller: Prepare answers
	// *ProfileDeniedError for them, as the host does.
	deniedTargets map[string]bool
}

func (f *fakeMessenger) Prepare(ctx context.Context, request ProfileMessageRequest) (ProfileMessagePlan, error) {
	f.contextTrigger = request.ContextTrigger
	f.request = request
	if f.onCall != nil {
		f.onCall(request)
	}
	f.owner, f.target, f.message = request.OwnerKey, request.Target, request.Message
	if f.deniedTargets[request.Target] {
		return nil, &ProfileDeniedError{By: "profile", Action: sessionfs.MessageActionMessage}
	}
	if f.prepareErr != nil {
		return nil, f.prepareErr
	}
	return &fakePlan{reply: f.reply, request: request, child: IsChildCall(ctx), maxChain: ProfileChainMax(ctx)}, nil
}

type fakePlan struct {
	reply    func(ctx context.Context) (string, error)
	request  ProfileMessageRequest
	child    bool
	maxChain int
}

func (p *fakePlan) Start(context.Context) (ProfileMessageRun, error) {
	run := &fakeRun{done: make(chan struct{}), started: make(chan struct{})}
	if p.request.Timeout > 0 {
		run.ctx, run.cancel = context.WithTimeout(context.Background(), p.request.Timeout)
	} else {
		run.ctx, run.cancel = context.WithCancel(context.Background())
	}
	close(run.started)
	go func() {
		defer close(run.done)
		defer run.cancel()
		text, err := p.reply(run.ctx)
		run.outcome = ProfileMessageOutcome{Text: text, Err: err}
	}()
	return run, nil
}

type fakeRun struct {
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	started chan struct{}
	outcome ProfileMessageOutcome
	reason  atomic.Value
}

func (r *fakeRun) Queued() bool                   { return false }
func (r *fakeRun) Started() <-chan struct{}       { return r.started }
func (r *fakeRun) Done() <-chan struct{}          { return r.done }
func (r *fakeRun) Outcome() ProfileMessageOutcome { return r.outcome }
func (r *fakeRun) Status() string                 { return "fake is working" }
func (r *fakeRun) Stop(reason string)             { r.reason.Store(reason); r.cancel() }

var profileMessageTargets = []string{"dev/reviewer", "team/coder"}

func profileMessageSettings() sessionfs.NativeProfileMessageSettings {
	return sessionfs.NativeProfileMessageSettings{TimeoutMs: 5000, ResultMaxBytes: 1024, Caller: sessionfs.MessageCaller{Workspace: "app", Session: "release", Profile: "dev/main"}}
}

func callProfileMessage(t *testing.T, settings sessionfs.NativeProfileMessageSettings, messenger ProfileMessenger, arguments string) string {
	t.Helper()
	tool, err := NewProfileMessageTool(settings, profileMessageTargets, messenger, nil)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog([]tools.Tool{tool})
	if err != nil {
		t.Fatal(err)
	}
	call, _ := json.Marshal(map[string]string{"type": "function_call", "call_id": "call_1", "name": "profile_message", "arguments": arguments})
	raw, err := catalog.ExecuteFunctionCall(context.Background(), call, tools.ExecutionContext{SessionKey: "s1:main"})
	if err != nil {
		t.Fatal(err)
	}
	var item struct {
		Output string `json:"output"`
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		t.Fatal(err)
	}
	return item.Output
}

// v2Error decodes the error code and message of a v2 failure's head.
func v2Error(t *testing.T, output string) (code, msg string) {
	t.Helper()
	head := v2HeadOf(t, output)
	code, _ = head["error"].(string)
	msg, _ = head["msg"].(string)
	return code, msg
}

func TestProfileMessageSuccessPassesOwnerTargetAndMessage(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "  looks fine\n", nil }}
	output := callProfileMessageV2(t, profileMessageSettings(), messenger, `{"profile":"dev/reviewer","message":"check it"}`)
	if messenger.owner != "s1:main" || messenger.target != "dev/reviewer" || messenger.message != "check it" {
		t.Fatalf("messenger got %q %q %q", messenger.owner, messenger.target, messenger.message)
	}
	if output != "{}\nlooks fine" {
		t.Fatalf("output = %q, want the trimmed answer under an empty head (no cut)", output)
	}
}

func TestProfileMessageUnknownProfile(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { t.Fatal("messenger called"); return "", nil }}
	output := callProfileMessageV2(t, profileMessageSettings(), messenger, `{"profile":"dev/nobody","message":"hi"}`)
	head := v2HeadOf(t, output)
	fix, _ := head["fix"].(map[string]any)
	if head["error"] != "unknown_profile" || fmt.Sprint(fix["one_of"]) != "[dev/reviewer team/coder]" {
		t.Fatalf("output = %s", output)
	}
}

func TestProfileMessageSentinelErrorsAndFailure(t *testing.T) {
	cases := []struct {
		err  error
		code string
	}{
		{ErrProfileBusy, "profile_busy"},
		{ErrProfileStopped, "profile_stopped"},
		{ErrProfileCycle, "profile_cycle"},
		{ErrProfileSameTranscript, "profile_same_transcript"},
		{ErrProfileNoAnswer, "profile_no_answer"},
		{errors.New("disk exploded"), "profile_failed"},
		{&ProfileFailedError{Message: "The provider request failed (HTTP 500)."}, "profile_failed"},
	}
	for _, c := range cases {
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "", c.err }}
		output := callProfileMessageV2(t, profileMessageSettings(), messenger, `{"profile":"dev/reviewer","message":"hi"}`)
		code, msg := v2Error(t, output)
		if code != c.code {
			t.Errorf("%v: output = %s", c.err, output)
		}
		if c.code == "profile_failed" && strings.Contains(output, "disk exploded") {
			t.Errorf("internal error text leaked: %s", output)
		}
		if failed, ok := c.err.(*ProfileFailedError); ok && msg != failed.Message {
			t.Errorf("failure message missing: %s", output)
		}
		if _, ok := c.err.(*ProfileFailedError); !ok && msg != "" {
			t.Errorf("%v: a code that explains itself carries no message: %s", c.err, output)
		}
	}
}

func TestProfileMessageCallerCancelReturnsACancelledResult(t *testing.T) {
	messenger := &fakeMessenger{reply: func(ctx context.Context) (string, error) { return "", ctx.Err() }}
	tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, messenger, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	output, err := execToolText(tool, ctx, map[string]any{"profile": "dev/reviewer", "message": "hi"}, tools.ExecutionContext{CallID: "call_1", SessionKey: "s1:main"})
	if err != nil {
		t.Fatalf("error = %v, want a rendered result", err)
	}
	if code, _ := v2Error(t, output); code != "cancelled" {
		t.Fatalf("output = %s", output)
	}
}

func TestProfileMessageTimeoutCancelsTheMessenger(t *testing.T) {
	settings := profileMessageSettings()
	settings.TimeoutMs = 20
	messenger := &fakeMessenger{reply: func(ctx context.Context) (string, error) {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(5 * time.Second):
			return "late", nil
		}
	}}
	output := callProfileMessageV2(t, settings, messenger, `{"profile":"dev/reviewer","message":"hi"}`)
	if code, msg := v2Error(t, output); code != "profile_timeout" || msg != "timed out after 20 ms" || v2HeadOf(t, output)["retry"] != true {
		t.Fatalf("output = %s", output)
	}
}

func TestProfileMessageBoundsTheReplyOnACharacterBoundary(t *testing.T) {
	settings := profileMessageSettings()
	settings.ResultMaxBytes = 11
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return strings.Repeat("é", 20), nil }}
	output := callProfileMessageV2(t, settings, messenger, `{"profile":"dev/reviewer","message":"hi"}`)
	if output != "{\"cut\":true}\n"+strings.Repeat("é", 5) {
		t.Fatalf("output = %s", output)
	}
}

func TestProfileMessageRejectsMissingOrBlankArguments(t *testing.T) {
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { t.Fatal("messenger called"); return "", nil }}
	for _, arguments := range []string{`{}`, `{"profile":"dev/reviewer"}`, `{"message":"hi"}`, `{"profile":"dev/reviewer","message":"  "}`, `{"profile":"","message":"hi"}`} {
		output := callProfileMessageV2(t, profileMessageSettings(), messenger, arguments)
		if code, _ := v2Error(t, output); code != "validation_failed" {
			t.Errorf("%s: output = %s", arguments, output)
		}
	}
}

func TestProfileMessageToolIsNotReadOnlyAndListsProfiles(t *testing.T) {
	tool, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, &fakeMessenger{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if tool.ReadOnly || tool.MayChangeFiles == nil || !tool.MayChangeFiles(map[string]any{}) {
		t.Fatalf("ReadOnly = %v, MayChangeFiles set = %v", tool.ReadOnly, tool.MayChangeFiles != nil)
	}
	if !strings.Contains(tool.Definition.Description, "dev/reviewer, team/coder") {
		t.Fatalf("description = %q", tool.Definition.Description)
	}
	if _, err := NewProfileMessageTool(profileMessageSettings(), profileMessageTargets, nil, nil); err == nil {
		t.Fatal("nil messenger accepted")
	}
}

// compact_after and context_trigger are config only: the model never sees them, so neither
// schema may carry them (a model must not be able to reset a profile).
func TestProfileMessageModelSchemaHasNoCompactAfter(t *testing.T) {
	if strings.Contains(string(profileMessageInputSchema), "compact_after") || strings.Contains(string(profileMessageInputSchema), "context_trigger") {
		t.Fatal("the in-code profile_message schema exposes compact_after or context_trigger to the model")
	}
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "profile_message.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "compact_after") || strings.Contains(string(data), "context_trigger") {
		t.Fatal("sample/tools/native/profile_message.json exposes compact_after or context_trigger to the model")
	}
}

func TestProfileMessageManifestMatchesTheInCodeSchemaAndNeedsAMessenger(t *testing.T) {
	manifest := filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "profile_message.json")
	data, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Tools []tools.Definition `json:"tools"`
	}
	if err := json.Unmarshal(data, &document); err != nil || len(document.Tools) != 1 {
		t.Fatalf("manifest: %v, %d tools", err, len(document.Tools))
	}
	same, err := sameJSON(document.Tools[0].InputSchema, profileMessageInputSchema)
	if err != nil || !same {
		t.Fatalf("manifest inputSchema differs from the in-code schema (err %v)", err)
	}
	settings := profileMessageSettings()
	config := sessionfs.SessionConfig{SettingPath: filepath.Join(t.TempDir(), "setting.json"), ToolDefinitionPaths: []string{manifest}, NativeProfileMessage: &settings, Profile: "main", Profiles: []string{"main", "dev/reviewer", "team/coder"}}
	catalog, err := BuildCatalog(config)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Definitions()) != 0 {
		t.Fatalf("offered without a messenger: %#v", catalog.Definitions())
	}
	catalog, err = BuildCatalogWith(config, CatalogDeps{Messenger: &fakeMessenger{}})
	if err != nil {
		t.Fatal(err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || definitions[0].ID != profileMessageToolID || !strings.Contains(definitions[0].Description, "dev/reviewer, team/coder") {
		t.Fatalf("definitions = %#v", definitions)
	}
}

// A profile with no other profile in its session still has a tool: it reaches other sessions,
// workspaces and remotes by address.
func TestProfileMessageToolWithoutSessionTargetsIsBuilt(t *testing.T) {
	if _, err := NewProfileMessageTool(profileMessageSettings(), nil, &fakeMessenger{}, nil); err != nil {
		t.Fatalf("error = %v", err)
	}
}

// The tool lists the other profiles of the session whose access admits a peer (the loader marks the
// others in AccessDeniedTargets); a denied one is still addressable and answered profile_denied by
// the messenger, the caller itself is unknown.
func TestProfileMessageCatalogListsSessionProfilesExceptDeniedAndCaller(t *testing.T) {
	settings := profileMessageSettings()
	settings.AccessDeniedTargets = map[string]bool{"team/coder": true}
	config := sessionfs.SessionConfig{
		SettingPath:          filepath.Join(t.TempDir(), "setting.json"),
		ToolDefinitionPaths:  []string{filepath.Join("..", "..", "..", "..", "sample", "tools", "native", "profile_message.json")},
		NativeProfileMessage: &settings,
		Profile:              "dev/main",
		Profiles:             []string{"dev/main", "dev/reviewer", "team/coder"},
	}
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }, deniedTargets: map[string]bool{"team/coder": true}}
	catalog, err := BuildCatalogWith(config, CatalogDeps{Messenger: messenger})
	if err != nil {
		t.Fatal(err)
	}
	definitions := catalog.Definitions()
	if len(definitions) != 1 || !strings.Contains(definitions[0].Description, " Profiles: dev/reviewer.") {
		t.Fatalf("definitions = %#v", definitions)
	}
	call := func(profile string) string {
		raw, err := catalog.ExecuteFunctionCall(context.Background(), json.RawMessage(`{"type":"function_call","call_id":"c","name":"profile_message","arguments":"{\"profile\":\"`+profile+`\",\"message\":\"hi\"}"}`), tools.ExecutionContext{SessionKey: "s1:main"})
		if err != nil {
			t.Fatal(err)
		}
		var item struct {
			Output string `json:"output"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			t.Fatal(err)
		}
		return item.Output
	}
	if out := call("dev/reviewer"); out != "{}\nok" {
		t.Fatalf("reviewer output = %q", out)
	}
	if out := call("team/coder"); v2HeadOf(t, out)["error"] != "profile_denied" {
		t.Fatalf("team/coder output = %s", out)
	}
	if out := call("dev/main"); v2HeadOf(t, out)["error"] != "unknown_profile" {
		t.Fatalf("main output = %s", out)
	}
}

func TestProfileMessagePassesTheQueueSettingsAndNamesWhatHoldsTheTarget(t *testing.T) {
	settings := profileMessageSettings()
	settings.BusyWaitMs = 250
	settings.MaxQueued = 3
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) {
		return "", &ProfileBusyError{HeldBy: "team/coder", Waited: 250 * time.Millisecond}
	}}
	output := callProfileMessageV2(t, settings, messenger, `{"profile":"dev/reviewer","message":"hi"}`)
	if messenger.request.QueueWait != 250*time.Millisecond || messenger.request.Timeout != 5*time.Second {
		t.Fatalf("queue wait %v, timeout %v; want 250ms and 5s", messenger.request.QueueWait, messenger.request.Timeout)
	}
	if messenger.request.MaxQueued != 3 {
		t.Fatalf("max queued = %d, want 3: busy_wait_ms lets a call without an async host queue inline", messenger.request.MaxQueued)
	}
	noWait := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	callProfileMessageV2(t, profileMessageSettings(), noWait, `{"profile":"dev/reviewer","message":"hi"}`)
	if noWait.request.MaxQueued != 0 {
		t.Fatalf("max queued = %d, want 0: with no async host and no busy_wait_ms nobody can collect a queued message", noWait.request.MaxQueued)
	}
	if code, msg := v2Error(t, output); code != "profile_busy" || msg != "held by team/coder" || v2HeadOf(t, output)["retry"] != true {
		t.Errorf("busy result wrong: %s", output)
	}

	plain := callProfileMessageV2(t, profileMessageSettings(), &fakeMessenger{reply: func(context.Context) (string, error) { return "", ErrProfileBusy }}, `{"profile":"dev/reviewer","message":"hi"}`)
	if code, msg := v2Error(t, plain); code != "profile_busy" || msg != "" {
		t.Errorf("plain busy text wrong: %s", plain)
	}
	full := callProfileMessageV2(t, profileMessageSettings(), &fakeMessenger{reply: func(context.Context) (string, error) { return "", &ProfileBusyError{QueueFull: 4} }}, `{"profile":"dev/reviewer","message":"hi"}`)
	if code, msg := v2Error(t, full); code != "profile_busy" || msg != "queue full (4)" {
		t.Errorf("queue full text wrong: %s", full)
	}
}

func TestProfileMessagePassesTheContextTriggerToTheMessenger(t *testing.T) {
	for _, want := range []sessionfs.ProfileMessageContextTrigger{
		{},
		{Action: sessionfs.ProfileMessageContextOff, After: 4},
		{Action: sessionfs.ProfileMessageContextCompact},
		{Action: sessionfs.ProfileMessageContextCompact, After: 5000},
		{Action: sessionfs.ProfileMessageContextReset},
		{Action: sessionfs.ProfileMessageContextReset, After: 9},
	} {
		settings := profileMessageSettings()
		settings.ContextTrigger = want
		messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
		callProfileMessage(t, settings, messenger, `{"profile":"dev/reviewer","message":"hi"}`)
		if messenger.contextTrigger != want {
			t.Fatalf("messenger got %+v, want %+v", messenger.contextTrigger, want)
		}
	}
}

func TestProfileMessageModelReachesTheMessengerAndARefusalIsInvalidInput(t *testing.T) {
	settings := profileMessageSettings()
	settings.ModelChoice = true
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	callProfileMessageV2(t, settings, messenger, `{"profile":"dev/reviewer","message":"check it","model":"  openai/large@high "}`)
	if messenger.request.Model != "openai/large@high" {
		t.Fatalf("model = %q", messenger.request.Model)
	}
	messenger = &fakeMessenger{prepareErr: &ProfileModelError{Model: "openai/huge", Message: "not listed"}}
	output := callProfileMessageV2(t, settings, messenger, `{"profile":"dev/reviewer","message":"check it","model":"openai/huge"}`)
	if code, msg := v2Error(t, output); code != "model_unavailable" || msg != "not listed" {
		t.Fatalf("output = %s", output)
	}
	messenger = &fakeMessenger{reply: func(context.Context) (string, error) { return "ok", nil }}
	output = callProfileMessageV2(t, settings, messenger, `{"profile":"remote:far/s/dev/coder","message":"x","model":"openai/large"}`)
	if code, _ := v2Error(t, output); code != "model_unavailable" || messenger.request.Message != "" {
		t.Fatalf("remote with a model: %s", output)
	}
}

// A context_trigger that was due and could not run ends the message as its own failure: the
// code names it, the text says nothing was sent and carries only the client-safe reason (the
// cause, which may name files, stays out), for a call that waits and for one that starts late.
func TestProfileMessageContextTriggerFailureIsItsOwnClientSafeFailure(t *testing.T) {
	cause := errors.New("remove session cache \"/secret/path/usage-cache.json\": permission denied")
	failing := &ContextTriggerError{Action: "reset", Reason: "the reset failed", Err: cause}
	messenger := &fakeMessenger{reply: func(context.Context) (string, error) { return "", failing }}
	output := callProfileMessageV2(t, profileMessageSettings(), messenger, `{"profile":"dev/reviewer","message":"check it"}`)
	if code, msg := v2Error(t, output); code != "context_trigger_failed" || msg != "reset: the reset failed" {
		t.Fatalf("output = %s", output)
	}
	if strings.Contains(output, "/secret/path") || strings.Contains(output, "permission denied") {
		t.Fatalf("the cause leaked into the tool result:\n%s", output)
	}
	if !errors.Is(failing, cause) {
		t.Fatal("ContextTriggerError does not unwrap to its cause")
	}
}
