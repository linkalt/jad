package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/tools/native"
)

var _ native.ProfileMessageModel = (*profileMessageRun)(nil)

// The wrapper gates real boundRunner preparation, without another resolution path.
type profileMessageModelRunner func(context.Context, json.RawMessage, session.RunOptions) (session.RunResult, error)

func (f profileMessageModelRunner) Run(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
	return f(ctx, input, options)
}

func TestProfileMessageModelDisclosure(t *testing.T) {
	for _, tc := range []struct {
		name, owner, targetSession, model string
		visible                           bool
	}{
		{"shared with effort", ownerA, "", "openai/default@high", true},
		{"shared without effort", ownerA, "", "openai/default", true},
		{"another profile own", ownerA, "", "profile:openai/private@high", false},
		{"same canonical profile own", "a:s2\x00review/reviewer", "s1", "profile:openai/private@high", true},
		{"unknown caller own", "a:s1\x00", "", "profile:openai/private", false},
		{"foreign shared", ownerA, "b:s1", "openai/default@high", false},
		{"foreign same profile own", "a:s1\x00review/reviewer", "b:s1", "profile:openai/private", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := startMessageWorkspaces(t, messageWorkspaceOptions{aReviewer: true})
			shared, own := profileMessageModelFiles(t, w)
			workspace := w.a
			if tc.targetSession == "b:s1" {
				workspace = w.b
				own = filepath.Join(workspace, ".jad", "profile-own", "review", "reviewer", "models", "openai", "private.json")
			}
			profileMessageModelDefault(t, workspace, tc.model)
			writeWorkspaceTestFile(t, filepath.Join(w.a, ".jad", "sessions", "s2.json"), `{"schema_version":1}`)
			plan, err := w.prepare(t, tc.owner, tc.targetSession, "review/reviewer")
			if err != nil {
				t.Fatal(err)
			}
			p := plan.(*profileMessagePlan)
			target, caller := p.TranscriptLabels()
			if p.foreign && target != "local:b/s1/review/reviewer" {
				t.Fatalf("foreign transcript label = %q", target)
			}
			want := shared
			if tc.model == "profile:openai/private" || tc.model == "profile:openai/private@high" {
				want = own
			}
			if tc.model == "openai/default@high" || tc.model == "profile:openai/private@high" {
				want += "@high"
			}
			if !tc.visible {
				want = ""
			}

			accepted, prepare := make(chan struct{}), make(chan struct{})
			p.confine = func(runner httpapi.RunSession) (httpapi.RunSession, error) {
				return profileMessageModelRunner(func(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
					original := options.OnInputAccepted
					options.OnInputAccepted = func(input session.PersistedInput) {
						if original != nil {
							original(input)
						}
						close(accepted)
						select {
						case <-prepare:
						case <-ctx.Done():
						}
					}
					return runner.Run(ctx, input, options)
				}), nil
			}
			gate, reached := make(chan struct{}), make(chan struct{}, 1)
			w.mu.Lock()
			w.holdOn, w.gate, w.reached = "hello", gate, reached
			w.mu.Unlock()
			run, err := plan.Start(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { run.Stop("test_cleanup"); <-run.Done() })
			model := run.(native.ProfileMessageModel)
			select {
			case <-accepted:
			case <-run.Done():
				t.Fatalf("run ended before accepting input: %+v", run.Outcome())
			}
			if got := model.Model(); got != "" {
				t.Fatalf("unprepared model = %q", got)
			}
			// Exercise reads across publication and completion, not just stable states.
			stopRead, readResult := make(chan struct{}), make(chan bool, 1)
			reading := make(chan struct{})
			go func() {
				close(reading)
				valid := true
				for {
					select {
					case <-stopRead:
						readResult <- valid
						return
					default:
						got := model.Model()
						valid = valid && (got == "" || got == want)
					}
				}
			}()
			t.Cleanup(func() {
				close(stopRead)
				if !<-readResult {
					t.Error("concurrent reader observed an ineligible or inconsistent model")
				}
			})
			<-reading
			close(prepare)
			select {
			case <-reached:
			case <-run.Done():
				t.Fatalf("run ended before provider gate: %+v", run.Outcome())
			}
			if got := model.Model(); got != want {
				t.Fatalf("running model = %q, want %q", got, want)
			}
			close(gate)
			<-run.Done()
			if outcome := run.Outcome(); outcome.Err != nil {
				t.Fatalf("outcome = %+v", outcome)
			}
			if got := model.Model(); got != want {
				t.Fatalf("terminal model = %q, want %q", got, want)
			}
			if gotTarget, gotCaller := p.TranscriptLabels(); gotTarget != target || gotCaller != caller {
				t.Fatalf("transcript labels changed: %q, %q", gotTarget, gotCaller)
			}
		})
	}
}

