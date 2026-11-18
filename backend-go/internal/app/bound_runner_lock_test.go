package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/transcript"
)

// The run loads its model once, before the input is stored: the input accepted is already
// stored with the locked provider and model ID, no provider has been called, and an edit of the
// model file made while the input is accepted changes neither the stored lock nor the model the
// provider is asked (a second read after the append would send the edited one). The own model is
// the copy read when the run started; the shared model file is read once, for both.
func TestInputLocksTheModelTheRunIsDispatchedWith(t *testing.T) {
	for _, tc := range []struct {
		name, override string
		edit           func(workspace, home string) (path, content string)
		wantModel      string
	}{
		{"shared model", "openai/other", func(_, home string) (string, string) {
			return filepath.Join(home, ".jad", "models", "openai", "other.json"), `{"provider":"openai","model":"gpt-edited","api_key_env":"OTHER_KEY"}`
		}, "gpt-other"},
		{"own model", "", func(workspace, _ string) (string, string) {
			return pinOwnModel(workspace, "fast"), pinOwnModelFile("global:openai/other", "0.9")
		}, "gpt-test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &recordingProvider{}
			service, workspace := pinWorkspace(t, provider, `{}`)
			home := filepath.Join(filepath.Dir(workspace), "home")
			writeWorkspaceTestFile(t, filepath.Join(workspace, ".jad", "profiles", "dev", "coder.json"), `{"models":["openai/default","openai/other","profile:openai/fast"],"model_default":"profile:openai/fast"}`)
			resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", tc.override)
			if err != nil {
				t.Fatal(err)
			}
			bound, ok := resolved.Runner.(boundRunner)
			if !ok {
				t.Fatalf("runner is %T, want boundRunner", resolved.Runner)
			}
			var (
				accepted session.PersistedInput
				stored   *transcript.SettingsMeta
				calls    int
				before   int
			)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, err := bound.Run(ctx, json.RawMessage(`"hello"`), session.RunOptions{
				OnInputAccepted: func(persisted session.PersistedInput) {
					calls++
					accepted = persisted
					before = len(provider.requests())
					records := metaRecords(t, bound.config.MessagesPath)
					if len(records) != 1 {
						t.Errorf("records at acceptance = %d, want the input", len(records))
						return
					}
					stored = records[0].meta.Settings
					path, content := tc.edit(workspace, home)
					writeWorkspaceTestFile(t, path, content)
				},
			}); err != nil {
				t.Fatal(err)
			}
			if calls != 1 || before != 0 {
				t.Fatalf("acceptance calls = %d, provider requests at acceptance = %d", calls, before)
			}
			if accepted.Settings.Scope != transcript.MetaScopePreparedPrimary || accepted.Settings.Provider != "openai" || accepted.Settings.Model != tc.wantModel {
				t.Fatalf("accepted settings = %+v, want the locked openai/%s", accepted.Settings, tc.wantModel)
			}
			if stored == nil || *stored != accepted.Settings {
				t.Fatalf("stored settings at acceptance = %+v, accepted %+v", stored, accepted.Settings)
			}
			requests := provider.requests()
			if len(requests) != 1 {
				t.Fatalf("provider requests = %d, want 1", len(requests))
			}
			var dispatched string
			if err := json.Unmarshal(requests[0]["model"], &dispatched); err != nil {
				t.Fatal(err)
			}
			if dispatched != tc.wantModel {
				t.Fatalf("dispatched model = %q, want the locked %q", dispatched, tc.wantModel)
			}
			records := metaRecords(t, bound.config.MessagesPath)
			if got := records[0].meta.Settings; got == nil || *got != accepted.Settings {
				t.Fatalf("stored settings after the run = %+v, accepted %+v", got, accepted.Settings)
			}
		})
	}
}

