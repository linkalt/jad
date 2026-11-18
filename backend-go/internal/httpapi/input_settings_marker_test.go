package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/session"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// markerStore is a real transcript store whose file the test can read back.
func markerStore(t *testing.T) (*transcript.TurnStore, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "messages.jsonl")
	journal, err := transcript.NewJournal(path, transcript.DurabilityProcess)
	if err != nil {
		t.Fatal(err)
	}
	store, err := transcript.NewTurnStore(journal, filepath.Join(dir, "staging"), transcript.TurnStoreOptions{MaxItemBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	return store, path
}

// canonicalRow normalizes the stored file the way every canonical read does and returns the
// row with the given id.
func canonicalRow(t *testing.T, path, id string) webui.Message {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var records []webui.TranscriptRecord
	var offset int64
	for _, line := range strings.SplitAfter(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			records = append(records, webui.TranscriptRecord{Offset: offset, Prefix: "o", Raw: json.RawMessage(strings.TrimSpace(line))})
		}
		offset += int64(len(line))
	}
	messages, err := webui.NormalizeTranscript(records)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.ID == id {
			return message
		}
	}
	t.Fatalf("no canonical row %q in %d rows", id, len(messages))
	return webui.Message{}
}

// markerFrames runs one input through the real executor path and returns the input frame as
// first received, as replayed to a running reattach, and as replayed after the run ended, in
// that order, each with its ordered event names.
func markerFrames(t *testing.T, persisted *session.PersistedInput, maxQueue int) (first, reattach, terminal streamEvent, names [3]string) {
	t.Helper()
	handler := testHandler(t, &fakeResolver{}, Config{
		APIToken: testAPIToken, MaxBodyBytes: 4096, SSEMaxBufferedBytes: maxQueue, RunStateRetention: time.Minute,
	})
	defer handler.Close()
	run, err := handler.runs.begin("canonical-marker\x00", "web-marker-turn")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	accepted := make(chan struct{})
	runner := runnerFunc(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
		options.OnInputAccepted(*persisted)
		close(accepted)
		<-release
		return session.RunResult{}, errors.New("later provider error")
	})
	liveQueue := run.subscribe()
	defer run.detach(liveQueue)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		handler.executeRun(run, runner, json.RawMessage(`"input"`))
	}()
	<-accepted
	pending := run.beginSubscribe()
	pending.finish()
	close(release)
	<-finished

	input := func(label string, events []streamEvent) streamEvent {
		t.Helper()
		var found []streamEvent
		for _, event := range events {
			if event.name == "input" {
				found = append(found, event)
			}
		}
		if len(found) != 1 {
			t.Fatalf("%s: %d input frames in %s, want exactly 1", label, len(found), pendingEventNames(events))
		}
		return found[0]
	}
	liveEvents := drainUntilDone(liveQueue)
	reattachEvents := drainUntilDone(pending.queue)
	terminalQueue := run.subscribe()
	defer run.detach(terminalQueue)
	terminalEvents := drainUntilDone(terminalQueue)
	names = [3]string{pendingEventNames(liveEvents), pendingEventNames(reattachEvents), pendingEventNames(terminalEvents)}
	return input("first", liveEvents), input("reattach", reattachEvents), input("terminal", terminalEvents), names
}

func markerSettings(t *testing.T, event streamEvent) (map[string]any, *webui.MessageSettings) {
	t.Helper()
	body := decodeStreamEventMap(t, event)
	raw, ok := body["settings"]
	if !ok {
		return body, nil
	}
	data, _ := json.Marshal(raw)
	var settings webui.MessageSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		t.Fatal(err)
	}
	return body, &settings
}

func appendInitiating(t *testing.T, prefs transcript.MetadataPreferences, requested, prepared *transcript.SettingsMeta) (*session.PersistedInput, string) {
	t.Helper()
	store, path := markerStore(t)
	persisted, err := session.PersistInitiatingInputWithMeta(store, json.RawMessage(`"hello"`), nil, nil, prefs,
		transcript.InputMeta{Settings: requested, UI: &transcript.UIMeta{TurnID: "web-marker-turn", Kind: transcript.MetaKindUser}}, prepared)
	if err != nil {
		t.Fatal(err)
	}
	if !persisted.HasMessage {
		t.Fatal("no visible message appended")
	}
	return persisted, path
}