func TestProfileMessageModelDelayedStart(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		own                 bool
	}{
		{"own to shared", "profile:openai/private@high", "openai/default", false},
		{"shared to own", "openai/default", "profile:openai/private@high", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := startMessageWorkspaces(t, messageWorkspaceOptions{aReviewer: true})
			shared, own := profileMessageModelFiles(t, w)
			profileMessageModelDefault(t, w.a, tc.before)
			release, err := w.service.resolver.LockSession(context.Background(), "a:s1", "review/reviewer", "")
			if err != nil {
				t.Fatal(err)
			}
			var releaseOnce sync.Once
			unlock := func() { releaseOnce.Do(release) }
			t.Cleanup(unlock)
			plan, err := w.prepare(t, ownerA, "", "review/reviewer", func(r *native.ProfileMessageRequest) { r.MaxQueued = 1 })
			if err != nil {
				t.Fatal(err)
			}
			gate, reached := make(chan struct{}), make(chan struct{}, 1)
			w.mu.Lock()
			w.holdOn, w.gate, w.reached = "hello", gate, reached
			w.mu.Unlock()
			run, err := plan.Start(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { run.Stop("test_cleanup"); unlock(); <-run.Done() })
			model := run.(native.ProfileMessageModel)
			if !run.Queued() || model.Model() != "" {
				t.Fatalf("queued = %v, model = %q", run.Queued(), model.Model())
			}
			select {
			case <-run.Started():
				t.Fatal("message started while target transcript was held")
			default:
			}
			profileMessageModelDefault(t, w.a, tc.after)
			unlock()
			select {
			case <-reached:
			case <-run.Done():
				t.Fatalf("delayed run ended before provider gate: %+v", run.Outcome())
			}
			// The provider may be entered before StartProfileRun's handle is attached.
			select {
			case <-run.Started():
			case <-run.Done():
				t.Fatalf("delayed run ended without attachment: %+v", run.Outcome())
			}
			actual := run.(*profileMessageRun)
			actual.mu.Lock()
			handle := actual.run
			actual.mu.Unlock()
			selection, known := handle.ModelSelection()
			wantSelection := session.ModelSelection{File: shared}
			wantModel := shared
			if tc.own {
				wantSelection = session.ModelSelection{File: own, Effort: "high", Own: true}
				wantModel = "" // the actual own selection is withheld from dev/base
			}
			if !known || selection != wantSelection || model.Model() != wantModel {
				t.Fatalf("actual selection = %+v (%v), model = %q; want %+v, %q", selection, known, model.Model(), wantSelection, wantModel)
			}
			close(gate)
			<-run.Done()
			if run.Outcome().Err != nil || model.Model() != wantModel {
				t.Fatalf("terminal outcome = %+v, model = %q", run.Outcome(), model.Model())
			}
		})
	}
}

func TestProfileMessageModelUnavailableAndFailed(t *testing.T) {
	for _, tc := range []struct {
		name      string
		selection *session.ModelSelection
		want      string
	}{
		{"unselected", nil, ""},
		{"empty file", &session.ModelSelection{Effort: "high"}, ""},
		{"selected then failed", &session.ModelSelection{File: "/models/primary.json", Effort: "high"}, "/models/primary.json@high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := startMessageWorkspaces(t, messageWorkspaceOptions{aReviewer: true})
			plan, err := w.prepare(t, ownerA, "", "review/reviewer")
			if err != nil {
				t.Fatal(err)
			}
			p := plan.(*profileMessagePlan)
			if got := (&profileMessageRun{plan: p}).Model(); got != "" {
				t.Fatalf("unattached model = %q", got)
			}
			p.confine = func(httpapi.RunSession) (httpapi.RunSession, error) {
				return profileMessageModelRunner(func(_ context.Context, _ json.RawMessage, options session.RunOptions) (session.RunResult, error) {
					if tc.selection != nil {
						options.OnModelSelected(*tc.selection)
					}
					return session.RunResult{}, errors.New("fixture failure")
				}), nil
			}
			run, err := plan.Start(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			<-run.Done()
			if run.Outcome().Err == nil || run.(native.ProfileMessageModel).Model() != tc.want {
				t.Fatalf("failed outcome = %+v, model = %q, want %q", run.Outcome(), run.(native.ProfileMessageModel).Model(), tc.want)
			}
		})
	}
}

func profileMessageModelFiles(t *testing.T, w *messageWorkspaces) (shared, own string) {
	t.Helper()
	shared = filepath.Join(filepath.Dir(w.a), "home", ".jad", "models", "openai", "default.json")
	raw, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	var model map[string]any
	if err := json.Unmarshal(raw, &model); err != nil {
		t.Fatal(err)
	}
	model["efforts"] = []string{"high"}
	raw, err = json.Marshal(model)
	if err != nil {
		t.Fatal(err)
	}
	writeWorkspaceTestFile(t, shared, string(raw))
	for _, workspace := range []string{w.a, w.b} {
		ownPath := filepath.Join(workspace, ".jad", "profile-own", "review", "reviewer", "models", "openai", "private.json")
		writeWorkspaceTestFile(t, ownPath, pinOwnModelFile("global:openai/default", "0.2"))
		if workspace == w.a {
			own = ownPath
		}
	}
	return shared, own
}

func profileMessageModelDefault(t *testing.T, workspace, model string) {
	t.Helper()
	writeWorkspaceTestFile(t, filepath.Join(workspace, ".jad", "profiles", "review", "reviewer.json"), `{"models":["openai/default","profile:openai/private"],"model_default":"`+model+`"}`)
}
