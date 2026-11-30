package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
)

// metaRecord is one messages.jsonl record and its typed __agent_meta.
type metaRecord struct {
	line string
	user bool
	has  bool
	meta transcript.RecordMeta
}

func metaRecords(t *testing.T, path string) []metaRecord {
	t.Helper()
	var records []metaRecord
	for _, line := range readLines(t, path) {
		records = append(records, metaRecord{
			line: line,
			user: strings.HasPrefix(line, `{"type":"message","role":"user"`),
			has:  strings.Contains(line, `"`+transcript.MetaField+`"`),
			meta: transcript.ReadMeta([]byte(line)),
		})
	}
	return records
}

// recordsWith returns the records whose line contains text.
func recordsWith(records []metaRecord, text string) []metaRecord {
	var found []metaRecord
	for _, record := range records {
		if strings.Contains(record.line, text) {
			found = append(found, record)
		}
	}
	return found
}

// checkMeta fails unless record has exactly the stored time (when stamped), settings and UI hint.
func checkMeta(t *testing.T, label string, record metaRecord, stamped bool, settings *transcript.SettingsMeta, ui *transcript.UIMeta) {
	t.Helper()
	if !record.user {
		t.Fatalf("%s: not a user record: %s", label, record.line)
	}
	if (record.meta.StoredAt != "") != stamped {
		t.Errorf("%s: stored_at %q, want stamped=%v: %s", label, record.meta.StoredAt, stamped, record.line)
	}
	switch {
	case settings == nil && record.meta.Settings != nil:
		t.Errorf("%s: settings %+v, want none: %s", label, *record.meta.Settings, record.line)
	case settings != nil && (record.meta.Settings == nil || *record.meta.Settings != *settings):
		t.Errorf("%s: settings %+v, want %+v: %s", label, record.meta.Settings, *settings, record.line)
	}
	switch {
	case ui == nil && record.meta.UI != nil:
		t.Errorf("%s: ui %+v, want none: %s", label, *record.meta.UI, record.line)
	case ui != nil && (record.meta.UI == nil || *record.meta.UI != *ui):
		t.Errorf("%s: ui %+v, want %+v: %s", label, record.meta.UI, *ui, record.line)
	}
	if record.has != (stamped || settings != nil || ui != nil) {
		t.Errorf("%s: %s present=%v: %s", label, transcript.MetaField, record.has, record.line)
	}
}

func requested(modelRef, effort string, mode transcript.MetaMode) *transcript.SettingsMeta {
	return &transcript.SettingsMeta{Scope: transcript.MetaScopeRequested, ModelRef: modelRef, ReasoningEffort: effort, Mode: mode}
}

// locked is the settings of an initiating input whose run loaded its model: the requested
// selector and mode with the locked primary selection (provider and model ID) and the effort
// that load applied.
func locked(modelRef, effort string, mode transcript.MetaMode, provider, model string) *transcript.SettingsMeta {
	return &transcript.SettingsMeta{Scope: transcript.MetaScopePreparedPrimary, ModelRef: modelRef, ReasoningEffort: effort, Mode: mode, Provider: provider, Model: model}
}

func uiHint(turnID, clientMessageID string, kind transcript.MetaKind) *transcript.UIMeta {
	return &transcript.UIMeta{TurnID: turnID, ClientMessageID: clientMessageID, Kind: kind}
}

// userUI is the hint of an initiating input run without a turn ID or a token.
var userUI = uiHint("", "", transcript.MetaKindUser)

