package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"jad/backend-go/internal/session"
)

func TestBoundRunnerModelSelection(t *testing.T) {
	for _, tc := range []struct {
		name, defaultModel, override, effort, requestEffort string
		own                                                 bool
	}{
		{"default effort", "profile:openai/fast@high", "", "high", "high", true},
		{"explicit override", "profile:openai/fast@high", "openai/other@low", "low", "low", false},
		{"same default inherits effort", "openai/other@high", "openai/other", "high", "high", false},
		{"different model keeps file default", "profile:openai/fast@high", "openai/other", "", "medium", false},
		{"empty effort keeps file default", "profile:openai/fast", "", "", "medium", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := &recordingProvider{}
			service, workspace := pinWorkspace(t, provider, `{}`)
			home := filepath.Join(filepath.Dir(workspace), "home")
			for _, name := range []string{"default", "other"} {
				path := filepath.Join(home, ".jad", "models", "openai", name+".json")
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var model map[string]any
				if err := json.Unmarshal(raw, &model); err != nil {
					t.Fatal(err)
				}
				model["efforts"] = []string{"low", "medium", "high"}
				model["request"] = map[string]any{"reasoning": map[string]any{"effort": "medium"}}
				raw, err = json.Marshal(model)
				if err != nil {
					t.Fatal(err)
				}
				writeWorkspaceTestFile(t, path, string(raw))
			}
			profilePath := filepath.Join(workspace, ".jad", "profiles", "dev", "coder.json")
			writeWorkspaceTestFile(t, profilePath, `{"models":["openai/default","openai/other","profile:openai/fast"],"model_default":"`+tc.defaultModel+`"}`)
			resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", tc.override)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := resolved.Runner.(boundRunner); !ok {
				t.Fatalf("fixture must exercise a real boundRunner, got %T", resolved.Runner)
			}
			wantFile := pinOwnModel(workspace, "fast")
			wantProviderModel := "gpt-test"
			if !tc.own {
				wantFile = filepath.Join(home, ".jad", "models", "openai", "other.json")
				wantProviderModel = "gpt-other"
			}
			want := session.ModelSelection{File: wantFile, Effort: tc.effort, Own: tc.own}
			accepted := make(chan struct{})
			prepare := make(chan struct{})
			selected := make(chan session.ModelSelection, 1)
			proceed := make(chan struct{})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var calls atomic.Int32
			result := make(chan error, 1)
			go func() {
				_, err := resolved.Runner.Run(ctx, json.RawMessage(`"hello"`), session.RunOptions{
					OnInputAccepted: func(session.PersistedInput) {
						close(accepted)
						select {
						case <-prepare:
						case <-ctx.Done():
						}
					},
					OnModelSelected: func(selection session.ModelSelection) {
						calls.Add(1)
						selected <- selection
						select {
						case <-proceed:
						case <-ctx.Done():
						}
					},
				})
				result <- err
			}()
			select {
			case <-accepted:
			case err := <-result:
				t.Fatalf("run ended before accepting input: %v", err)
			}
			if calls.Load() != 0 || len(provider.requests()) != 0 {
				t.Fatal("model was published or provider called before preparation")
			}
			close(prepare)
			var selection session.ModelSelection
			select {
			case selection = <-selected:
			case err := <-result:
				t.Fatalf("run ended without model publication: %v", err)
			}
			if selection != want || !filepath.IsAbs(selection.File) {
				t.Fatalf("selection = %+v, want %+v", selection, want)
			}
			if len(provider.requests()) != 0 {
				t.Fatal("provider was called before model publication")
			}
			// Later configuration edits cannot replace this run's prepared selection.
			writeWorkspaceTestFile(t, profilePath, `{"models":["openai/default"],"model_default":"openai/default"}`)
			close(proceed)
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 || selection != want {
				t.Fatalf("terminal selection = %+v, calls = %d", selection, calls.Load())
			}
			requests := provider.requests()
			if len(requests) != 1 {
				t.Fatalf("provider requests = %d, want 1", len(requests))
			}
			var providerModel string
			var reasoning struct{ Effort string }
			if err := json.Unmarshal(requests[0]["model"], &providerModel); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(requests[0]["reasoning"], &reasoning); err != nil {
				t.Fatal(err)
			}
			if providerModel != wantProviderModel || reasoning.Effort != tc.requestEffort {
				t.Fatalf("provider model/effort = %s/%s, want %s/%s", providerModel, reasoning.Effort, wantProviderModel, tc.requestEffort)
			}
		})
	}
}

func TestBoundRunnerModelSelectionPreparationFailure(t *testing.T) {
	provider := &recordingProvider{}
	service, workspace := pinWorkspace(t, provider, `{}`)
	resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	// Resolve succeeds with settings only; the actual run fails while preparing
	// the selected model after accepting the input.
	writeWorkspaceTestFile(t, pinOwnModel(workspace, "fast"), `{invalid model`)
	var accepted, selected bool
	_, err = resolved.Runner.Run(context.Background(), json.RawMessage(`"hello"`), session.RunOptions{
		OnInputAccepted: func(session.PersistedInput) { accepted = true },
		OnModelSelected: func(session.ModelSelection) { selected = true },
	})
	if err == nil || !accepted || selected || len(provider.requests()) != 0 {
		t.Fatalf("preparation failure: err=%v accepted=%v selected=%v requests=%d", err, accepted, selected, len(provider.requests()))
	}
}