// Whatever the preparation does after the input is accepted, the record keeps what the model
// load decided: a credential failure leaves the lock, a failed model load leaves the requested
// settings (and the load error itself, not a later one, ends the run after the acceptance), and
// a profile without turn_settings writes none. The acceptance and its offset describe the first
// visible user record of an input with two.
func TestAcceptedInputReportsTheLockAndTheFirstVisibleRecord(t *testing.T) {
	const twoVisible = `[{"type":"message","role":"user","content":[{"type":"input_text","text":"first of two"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"second of two"}]}]`
	lockedSmall := locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small")
	for _, tc := range []struct {
		name, model string
		settings    bool
		want        *transcript.SettingsMeta
		credential  bool
	}{
		{"credential failure locks", `{"provider":"openai","model":"model-small","api_key_env":"FIXTURE_UNSET_KEY"}`, true, lockedSmall, true},
		{"load failure keeps the request", `{"provider":"openai","api_key_env":"not a name"}`, true, requested("openai/small", "", transcript.MetaModeNormal), false},
		{"opt-out writes none", `{"provider":"openai","model":"model-small","api_key_env":"FIXTURE_UNSET_KEY"}`, false, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLayoutFixture(t)
			bound := resolveParked(t, f, "dev/coder", "", func(config *sessionfs.SessionConfig) {
				config.Persistence.Meta = sessionfs.PersistenceMeta{UserTimestamp: true, TurnSettings: tc.settings, UIHints: true, MaxBytes: 4096}
			})
			f.overwrite(t, "models/openai/small.json", tc.model)
			run := func(input string) (session.PersistedInput, int, error) {
				var (
					accepted session.PersistedInput
					calls    int
				)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := bound.Run(ctx, json.RawMessage(input), session.RunOptions{OnInputAccepted: func(persisted session.PersistedInput) {
					accepted = persisted
					calls++
				}})
				return accepted, calls, err
			}
			if _, _, err := run(`"earlier"`); err == nil {
				t.Fatal("the first run did not fail")
			}
			accepted, calls, err := run(twoVisible)
			if err == nil || calls != 1 {
				t.Fatalf("run error = %v, acceptance calls = %d: the failure must follow the acceptance", err, calls)
			}
			// The two failures have different origins: the credential check of the prepared run is
			// a 422 status error naming the unset variable; the model load failure is the config
			// error of the model file (here: no model name) and carries neither.
			var status *httpapi.StatusError
			isStatus := errors.As(err, &status)
			if tc.credential {
				if !isStatus || status.Code != http.StatusUnprocessableEntity || !strings.Contains(status.Message, "FIXTURE_UNSET_KEY") {
					t.Fatalf("run error = %v, want the 422 credential failure naming FIXTURE_UNSET_KEY", err)
				}
			} else if isStatus || !strings.Contains(err.Error(), "model must be a non-empty string") || strings.Contains(err.Error(), "FIXTURE_UNSET_KEY") {
				t.Fatalf("run error = %v, want the model load failure (model must be a non-empty string), not the credential one", err)
			}
			data, readErr := os.ReadFile(bound.config.MessagesPath)
			if readErr != nil {
				t.Fatal(readErr)
			}
			marker := strings.Index(string(data), `"text":"first of two"`)
			if marker < 0 {
				t.Fatalf("the first visible user record is missing from the transcript:\n%s", data)
			}
			first := strings.LastIndex(string(data[:marker]), "\n") + 1
			if first == 0 {
				t.Fatalf("the first visible user record has no record before it, so its offset proves nothing:\n%s", data)
			}
			if !accepted.HasMessage || accepted.MessageOffset != int64(first) {
				t.Fatalf("accepted offset = %d (has message %v), the first visible record starts at %d", accepted.MessageOffset, accepted.HasMessage, first)
			}
			records := metaRecords(t, bound.config.MessagesPath)
			only := func(text string) metaRecord {
				t.Helper()
				found := recordsWith(records, text)
				if len(found) != 1 {
					t.Fatalf("%d stored records contain %q, want exactly one", len(found), text)
				}
				return found[0]
			}
			checkSettings := func(label string, record metaRecord, want *transcript.SettingsMeta) {
				t.Helper()
				switch {
				case want == nil && record.meta.Settings != nil:
					t.Errorf("%s settings %+v, want none", label, *record.meta.Settings)
				case want != nil && (record.meta.Settings == nil || *record.meta.Settings != *want):
					t.Errorf("%s settings %+v, want %+v", label, record.meta.Settings, *want)
				}
			}
			checkSettings("first", only("first of two"), tc.want)
			checkSettings("second", only("second of two"), nil)
			if tc.want == nil {
				if accepted.Settings != (transcript.SettingsMeta{}) {
					t.Errorf("accepted settings = %+v, want none", accepted.Settings)
				}
			} else if accepted.Settings != *tc.want {
				t.Errorf("accepted settings = %+v, want %+v", accepted.Settings, *tc.want)
			}
		})
	}
}

// Two messages to one profile, each naming its own model, lock their own selection: the
// target's run loads the model of its request, and its record follows the target's own policy
// (here no stored time) rather than the caller's.
func TestDelegatedTargetLocksTheModelOfEachRequest(t *testing.T) {
	f := newLayoutFixture(t)
	f.overwrite(t, "profiles/review/reviewer.json", `{"models":["openai/small","openai/large"],"toolset":"coding/none","settings":{"persistence":{"meta":{"user_timestamp":false}}}}`)
	messenger := profileMessenger{resolver: f.service.resolver}
	ctx, cancel := context.WithTimeout(callerContext(t, f, context.Background()), 20*time.Second)
	defer cancel()
	for _, call := range []struct{ message, model string }{{"ask small", "openai/small"}, {"ask large", "openai/large"}} {
		if _, err := messenger.send(ctx, native.ProfileMessageRequest{OwnerKey: profileMessageOwner, Target: "review/reviewer", Message: call.message, Model: call.model}); err != nil {
			t.Fatal(err)
		}
	}
	records := metaRecords(t, boundRunnerOf(t, f, "review/reviewer").config.MessagesPath)
	for message, want := range map[string]*transcript.SettingsMeta{
		"ask small": locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small"),
		"ask large": locked("openai/large", "", transcript.MetaModeNormal, "openai", "model-large"),
	} {
		found := recordsWith(records, message)
		if len(found) != 1 {
			t.Fatalf("%q: %d records", message, len(found))
		}
		if found[0].meta.StoredAt != "" {
			t.Errorf("%q: stored_at %q, the target does not stamp", message, found[0].meta.StoredAt)
		}
		if got := found[0].meta.Settings; got == nil || *got != *want {
			t.Errorf("%q: settings %+v, want %+v", message, got, *want)
		}
	}
}

// The offered lock is the loaded model's provider and model ID with the effort that load applied
// (empty for a provider default, "none" when chosen) and the selector and mode of the request.
func TestPreparedSettingsOfALoadedModel(t *testing.T) {
	request := requested("alias", "", transcript.MetaModePlan)
	for _, effort := range []string{"", "none", "high"} {
		loaded := sessionfs.SessionConfig{Model: sessionfs.Model{Provider: "anthropic", Name: "claude-x", Effort: effort}}
		got := preparedSettings(request, loaded)
		if want := locked("alias", effort, transcript.MetaModePlan, "anthropic", "claude-x"); *got != *want {
			t.Errorf("effort %q: %+v, want %+v", effort, *got, *want)
		}
	}
	if request.Scope != transcript.MetaScopeRequested || request.Provider != "" || request.Model != "" {
		t.Errorf("the request was changed: %+v", *request)
	}
}