// resolveParked resolves profile of the layout fixture's session with its settings changed by
// adjust: the changed config is parked where Resolve takes a just-loaded config.
func resolveParked(t *testing.T, f *layoutFixture, profile, modelPath string, adjust func(*sessionfs.SessionConfig)) boundRunner {
	t.Helper()
	backdate(t, f.root)
	backdate(t, f.global)
	location, err := sessionfs.Resolve(f.service.resolver.currentRoots(), "local:demo")
	if err != nil {
		t.Fatal(err)
	}
	config, stamp, err := sessionfs.LoadSessionSettingsStamped(location, profile, modelPath)
	if err != nil {
		t.Fatal(err)
	}
	adjust(&config)
	f.service.resolver.lockedConfigs.put(
		lockedConfigKey{file: location.File, profile: profile, modelPath: modelPath},
		lockedConfig{config: config, stamp: stamp, loaded: time.Now()},
	)
	resolved, err := f.service.resolver.Resolve(context.Background(), "local:demo", profile, modelPath)
	if err != nil {
		t.Fatal(err)
	}
	bound, ok := resolved.Runner.(boundRunner)
	if !ok {
		t.Fatalf("runner is %T, want boundRunner", resolved.Runner)
	}
	if bound.config.Persistence.Meta != config.Persistence.Meta {
		t.Fatalf("the parked config was not used: meta %+v, want %+v", bound.config.Persistence.Meta, config.Persistence.Meta)
	}
	return bound
}

func runBound(t *testing.T, bound boundRunner, input string, options session.RunOptions) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := bound.Run(ctx, json.RawMessage(input), options); err != nil {
		t.Fatal(err)
	}
}

// Profiles that differ only in persistence.meta share one store whichever opens it first, also
// when both open it at once: the stores are metadata-neutral. A real persistence difference is
// still refused.
func TestStoresAreSharedWhatEverPersistenceMetaSays(t *testing.T) {
	open := func(t *testing.T, gate chan struct{}, entered chan struct{}) *Resolver {
		return storeTestResolver(t, func(config sessionfs.SessionConfig, options transcript.TurnStoreOptions, durability transcript.DurabilityMode) (*sharedSession, error) {
			if options.UserTimestamp || options.MetaMaxBytes != 0 {
				t.Errorf("store opened with metadata options %+v", options)
			}
			if entered != nil {
				close(entered)
				<-gate
			}
			return fakeSession(config, options, durability), nil
		})
	}
	dir := t.TempDir()
	defaults := storeTestConfig(dir)
	defaults.Persistence.Meta = sessionfs.PersistenceMeta{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 4096}
	off := defaults
	off.Persistence.Meta = sessionfs.PersistenceMeta{MaxBytes: 64}
	for name, order := range map[string][2]sessionfs.SessionConfig{"defaults first": {defaults, off}, "off first": {off, defaults}} {
		t.Run(name, func(t *testing.T) {
			resolver := open(t, nil, nil)
			first, releaseFirst, err := resolver.sharedStore(order[0])
			if err != nil {
				t.Fatal(err)
			}
			defer releaseFirst()
			second, releaseSecond, err := resolver.sharedStore(order[1])
			if err != nil {
				t.Fatalf("second profile refused: %v", err)
			}
			defer releaseSecond()
			if first != second {
				t.Fatal("the profiles got different stores for one transcript")
			}
		})
	}
	t.Run("concurrent", func(t *testing.T) {
		gate, entered := make(chan struct{}), make(chan struct{})
		resolver := open(t, gate, entered)
		results := make([]*sharedSession, 2)
		errs := make([]error, 2)
		var done sync.WaitGroup
		for index, config := range []sessionfs.SessionConfig{defaults, off} {
			done.Add(1)
			go func() {
				defer done.Done()
				var release func()
				results[index], release, errs[index] = resolver.sharedStore(config)
				release()
			}()
			if index == 0 {
				<-entered // the second caller finds the first one's open in progress
			}
		}
		close(gate)
		done.Wait()
		if errs[0] != nil || errs[1] != nil || results[0] != results[1] || results[0] == nil {
			t.Fatalf("concurrent opens: %v %v, same=%v", errs[0], errs[1], results[0] == results[1])
		}
	})
	for name, change := range map[string]func(*sessionfs.SessionConfig){
		"durability":        func(c *sessionfs.SessionConfig) { c.Persistence.Durability = "fsync" },
		"max item bytes":    func(c *sessionfs.SessionConfig) { c.Persistence.MaxItemBytes = 99 },
		"response metadata": func(c *sessionfs.SessionConfig) { c.Persistence.ResponseMetadata = "full" },
		"staging":           func(c *sessionfs.SessionConfig) { c.StagingDir = filepath.Join(dir, "other-staging") },
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			resolver := open(t, nil, nil)
			if _, release, err := resolver.sharedStore(defaults); err != nil {
				t.Fatal(err)
			} else {
				defer release()
			}
			other := off
			change(&other)
			var status *httpapi.StatusError
			if _, _, err := resolver.sharedStore(other); !errors.As(err, &status) || status.Code != http.StatusUnprocessableEntity {
				t.Fatalf("error = %v, want the 422 of incompatible persistence settings", err)
			}
		})
	}
}

