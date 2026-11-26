package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"jad/backend-go/internal/responses"
	"jad/backend-go/internal/session"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

type requestSelectStreamer struct {
	failBody func(body json.RawMessage) bool
	err      error
}

func (s *requestSelectStreamer) Stream(_ context.Context, body json.RawMessage, handle responses.EventHandler) error {
	if s.failBody != nil && s.failBody(body) {
		return s.err
	}
	return handle(responses.Event{Type: "response.created", Raw: json.RawMessage(`{}`)})
}

func TestFallbackStreamerRecordsAnsweringModel(t *testing.T) {
	overloaded := statusError(t, 503)

	// 1. Primary answers and clears any prior value in the holder.
	primary := &fakeStreamer{}
	fb0 := &fakeStreamer{}
	streamer, now := newFallback(primary, fallbackDefaults, fb0)
	streamer.targets[0].info = tools.ModelInfo{
		Alias:    "fb/0@high",
		File:     "/models/fb0.json",
		BaseFile: "/models/base0.json",
		Effort:   "high",
		Resolved: sessionfs.Model{Name: "fallback-0"},
	}
	holder := &session.AnsweringModel{}
	holder.Record(&tools.ModelInfo{Alias: "stale"})
	ctx := session.WithAnsweringModel(context.Background(), holder)
	if err := streamer.Stream(ctx, json.RawMessage(`{"model":"primary"}`), func(responses.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := holder.Fallback(); got != nil {
		t.Fatalf("primary answer left fallback = %+v, want nil", got)
	}

	// 2. Fallback target answers and records its full ModelInfo.
	primary.err = overloaded
	fb1 := &fakeStreamer{}
	streamer, now = newFallback(primary, fallbackDefaults, &fakeStreamer{err: overloaded}, fb1)
	wantInfo := tools.ModelInfo{
		Alias:    "fb/1@medium",
		File:     "/models/fb1.json",
		BaseFile: "/models/base1.json",
		Effort:   "medium",
		Resolved: sessionfs.Model{Name: "fallback-1", Provider: "openai"},
	}
	streamer.targets[1].info = wantInfo
	holder = &session.AnsweringModel{}
	ctx = session.WithAnsweringModel(context.Background(), holder)
	if err := streamer.Stream(ctx, json.RawMessage(`{"model":"primary"}`), func(responses.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	got := holder.Fallback()
	if got == nil || got.Alias != wantInfo.Alias || got.File != wantInfo.File || got.BaseFile != wantInfo.BaseFile || got.Effort != wantInfo.Effort || got.Resolved.Name != wantInfo.Resolved.Name {
		t.Fatalf("fallback answer = %+v, want %+v", got, wantInfo)
	}

	// 3. During cooldown, all fallbacks fail and the final primary try answers -> clears holder.
	streamer.targets[0].streamer = &fakeStreamer{err: overloaded}
	streamer.targets[1].streamer = &fakeStreamer{err: overloaded}
	primary.err = nil
	holder = &session.AnsweringModel{}
	holder.Record(&wantInfo)
	ctx = session.WithAnsweringModel(context.Background(), holder)
	if err := streamer.Stream(ctx, json.RawMessage(`{"model":"primary"}`), func(responses.Event) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := holder.Fallback(); got != nil {
		t.Fatalf("cooldown primary rescue left fallback = %+v, want nil", got)
	}
	_ = now

	// 4. Concurrent callers sharing one fallbackStreamer stay isolated per ctx holder.
	shared := &fallbackStreamer{
		primary: &requestSelectStreamer{
			failBody: func(body json.RawMessage) bool { return strings.Contains(string(body), `"use_fallback"`) },
			err:      overloaded,
		},
		shape:    modelShape{name: "primary"},
		settings: sessionfs.ModelFallbackSettings{OnStatus: []int{503}, OnNetworkError: true, CooldownMS: 0},
		logger:   slog.New(slog.DiscardHandler),
		now:      func() time.Time { return time.Unix(1000, 0) },
		targets: []fallbackTarget{{
			id:       "fb/shared",
			shape:    modelShape{name: "fallback-shared"},
			info:     wantInfo,
			streamer: &fakeStreamer{},
		}},
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func(useFallback bool) {
			defer wg.Done()
			h := &session.AnsweringModel{}
			c := session.WithAnsweringModel(context.Background(), h)
			body := json.RawMessage(`{"model":"primary"}`)
			if useFallback {
				body = json.RawMessage(`{"model":"primary","use_fallback":true}`)
			}
			if err := shared.Stream(c, body, func(responses.Event) error { return nil }); err != nil {
				t.Errorf("concurrent Stream(%v): %v", useFallback, err)
				return
			}
			ans := h.Fallback()
			if useFallback && (ans == nil || ans.Alias != wantInfo.Alias) {
				t.Errorf("fallback goroutine got %+v, want %q", ans, wantInfo.Alias)
			}
			if !useFallback && ans != nil {
				t.Errorf("primary goroutine got %+v, want nil", ans)
			}
		}(i%2 == 0)
	}
	wg.Wait()
}

func TestAppFallbackRunnerPopulatesRoundInfoAndPreservesRunInfo(t *testing.T) {
	var primaryCalls atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := primaryCalls.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"overloaded"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if n == 2 {
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call-primary","name":"probe","arguments":"{}"}}`,
				`{"type":"response.completed","response":{"id":"r-p1","status":"completed","model":"primary-model","output":[]}}`,
			}
		} else {
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"primary done"}]}}`,
				`{"type":"response.completed","response":{"id":"r-p2","status":"completed","model":"primary-model","output":[]}}`,
			}
		}
		for _, ev := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(primary.Close)

	var fallbackCalls atomic.Int32
	fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := fallbackCalls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		var events []string
		if n == 1 {
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"function_call","call_id":"call-fallback","name":"probe","arguments":"{}"}}`,
				`{"type":"response.completed","response":{"id":"r-f1","status":"completed","model":"spare-model","output":[]}}`,
			}
		} else {
			events = []string{
				`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"fallback done"}]}}`,
				`{"type":"response.completed","response":{"id":"r-f2","status":"completed","model":"spare-model","output":[]}}`,
			}
		}
		for _, ev := range events {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", ev)
		}
	}))
	t.Cleanup(fallback.Close)

	base := t.TempDir()
	home := filepath.Join(base, "home")
	w := filepath.Join(base, "w")
	put := func(path, text string) { writeWorkspaceTestFile(t, path, text) }

	put(filepath.Join(home, ".jad", "models", "openai", "small.json"),
		`{"provider":"openai","model":"primary-model","api_key_env":"FIXTURE_KEY","base_url":"`+primary.URL+`/v1","hosted_tools":[{"type":"web_search"}]}`)
	put(filepath.Join(home, ".jad", "models", "spare", "base.json"),
		`{"provider":"openai","model":"spare-model","efforts":["low","high"],"api_key_env":"FIXTURE_KEY","base_url":"`+fallback.URL+`/v1","hosted_tools":[{"type":"code_interpreter"}]}`)
	put(filepath.Join(w, ".jad", "workspace.json"), `{}`)
	put(filepath.Join(w, ".jad", "sessions", "s1.json"), `{"schema_version":1}`)
	put(filepath.Join(w, ".jad", "profiles", "dev", "coder.json"), `{
		"models":["openai/small","profile:spare/own"],
		"model_default":"openai/small",
		"instructions":"Coder round instructions.",
		"settings":{"provider_retry":{"max_retries":0},"model_fallback":{"models":["profile:spare/own@high"],"cooldown_ms":0}}
	}`)
	ownFallbackPath := filepath.Join(w, ".jad", "profile-own", "dev", "coder", "models", "spare", "own.json")
	put(ownFallbackPath, `{"based_on":"global:spare/base","set":{"request":{"temperature":0.1}}}`)

	config, err := LoadConfig(sessionfs.LoadOptions{
		WorkingDir: w,
		GlobalDir:  filepath.Join(home, ".jad"),
		Environment: map[string]string{
			"JAD_API_TOKEN": integrationAPIToken,
			"HOME":          home,
			"FIXTURE_KEY":   "fixture-key",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	service, err := NewService(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)

	resolved, err := service.resolver.Resolve(context.Background(), "s1", "dev/coder", "")
	if err != nil {
		t.Fatal(err)
	}
	bound, ok := resolved.Runner.(boundRunner)
	if !ok {
		t.Fatalf("Runner = %T, want boundRunner", resolved.Runner)
	}
	pinnedCfg := bound.config.PinOwnModels()
	pinnedCfg, err = pinnedCfg.WithModel()
	if err != nil {
		t.Fatal(err)
	}
	apiKey, err := service.resolver.providerAPIKey(pinnedCfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(pinnedCfg.MessagesPath), 0o755); err != nil {
		t.Fatal(err)
	}
	shared, release, err := service.resolver.sharedStore(pinnedCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	validator, err := tools.CompileSchema([]byte(`{"type":"object"}`))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var observed []tools.ExecutionContext
	probe := tools.Tool{
		Definition: tools.Definition{
			ID:          "probe",
			Source:      "native",
			Name:        "probe",
			Description: "probe round info",
			InputSchema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`),
		},
		Validator: validator,
		ExecuteResult: func(_ context.Context, _ map[string]any, exec tools.ExecutionContext) (tools.Result, error) {
			mu.Lock()
			observed = append(observed, exec)
			mu.Unlock()
			return tools.Result{Body: "ok", Meta: tools.ToolMeta{OK: true, Status: tools.StatusOK}}, nil
		},
	}
	catalog, err := tools.NewCatalog([]tools.Tool{probe})
	if err != nil {
		t.Fatal(err)
	}
	wantTools, err := catalog.ResponseTools()
	if err != nil {
		t.Fatal(err)
	}

	streamer, _ := service.resolver.runStreamer(pinnedCfg, apiKey)
	runner, err := session.NewRunner(shared.store, streamer, runnerModelSettings(pinnedCfg))
	if err != nil {
		t.Fatal(err)
	}

	runInfo := buildProfileRunInfo(pinnedCfg, bound.layout, "", bound.reference)
	opts := session.RunOptions{
		ToolCatalog:   catalog,
		MaxToolRounds: 2,
		ToolExecution: tools.ExecutionContext{Run: runInfo},
	}

	// Run 1: primary fails 503, fallback answers.
	if _, err := runner.Run(context.Background(), json.RawMessage(`"first"`), opts); err != nil {
		t.Fatalf("fallback run: %v", err)
	}
	// Run 2 on the same shared streamer: primary answers.
	if _, err := runner.Run(context.Background(), json.RawMessage(`"second"`), opts); err != nil {
		t.Fatalf("primary run: %v", err)
	}

	if opts.ToolExecution.Round != nil {
		t.Fatalf("caller opts.ToolExecution.Round = %+v, want nil", opts.ToolExecution.Round)
	}
	if len(observed) != 2 {
		t.Fatalf("observed = %d calls, want 2", len(observed))
	}

	// First call: fallback answered.
	fbExec := observed[0]
	if fbExec.Run != runInfo {
		t.Fatalf("fallback run Run = %p, want %p", fbExec.Run, runInfo)
	}
	if fbExec.Round == nil || fbExec.Round.Answer == nil {
		t.Fatalf("fallback run Round = %+v, want non-nil Answer", fbExec.Round)
	}
	ans := fbExec.Round.Answer
	wantBase := filepath.Join(home, ".jad", "models", "spare", "base.json")
	if ans.Alias != "profile:spare/own@high" || ans.File != ownFallbackPath || ans.BaseFile != wantBase || ans.Effort != "high" || ans.Resolved.Name != "spare-model" {
		t.Fatalf("fallback Answer = %+v", ans)
	}
	if fbExec.Round.PromptText != "Coder round instructions." {
		t.Fatalf("fallback PromptText = %q", fbExec.Round.PromptText)
	}
	if len(fbExec.Round.Tools) != len(wantTools) || string(fbExec.Round.Tools[0]) != string(wantTools[0]) {
		t.Fatalf("fallback Tools = %s, want %s", fbExec.Round.Tools, wantTools)
	}
	if len(fbExec.Round.HostedTools) != 1 || string(fbExec.Round.HostedTools[0]) != `{"type":"code_interpreter"}` {
		t.Fatalf("fallback HostedTools = %s", fbExec.Round.HostedTools)
	}

	// Second call: primary answered on the same shared streamer.
	pExec := observed[1]
	if pExec.Run != runInfo {
		t.Fatalf("primary run Run = %p, want %p", pExec.Run, runInfo)
	}
	if pExec.Round == nil || pExec.Round.Answer != nil {
		t.Fatalf("primary run Round = %+v, want Answer == nil", pExec.Round)
	}
	if len(pExec.Round.HostedTools) != 1 || string(pExec.Round.HostedTools[0]) != `{"type":"web_search"}` {
		t.Fatalf("primary HostedTools = %s", pExec.Round.HostedTools)
	}
}