// The marker publishes what the canonical row of the same record projects: the admitted
// primary selection once, before any provider frame, identically for the first receipt, a
// reattach while the run is running and a replay after it ended.
func TestInputMarkerCarriesTheAdmittedSelectionOfTheFirstVisibleRow(t *testing.T) {
	prefs := transcript.MetadataPreferences{TurnSettings: true, UIHints: true}
	requested := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias@high"}
	for name, effort := range map[string]string{"effort": "high", "explicit none": "none", "no effort": ""} {
		t.Run(name, func(t *testing.T) {
			prepared := &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, Provider: "anthropic", Model: "claude-x", ReasoningEffort: effort}
			persisted, path := appendInitiating(t, prefs, requested, prepared)
			first, reattach, terminal, names := markerFrames(t, persisted, 1<<20)
			// The input frame follows the run summary at once, before the terminal frames, in the
			// original stream, at a reattach to the running run and in the terminal replay.
			for label, got := range map[string]string{"first": names[0], "terminal": names[2]} {
				if got != "run,input,error,done" {
					t.Fatalf("%s events = %s", label, got)
				}
			}
			if !strings.HasPrefix(names[1], "run,input") {
				t.Fatalf("reattach events = %s", names[1])
			}
			body, settings := markerSettings(t, first)
			if settings == nil || settings.Provider != "anthropic" || settings.Model != "claude-x" || settings.Scope != "prepared_primary" {
				t.Fatalf("marker = %v", body)
			}
			row := canonicalRow(t, path, body["message_id"].(string))
			if !reflect.DeepEqual(row.Settings, settings) {
				t.Fatalf("marker settings %+v differ from the canonical row's %+v", settings, row.Settings)
			}
			if effort == "" && settings.Reasoning != nil || effort != "" && (settings.Reasoning == nil || settings.Reasoning.Effort != effort) {
				t.Fatalf("effort %q projected as %+v", effort, settings.Reasoning)
			}
			if string(first.frame) != string(reattach.frame) || string(first.frame) != string(terminal.frame) {
				t.Fatalf("frames differ:\n%s\n%s\n%s", first.frame, reattach.frame, terminal.frame)
			}
			for _, secret := range []string{"alias", `"model_ref"`, "profile", "model_path"} {
				if strings.Contains(string(first.frame), secret) {
					t.Fatalf("marker leaked %q: %s", secret, first.frame)
				}
			}
		})
	}
}

// Any input that does not admit a whole primary pair keeps the marker's keys exactly.
func TestInputMarkerWithoutAnAdmittedSelectionKeepsItsKeys(t *testing.T) {
	prefs := transcript.MetadataPreferences{TurnSettings: true, UIHints: true}
	requested := &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: "alias@high"}
	prepared := &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, Provider: "anthropic", Model: "claude-x"}
	wantKeys := []string{"turn_id", "has_message", "message_id"}

	realCases := map[string]func(t *testing.T) *session.PersistedInput{
		"settings policy off": func(t *testing.T) *session.PersistedInput {
			persisted, _ := appendInitiating(t, transcript.MetadataPreferences{UIHints: true}, requested, prepared)
			return persisted
		},
		"requested only": func(t *testing.T) *session.PersistedInput {
			persisted, _ := appendInitiating(t, prefs, requested, nil)
			return persisted
		},
		"byte cap suppresses the pair": func(t *testing.T) *session.PersistedInput {
			persisted, _ := appendInitiating(t, transcript.MetadataPreferences{TurnSettings: true, UIHints: true, MaxBytes: 40}, requested, prepared)
			return persisted
		},
	}
	for name, build := range realCases {
		t.Run(name, func(t *testing.T) {
			persisted := build(t)
			if persisted.Settings.Provider != "" || persisted.Settings.Model != "" {
				t.Fatalf("append admitted a pair: %+v", persisted.Settings)
			}
			first, reattach, terminal, _ := markerFrames(t, persisted, 1<<20)
			body, settings := markerSettings(t, first)
			assertMapKeys(t, body, wantKeys...)
			if settings != nil || string(first.frame) != string(reattach.frame) || string(first.frame) != string(terminal.frame) {
				t.Fatalf("frames: %s | %s | %s", first.frame, reattach.frame, terminal.frame)
			}
		})
	}

	pair := func(scope transcript.MetaScope, provider, model string) transcript.SettingsMeta {
		return transcript.SettingsMeta{Scope: scope, Provider: provider, Model: model}
	}
	typedCases := map[string]session.PersistedInput{
		"invisible batch with a pair":  {HasMessage: false, MessageOffset: 9, Settings: pair(transcript.MetaScopePreparedPrimary, "p", "m")},
		"requested scope with a pair":  {HasMessage: true, MessageOffset: 9, Settings: pair(transcript.MetaScopeRequested, "p", "m")},
		"provider without model":       {HasMessage: true, MessageOffset: 9, Settings: pair(transcript.MetaScopePreparedPrimary, "p", "")},
		"model without provider":       {HasMessage: true, MessageOffset: 9, Settings: pair(transcript.MetaScopePreparedPrimary, "", "m")},
		"no settings at all":           {HasMessage: true, MessageOffset: 9},
		"scope-less pair is no choice": {HasMessage: true, MessageOffset: 9, Settings: pair("", "p", "m")},
	}
	for name, persisted := range typedCases {
		t.Run(name, func(t *testing.T) {
			persisted := persisted
			keys := wantKeys
			if !persisted.HasMessage {
				keys = []string{"turn_id", "has_message"}
			}
			first, reattach, terminal, _ := markerFrames(t, &persisted, 1<<20)
			body, settings := markerSettings(t, first)
			assertMapKeys(t, body, keys...)
			if settings != nil || string(first.frame) != string(reattach.frame) || string(first.frame) != string(terminal.frame) {
				t.Fatalf("frames: %s | %s | %s", first.frame, reattach.frame, terminal.frame)
			}
		})
	}
}