// Owners that share one transcript each record with their own persistence.meta, with mixed caps:
// the reviewer opens the store and the coder shares it, no owner inherits a flag or a cap from the
// store or from the owner before it, and a later run gets a fresh requested-settings value.
func TestOwnersOfOneTranscriptRecordWithTheirOwnPolicy(t *testing.T) {
	f := newLayoutFixture(t)
	coderConfig := boundRunnerOf(t, f, "dev/coder").config
	reviewer := func(meta sessionfs.PersistenceMeta) boundRunner {
		return resolveParked(t, f, "review/reviewer", "", func(config *sessionfs.SessionConfig) {
			config.StoragePaths, config.MessagesPath, config.StagingDir = coderConfig.StoragePaths, coderConfig.MessagesPath, coderConfig.StagingDir
			config.Persistence.Meta = meta
		})
	}
	// The reviewer opens the shared store first, with the timestamp off and settings on.
	runBound(t, reviewer(sessionfs.PersistenceMeta{TurnSettings: true, UIHints: true, MaxBytes: 4096}), `"r1 settings only"`, session.RunOptions{})
	runBound(t, boundRunnerOf(t, f, "dev/coder"), `"c1 defaults"`, session.RunOptions{})
	// A cap too small for the settings keeps the stored time and leaves the settings out.
	runBound(t, reviewer(sessionfs.PersistenceMeta{UserTimestamp: true, TurnSettings: true, UIHints: true, MaxBytes: 64}), `"r2 small cap"`, session.RunOptions{})
	runBound(t, reviewer(sessionfs.PersistenceMeta{MaxBytes: 4096}), `"r3 all off"`, session.RunOptions{})
	runBound(t, boundRunnerOf(t, f, "dev/coder"), `"c2 defaults again"`, session.RunOptions{})

	records := metaRecords(t, coderConfig.MessagesPath)
	coderSettings := locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small")
	reviewerSettings := locked("openai/large", "", transcript.MetaModeNormal, "openai", "model-large")
	for _, want := range []struct {
		text     string
		stamped  bool
		settings *transcript.SettingsMeta
		ui       *transcript.UIMeta
	}{
		{"r1 settings only", false, reviewerSettings, userUI},
		{"c1 defaults", true, coderSettings, userUI},
		{"r2 small cap", true, nil, nil}, // the stored time alone fits in 64 bytes
		{"r3 all off", false, nil, nil},
		{"c2 defaults again", true, coderSettings, userUI},
	} {
		found := recordsWith(records, want.text)
		if len(found) != 1 {
			t.Fatalf("%q: %d records", want.text, len(found))
		}
		checkMeta(t, want.text, found[0], want.stamped, want.settings, want.ui)
	}
	respCount := 0
	respHas := make([]bool, 0, 5)
	for _, record := range records {
		if strings.HasPrefix(record.line, `{"type":"response.completed"`) {
			respCount++
			respHas = append(respHas, record.has)
			if record.meta.StoredAt != "" || record.meta.Settings != nil {
				t.Errorf("response %d has user-only meta: %+v: %s", respCount, record.meta, record.line)
			}
			if record.has && (record.meta.UI == nil || record.meta.UI.TurnID == "" || record.meta.UI.ClientMessageID != "" || record.meta.UI.Kind != "") {
				t.Errorf("response %d invalid ui meta %+v: %s", respCount, record.meta.UI, record.line)
			}
			continue
		}
		if !record.user && record.has {
			t.Errorf("a record that is neither user nor response has %s: %s", transcript.MetaField, record.line)
		}
	}
	// r1 (on), c1 (on), r2 (64B cap too small for generated 32-char turn ID), r3 (off), c2 (on).
	wantRespHas := []bool{true, true, false, false, true}
	if respCount != len(wantRespHas) {
		t.Fatalf("response records = %d, want %d", respCount, len(wantRespHas))
	}
	for i, want := range wantRespHas {
		if respHas[i] != want {
			t.Errorf("response %d MetaField=%v, want %v", i, respHas[i], want)
		}
	}
}

