package extension

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/tools"
)

func validAsyncSpec() AsyncSpec {
	return AsyncSpec{Kind: "search", IDPrefix: "search_", LabelPrefix: "search: "}
}

func TestAsyncSpecValidate(t *testing.T) {
	if err := validAsyncSpec().Validate(); err != nil {
		t.Fatalf("valid spec refused: %v", err)
	}
	bad := map[string]func(*AsyncSpec){
		"empty kind":        func(s *AsyncSpec) { s.Kind = "" },
		"kind with slash":   func(s *AsyncSpec) { s.Kind = "a/b" },
		"kind dot":          func(s *AsyncSpec) { s.Kind = ".." },
		"empty prefix":      func(s *AsyncSpec) { s.IDPrefix = "" },
		"prefix with dot":   func(s *AsyncSpec) { s.IDPrefix = "a.b" },
		"prefix too long":   func(s *AsyncSpec) { s.IDPrefix = strings.Repeat("a", 57) },
		"results dir path":  func(s *AsyncSpec) { s.ResultsDir = "a/b" },
		"results dir dots":  func(s *AsyncSpec) { s.ResultsDir = ".." },
		"negative block":    func(s *AsyncSpec) { s.DefaultBlockMs = -1 },
		"negative stop":     func(s *AsyncSpec) { s.StopBound = -1 },
		"prefix leading _":  func(s *AsyncSpec) { s.IDPrefix = "_x" },
		"kind with a space": func(s *AsyncSpec) { s.Kind = "a b" },
	}
	for name, mutate := range bad {
		spec := validAsyncSpec()
		mutate(&spec)
		if spec.Validate() == nil {
			t.Errorf("%s: accepted %+v", name, spec)
		}
	}
	longest := validAsyncSpec()
	longest.IDPrefix = strings.Repeat("a", 56)
	if err := longest.Validate(); err != nil {
		t.Fatalf("a prefix that leaves room for the random part was refused: %v", err)
	}
}

func TestAsyncSpecNormalizedAndLabel(t *testing.T) {
	spec := validAsyncSpec().Normalized()
	if spec.Noun != "search" || spec.ResultsDir != "search" {
		t.Fatalf("defaults = %+v", spec)
	}
	kept := AsyncSpec{Kind: "k", IDPrefix: "k_", Noun: "Lookup", ResultsDir: "lookups"}.Normalized()
	if kept.Noun != "Lookup" || kept.ResultsDir != "lookups" {
		t.Fatalf("explicit values changed: %+v", kept)
	}
	if got := FormatAsyncLabel(spec, "  golang\n context  "); got != "search: golang context" {
		t.Fatalf("label = %q", got)
	}
}

func TestWaitArgumentAndNormalize(t *testing.T) {
	if WaitArgument(map[string]any{}) != nil {
		t.Fatal("no wait must be nil")
	}
	if got := WaitArgument(map[string]any{"wait_ms": json.Number("250")}); got == nil || *got != 250 {
		t.Fatalf("wait_ms = %v", got)
	}
	// block_ms, the removed old name, is not read: it is no fallback for a missing or invalid wait_ms.
	if got := WaitArgument(map[string]any{"block_ms": float64(40)}); got != nil {
		t.Fatalf("block_ms must not be read as the wait: %v", *got)
	}
	if got := WaitArgument(map[string]any{"wait_ms": "x", "block_ms": 5}); got != nil {
		t.Fatalf("an invalid wait_ms must not fall back to block_ms: %v", *got)
	}
	in := map[string]any{"wait_ms": float64(-3), "block_ms": float64(7), "query": "q"}
	out := NormalizeAsyncWaitArguments(in)
	if in["wait_ms"] != float64(-3) {
		t.Fatal("input changed")
	}
	if out["wait_ms"] != json.Number("0") || out["block_ms"] != float64(7) || out["query"] != "q" {
		t.Fatalf("normalized = %#v", out)
	}
	if only := NormalizeAsyncWaitArguments(map[string]any{"block_ms": float64(7)}); only["block_ms"] != float64(7) || only["wait_ms"] != nil {
		t.Fatalf("block_ms must stay as sent, not become wait_ms: %#v", only)
	}
}