// At the smallest supported SSE budget the longest admitted pair still publishes and replays
// with the run summary; an effort that is only transcript-admissible drops by itself, in the
// marker and in the canonical row alike.
func TestInputMarkerFitsTheSmallestSSEBudget(t *testing.T) {
	prefs := transcript.MetadataPreferences{TurnSettings: true, UIHints: true}
	provider := strings.Repeat("p", 64)
	model := strings.Repeat("m", 256)
	for name, tc := range map[string]struct {
		effort     string
		wantEffort bool
	}{
		"longest accepted effort": {strings.Repeat("e", webui.MaxUserEffortBytes), true},
		"over-limit effort":       {strings.Repeat("e", webui.MaxUserEffortBytes+1), false},
		"very long effort":        {strings.Repeat("e", 3000), false},
		"unsuitable characters":   {"high effort", false},
	} {
		t.Run(name, func(t *testing.T) {
			prepared := &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, Provider: provider, Model: model, ReasoningEffort: tc.effort}
			persisted, path := appendInitiating(t, prefs, nil, prepared)
			if persisted.Settings.ReasoningEffort != tc.effort || persisted.Settings.Model != model {
				t.Fatalf("the transcript did not admit the selection: %+v", persisted.Settings)
			}
			if data, _ := os.ReadFile(path); !strings.Contains(string(data), tc.effort) {
				t.Fatal("the stored record lost the effort")
			}
			first, reattach, terminal, names := markerFrames(t, persisted, 1024)
			for _, got := range names {
				if !strings.HasPrefix(got, "run,input") {
					t.Fatalf("frames lost at the minimum budget: %v", names)
				}
			}
			_, settings := markerSettings(t, first)
			if settings == nil || settings.Provider != provider || settings.Model != model {
				t.Fatalf("pair lost: %s", first.frame)
			}
			if (settings.Reasoning != nil) != tc.wantEffort {
				t.Fatalf("reasoning = %+v, want present=%v", settings.Reasoning, tc.wantEffort)
			}
			row := canonicalRow(t, path, decodeStreamEventMap(t, first)["message_id"].(string))
			if !reflect.DeepEqual(row.Settings, settings) {
				t.Fatalf("canonical %+v differs from marker %+v", row.Settings, settings)
			}
			if string(first.frame) != string(reattach.frame) || string(first.frame) != string(terminal.frame) {
				t.Fatalf("frames differ at the minimum budget")
			}
			t.Logf("input frame %d bytes", len(first.frame))
		})
	}
}