// The run's own policy reaches its steering and stop-hook messages on the neutral store: they
// get the stored time when the owner's user_timestamp is on and nothing when it is off, never the
// initiating settings, and their own UI hint: the run's ID (the request's, or the one the run
// generated when it had none), their kind, and for the steering message its own token only.
func TestContinuationsRecordWithTheRunsOwnPolicy(t *testing.T) {
	for _, test := range []struct {
		stamped         bool
		turnID, client  string
		steerClient     string
		wantSteerClient string
	}{
		{stamped: true},
		{stamped: false},
		{stamped: true, turnID: "web-run-1", client: "client-input", steerClient: "client-steer", wantSteerClient: "client-steer"},
		{stamped: false, turnID: "web-run-2", client: "bad\ttoken", steerClient: "bad\ttoken"},
	} {
		f := newLayoutFixture(t)
		bound := resolveParked(t, f, "dev/coder", "", func(config *sessionfs.SessionConfig) {
			config.Persistence.Meta = sessionfs.PersistenceMeta{UserTimestamp: test.stamped, TurnSettings: true, UIHints: true, MaxBytes: 4096}
		})
		steer := session.NewSteerQueue(4)
		if _, err := steer.PushMessage(json.RawMessage(`"steer while it works"`), test.steerClient); err != nil {
			t.Fatal(err)
		}
		var stopTurnID string
		runBound(t, bound, `"start"`, session.RunOptions{
			TurnID:           test.turnID,
			ClientMessageID:  test.client,
			Steer:            steer,
			StopMaxContinues: 1,
			StopMessageRole:  "user",
			OnStop: func(_ context.Context, turnID, _ string, _ int) (string, error) {
				stopTurnID = turnID
				return "stop hook says go on", nil
			},
		})
		if stopTurnID == "" || (test.turnID != "" && stopTurnID != test.turnID) {
			t.Fatalf("run turn ID %q, request's %q", stopTurnID, test.turnID)
		}
		wantClient := test.client
		if !transcript.ValidClientMessageID(wantClient) {
			wantClient = ""
		}
		records := metaRecords(t, bound.config.MessagesPath)
		label := func(text string) string { return text + " " + test.turnID }
		checkMeta(t, label("input"), recordsWith(records, `"start"`)[0], test.stamped, locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small"),
			uiHint(test.turnID, wantClient, transcript.MetaKindUser))
		for text, ui := range map[string]*transcript.UIMeta{
			"steer while it works": uiHint(stopTurnID, test.wantSteerClient, transcript.MetaKindSteer),
			"stop hook says go on": uiHint(stopTurnID, "", transcript.MetaKindStopHook),
		} {
			found := recordsWith(records, text)
			if len(found) != 1 {
				t.Fatalf("stamped=%v %q: %d records", test.stamped, text, len(found))
			}
			checkMeta(t, label(text), found[0], test.stamped, nil, ui)
		}
		respCount := 0
		for _, record := range records {
			if !strings.HasPrefix(record.line, `{"type":"response.completed"`) {
				continue
			}
			respCount++
			if !record.has || record.meta.StoredAt != "" || record.meta.Settings != nil || record.meta.UI == nil || *record.meta.UI != (transcript.UIMeta{TurnID: stopTurnID}) {
				t.Errorf("%s response %d meta = %+v (UI=%+v), want TurnID=%q", test.turnID, respCount, record.meta, record.meta.UI, stopTurnID)
			}
		}
		if respCount != 2 {
			t.Fatalf("%s responses = %d, want 2", test.turnID, respCount)
		}
	}
}