func TestAsyncReporterNilSafeAndConcurrent(t *testing.T) {
	var nilReporter *AsyncReporter
	nilReporter.Progress("x")
	nilReporter.SetDetail("y")
	nilReporter.MarkRunning()
	if text, version := nilReporter.Latest(); text != "" || version != 0 || nilReporter.Detail() != "" {
		t.Fatal("nil reporter reported something")
	}

	calls := 0
	var mu sync.Mutex
	report := NewAsyncReporter(func() { mu.Lock(); calls++; mu.Unlock() })
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			report.Progress("step")
			report.SetDetail("detail")
			report.MarkRunning()
			_, _ = report.Latest()
			_ = report.Detail()
		}()
	}
	wg.Wait()
	if text, version := report.Latest(); text != "step" || version != 8 {
		t.Fatalf("latest = %q %d", text, version)
	}
	if report.Detail() != "detail" || calls != 1 {
		t.Fatalf("detail %q, onRunning calls %d", report.Detail(), calls)
	}
	NewAsyncReporter(nil).MarkRunning()
}

type fakeAsyncHost struct {
	attachErr error
	attached  []AsyncSpec
	started   []AsyncRequest
}

func (h *fakeAsyncHost) AttachExtensionAsync(spec AsyncSpec) error {
	h.attached = append(h.attached, spec)
	return h.attachErr
}

func (h *fakeAsyncHost) StartExtensionAsync(_ context.Context, spec AsyncSpec, req AsyncRequest) (tools.Result, error) {
	h.started = append(h.started, req)
	return tools.Result{Head: []tools.Information{{Key: "run", Value: spec.IDPrefix + "00000000"}}}, nil
}

func doneOutcome(body string) func(context.Context, *AsyncReporter) AsyncOutcome {
	return func(_ context.Context, report *AsyncReporter) AsyncOutcome {
		report.Progress("working")
		report.MarkRunning()
		return AsyncOutcome{Result: tools.Result{Body: body}}
	}
}

func TestBindAsyncWithoutHostRunsInCall(t *testing.T) {
	runner, err := BindAsync(nil, validAsyncSpec())
	if err != nil {
		t.Fatal(err)
	}
	if runner.Spec().ResultsDir != "search" {
		t.Fatalf("spec not normalized: %+v", runner.Spec())
	}
	res, err := runner.Start(context.Background(), AsyncRequest{Execution: tools.ExecutionContext{SessionKey: "s1"}, Run: doneOutcome("answer")})
	if err != nil || res.Body != "answer" {
		t.Fatalf("result %+v err %v", res, err)
	}
	var none *AsyncRunner
	if res, _ := none.Start(context.Background(), AsyncRequest{Run: doneOutcome("nil runner")}); res.Body != "nil runner" {
		t.Fatalf("nil runner result %+v", res)
	}
	if none.Spec() != (AsyncSpec{}) {
		t.Fatal("nil runner has a spec")
	}
	if res, _ := runner.Start(context.Background(), AsyncRequest{}); res.Error != "internal_error" {
		t.Fatalf("a request with no run = %+v", res)
	}
}

func TestBindAsyncAttachesAndStartsThroughHost(t *testing.T) {
	host := &fakeAsyncHost{}
	runner, err := BindAsync(host, validAsyncSpec())
	if err != nil {
		t.Fatal(err)
	}
	if len(host.attached) != 1 || host.attached[0] != validAsyncSpec().Normalized() {
		t.Fatalf("attached %+v", host.attached)
	}
	res, err := runner.Start(context.Background(), AsyncRequest{Label: "l", Run: doneOutcome("x")})
	if err != nil || len(host.started) != 1 || host.started[0].Label != "l" || res.Head[0].Value != "search_00000000" {
		t.Fatalf("result %+v err %v started %+v", res, err, host.started)
	}
	if res, _ := runner.Start(context.Background(), AsyncRequest{}); res.Error != "internal_error" || len(host.started) != 1 {
		t.Fatalf("a request with no run reached the host: %+v", res)
	}
}

func TestBindAsyncRefusesBadSpecAndAttachError(t *testing.T) {
	host := &fakeAsyncHost{}
	if _, err := BindAsync(host, AsyncSpec{Kind: "k"}); err == nil || len(host.attached) != 0 {
		t.Fatalf("bad spec: err %v attached %d", err, len(host.attached))
	}
	host.attachErr = errors.New("taken")
	if _, err := BindAsync(host, validAsyncSpec()); err == nil || err.Error() != "taken" {
		t.Fatalf("attach error = %v", err)
	}
}