// The initiating input of an execute-plan run is a plan_execute input; a plan-mode run that does
// not execute a plan is a user input. With the UI hints off the input gets none, with only them on
// it gets nothing else.
func TestInitiatingUIKindAndFlags(t *testing.T) {
	for name, test := range map[string]struct {
		meta     sessionfs.PersistenceMeta
		options  session.RunOptions
		stamped  bool
		settings *transcript.SettingsMeta
		ui       *transcript.UIMeta
	}{
		"plan only": {
			meta:    sessionfs.PersistenceMeta{UIHints: true, MaxBytes: 4096},
			options: session.RunOptions{TurnID: "t-plan", Plan: true},
			ui:      uiHint("t-plan", "", transcript.MetaKindUser),
		},
		"execute plan": {
			meta:    sessionfs.PersistenceMeta{UIHints: true, MaxBytes: 4096},
			options: session.RunOptions{TurnID: "t-exec", ClientMessageID: "c-exec", ExecutePlan: true},
			ui:      uiHint("t-exec", "c-exec", transcript.MetaKindPlanExecute),
		},
		"ui off, settings on": {
			meta:     sessionfs.PersistenceMeta{TurnSettings: true, MaxBytes: 4096},
			options:  session.RunOptions{TurnID: "t-off", ClientMessageID: "c-off"},
			settings: locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small"),
		},
		"all off": {
			meta:    sessionfs.PersistenceMeta{MaxBytes: 4096},
			options: session.RunOptions{TurnID: "t-none", ClientMessageID: "c-none"},
		},
	} {
		f := newLayoutFixture(t)
		bound := resolveParked(t, f, "dev/coder", "", func(config *sessionfs.SessionConfig) {
			config.Persistence.Meta = test.meta
		})
		runBound(t, bound, `"plan the change"`, test.options)
		found := recordsWith(metaRecords(t, bound.config.MessagesPath), "plan the change")
		if len(found) != 1 {
			t.Fatalf("%s: %d records", name, len(found))
		}
		checkMeta(t, name, found[0], test.stamped, test.settings, test.ui)
	}
}

// The requested settings are what the request asked for, known before the run is prepared:
// the model of the selector as named or of the profile's default (never with its "@<effort>"
// suffix; an explicit "@none" is the separate effort), the effort
// only when one was selected, and the mode, with the provider and model ID the run's model load
// locks. Only the first user record of one input carries them; the others carry the stored time
// and the ui hint alone.
func TestInputRecordsTheRequestedSettings(t *testing.T) {
	f := newLayoutFixture(t)
	large := map[string]any{}
	if err := json.Unmarshal([]byte(readFile(t, f.path("models/openai/large.json"))), &large); err != nil {
		t.Fatal(err)
	}
	large["efforts"], large["request"] = []string{"none", "high"}, map[string]any{}
	encoded, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(t, "models/openai/large.json", string(encoded))
	resolve := func(model string) boundRunner {
		resolved, err := f.service.resolver.Resolve(context.Background(), "local:demo", "dev/coder", model)
		if err != nil {
			t.Fatal(err)
		}
		return resolved.Runner.(boundRunner)
	}
	runBound(t, resolve(""), `"default selector"`, session.RunOptions{})
	runBound(t, resolve("openai/large@none"), `"explicit none"`, session.RunOptions{})
	runBound(t, resolve("openai/large@high"), `"explicit high"`, session.RunOptions{Plan: true})
	runBound(t, resolve("openai/large"), `[{"type":"message","role":"user","content":[{"type":"input_text","text":"first of two"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"second of two"}]}]`, session.RunOptions{})

	records := metaRecords(t, boundRunnerOf(t, f, "dev/coder").config.MessagesPath)
	for text, want := range map[string]*transcript.SettingsMeta{
		"default selector": locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small"),
		"explicit none":    locked("openai/large", "none", transcript.MetaModeNormal, "openai", "model-large"),
		"explicit high":    locked("openai/large", "high", transcript.MetaModePlan, "openai", "model-large"),
		"first of two":     locked("openai/large", "", transcript.MetaModeNormal, "openai", "model-large"),
		"second of two":    nil,
	} {
		found := recordsWith(records, text)
		if len(found) != 1 {
			t.Fatalf("%q: %d records", text, len(found))
		}
		checkMeta(t, text, found[0], true, want, userUI)
	}
	first, second := recordsWith(records, "first of two")[0], recordsWith(records, "second of two")[0]
	if first.meta.StoredAt != second.meta.StoredAt {
		t.Errorf("one input got two values: %q %q", first.meta.StoredAt, second.meta.StoredAt)
	}
}

// The input and its requested settings are stored before the model, the tools and the credential
// are prepared, so a failure there keeps them; with the producers off the input is stored
// without metadata.
func TestInputAndSettingsAreStoredBeforePreparationFails(t *testing.T) {
	for name, fail := range map[string]struct {
		model  string
		adjust func(*sessionfs.SessionConfig)
		// loaded is whether the model file loads, so the input locks the primary selection.
		loaded bool
	}{
		"model":      {model: `{"provider":"openai","api_key_env":"not a name"}`},
		"credential": {model: `{"provider":"openai","model":"model-small","api_key_env":"FIXTURE_UNSET_KEY"}`, loaded: true},
		"tools": {loaded: true, adjust: func(config *sessionfs.SessionConfig) {
			config.ProfileTools = sessionfs.ProfileToolSettings{Restricted: true, HasAllow: true, Allow: []string{"mcp:ghost:lookup"}}
		}},
	} {
		for _, on := range []bool{true, false} {
			f := newLayoutFixture(t)
			bound := resolveParked(t, f, "dev/coder", "", func(config *sessionfs.SessionConfig) {
				config.Persistence.Meta = sessionfs.PersistenceMeta{UserTimestamp: on, TurnSettings: on, UIHints: on, MaxBytes: 4096}
				if fail.adjust != nil {
					fail.adjust(config)
				}
			})
			if fail.model != "" {
				f.overwrite(t, "models/openai/small.json", fail.model)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			_, err := bound.Run(ctx, json.RawMessage(`"keep this message"`), session.RunOptions{})
			cancel()
			if err == nil {
				t.Fatalf("%s on=%v: the run did not fail", name, on)
			}
			records := metaRecords(t, bound.config.MessagesPath)
			if len(records) != 1 {
				t.Fatalf("%s on=%v: %d records, want the input alone", name, on, len(records))
			}
			var (
				settings *transcript.SettingsMeta
				ui       *transcript.UIMeta
			)
			if on {
				settings, ui = requested("openai/small", "", transcript.MetaModeNormal), userUI
				if fail.loaded {
					settings = locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small")
				}
			}
			checkMeta(t, name, records[0], on, settings, ui)
		}
	}
}

// A profile_message target records with its own persistence.meta (its profile file's settings)
// and its own requested settings, not its caller's. With its ui_hints on, its input gets its own
// UI hint: the target run's turn ID, never its caller's facts.
func TestProfileMessageTargetRecordsWithItsOwnPolicy(t *testing.T) {
	for _, targetUI := range []bool{false, true} {
		f := newLayoutFixture(t)
		f.overwrite(t, "tools/coding/none.json", `{"native":{"profile_message":{}},"mcp":{}}`)
		f.overwrite(t, "profiles/review/reviewer.json", `{"models":["openai/large"],"toolset":"coding/none","settings":{"persistence":{"meta":{"user_timestamp":false,"ui_hints":`+strconv.FormatBool(targetUI)+`}}}}`)
		call := scriptFunctionCall("profile_message", map[string]any{"profile": "review/reviewer", "message": "please review"})
		f.script = func(model, body string) string {
			if model != "model-small" {
				return ""
			}
			return call(model, body)
		}
		coder := boundRunnerOf(t, f, "dev/coder")
		runBound(t, coder, `"start the chain"`, session.RunOptions{TurnID: "caller-turn", ClientMessageID: "caller-client"})
		target := boundRunnerOf(t, f, "review/reviewer").config
		if target.Persistence.Meta.UserTimestamp || coder.config.Persistence.Meta.UserTimestamp != true {
			t.Fatalf("profile settings: target %+v, caller %+v", target.Persistence.Meta, coder.config.Persistence.Meta)
		}
		found := recordsWith(metaRecords(t, target.MessagesPath), "please review")
		if len(found) != 1 {
			t.Fatalf("target input records = %d", len(found))
		}
		var ui *transcript.UIMeta
		if targetUI {
			got := found[0].meta.UI
			if got == nil || got.TurnID == "" || got.TurnID == "caller-turn" {
				t.Fatalf("target ui %+v: %s", got, found[0].line)
			}
			ui = uiHint(got.TurnID, "", transcript.MetaKindUser)
		}
		checkMeta(t, "target", found[0], false, locked("openai/large", "", transcript.MetaModeNormal, "openai", "model-large"), ui)
		checkMeta(t, "caller", recordsWith(metaRecords(t, coder.config.MessagesPath), "start the chain")[0], true, locked("openai/small", "", transcript.MetaModeNormal, "openai", "model-small"),
			uiHint("caller-turn", "caller-client", transcript.MetaKindUser))
	}
}

func TestChildRequestedSettings(t *testing.T) {
	base := sessionfs.SessionConfig{ReasoningEffort: "low", ModelDefault: "openai/parent", Models: []string{"openai/child@high"}}
	catalog := sessionfs.NativeSubagentAgent{Model: "openai/child@high", ModelPath: "/m/openai/child.json", ReasoningEffort: "high"}
	path := sessionfs.NativeSubagentAgent{Model: "child.json", ModelPath: "/s/child.json"}
	for name, test := range map[string]struct {
		agent      sessionfs.NativeSubagentAgent
		catalogIDs bool
		want       *transcript.SettingsMeta
	}{
		"catalog ID":                   {catalog, true, requested("openai/child", "high", transcript.MetaModeNormal)},
		"ID outside a layout":          {catalog, false, requested("", "high", transcript.MetaModeNormal)},
		"model file path":              {path, true, requested("", "", transcript.MetaModeNormal)},
		"inherits the caller's effort": {sessionfs.NativeSubagentAgent{Name: "x"}, true, requested("", "low", transcript.MetaModeNormal)},
		"suffix in an allowed literal": {sessionfs.NativeSubagentAgent{Model: "openai/child@high", ModelPath: "/m/x.json"}, true, requested("openai/child", "", transcript.MetaModeNormal)},
		"malformed suffix is omitted":  {sessionfs.NativeSubagentAgent{Model: "openai/child@", ModelPath: "/m/x.json", ReasoningEffort: "low"}, true, requested("", "low", transcript.MetaModeNormal)},
		"own model without an effort":  {sessionfs.NativeSubagentAgent{Model: "openai/child", ModelPath: "/m/openai/child.json"}, true, requested("openai/child", "", transcript.MetaModeNormal)},
	} {
		if got := childRequestedSettings(base, test.agent, test.catalogIDs); *got != *test.want {
			t.Errorf("%s: %+v, want %+v", name, *got, *test.want)
		}
	}
}

func TestMetadataPreferencesAreTheOwnersSettings(t *testing.T) {
	meta := sessionfs.PersistenceMeta{UserTimestamp: true, TurnSettings: false, UIHints: true, MaxBytes: 128}
	if got := metadataPreferences(meta); got != (transcript.MetadataPreferences{UserTimestamp: true, UIHints: true, MaxBytes: 128}) {
		t.Fatalf("%+v", got)
	}
	meta = sessionfs.PersistenceMeta{ToolResults: true, MaxBytes: 64}
	if got := metadataPreferences(meta); got != (transcript.MetadataPreferences{ToolResults: true, MaxBytes: 64}) {
		t.Fatalf("tool results: %+v", got)
	}
}

// The model is recorded without a selected effort suffix, except that an exact allowed model
// is a literal identity: for a request always, for the default only when no effort was selected.
func TestRequestedSettingsModelIdentity(t *testing.T) {
	both := []string{"openai/x", "openai/x@high"}
	for name, test := range map[string]struct {
		config  sessionfs.SessionConfig
		request string
		want    string
	}{
		"no reference":                   {sessionfs.SessionConfig{}, "", ""},
		"suffix-free default":            {sessionfs.SessionConfig{ModelDefault: "openai/x"}, "", "openai/x"},
		"suffixed default":               {sessionfs.SessionConfig{ModelDefault: "openai/x@high", ReasoningEffort: "high"}, "", "openai/x"},
		"custom effort":                  {sessionfs.SessionConfig{ReasoningEffort: "deep.1"}, "openai/x@deep.1", "openai/x"},
		"explicit literal":               {sessionfs.SessionConfig{Models: both, ReasoningEffort: "low"}, "openai/x@high", "openai/x@high"},
		"explicit literal, no effort":    {sessionfs.SessionConfig{Models: both}, "openai/x@high", "openai/x@high"},
		"explicit none":                  {sessionfs.SessionConfig{Models: both, ReasoningEffort: "none"}, "openai/x@none", "openai/x"},
		"default literal, empty effort":  {sessionfs.SessionConfig{Models: both, ModelDefault: "openai/x@high"}, "", "openai/x@high"},
		"default literal, selected":      {sessionfs.SessionConfig{Models: both, ModelDefault: "openai/x@high", ReasoningEffort: "high"}, "", "openai/x"},
		"default literal, selected none": {sessionfs.SessionConfig{Models: []string{"openai/x", "openai/x@none"}, ModelDefault: "openai/x@none", ReasoningEffort: "none"}, "", "openai/x"},
		"malformed explicit is omitted":  {sessionfs.SessionConfig{ReasoningEffort: "low"}, "openai/x@", ""},
		"repeated suffix is omitted":     {sessionfs.SessionConfig{}, "openai/x@a@b", ""},
		"malformed default is omitted":   {sessionfs.SessionConfig{ModelDefault: "@high", ReasoningEffort: "high"}, "", ""},
	} {
		got := requestedSettings(test.config, test.request, true)
		if got.ModelRef != test.want || got.ReasoningEffort != test.config.ReasoningEffort || got.Mode != transcript.MetaModePlan {
			t.Errorf("%s: %+v, want model %q", name, *got, test.want)
		}
	}
}

// A layout default with an effort records the plain catalog ID and keeps the effort.
func TestLayoutDefaultRecordsThePlainModel(t *testing.T) {
	f := newLayoutFixture(t)
	large := map[string]any{}
	if err := json.Unmarshal([]byte(readFile(t, f.path("models/openai/large.json"))), &large); err != nil {
		t.Fatal(err)
	}
	large["efforts"], large["request"] = []string{"none", "high"}, map[string]any{}
	encoded, err := json.Marshal(large)
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(t, "models/openai/large.json", string(encoded))
	f.overwrite(t, "profiles/dev/coder.json", `{"models":["openai/small","openai/large"],"model_default":"openai/large@high","toolset":"coding/none"}`)
	// What the loader made of the written default is what capture reads.
	config := boundRunnerOf(t, f, "dev/coder").config
	if config.ModelDefault != "openai/large@high" || config.ReasoningEffort != "high" {
		t.Fatalf("loaded default %q with effort %q", config.ModelDefault, config.ReasoningEffort)
	}
	if got := requestedSettings(config, "", false); got.ModelRef != "openai/large" || got.ReasoningEffort != "high" {
		t.Errorf("%+v", *got)
	}
	runBound(t, boundRunnerOf(t, f, "dev/coder"), `"layout default"`, session.RunOptions{})
	records := metaRecords(t, boundRunnerOf(t, f, "dev/coder").config.MessagesPath)
	found := recordsWith(records, "layout default")
	if len(found) != 1 {
		t.Fatalf("%d records", len(found))
	}
	checkMeta(t, "layout default", found[0], true, locked("openai/large", "high", transcript.MetaModeNormal, "openai", "model-large"), userUI)
}
