package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"testing"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tracing"
)

// A sub-agent's run is a run of source "subagent" in the metrics: counted once with the status
// it ended in, timed, in the active gauge while it goes, and out of it after, whatever way it
// ended.
func TestEphemeralRunRecordsRunMetricsWithSourceSubagent(t *testing.T) {
	catalog, err := tools.NewCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, test := range []struct {
		name   string
		status string
		// run starts the child; fixture is the working one.
		run func(f startRunFixture, spec RunSpec, activeInside func()) error
	}{
		{"completed", "completed", func(f startRunFixture, spec RunSpec, activeInside func()) error {
			spec.OnTranscript = func(string) { activeInside() }
			_, err := f.resolver.StartRun(context.Background(), spec)
			return err
		}},
		{"aborted by a cancelled call", "aborted", func(f startRunFixture, spec RunSpec, activeInside func()) error {
			spec.OnTranscript = func(string) { activeInside() }
			_, err := f.resolver.StartRun(cancelled, spec)
			return err
		}},
		{"failed before it starts", "failed", func(f startRunFixture, spec RunSpec, _ func()) error {
			spec.Template.Agent.ModelPath = filepath.Join(f.storage, "missing.json")
			_, err := f.resolver.StartRun(context.Background(), spec)
			return err
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newStartRunFixture(t, "the answer")
			read, restore := tracing.CaptureMetrics(sessionfs.DefaultMetricsSettings())
			defer restore()
			var activeDuring []float64
			spec := RunSpec{
				Kind:      RunEphemeral,
				Template:  RunTemplate{Base: f.config, Agent: f.agent},
				Input:     json.RawMessage(`"task"`),
				CallID:    "call_1",
				Tools:     catalog,
				Execution: tools.ExecutionContext{SessionKey: "session-9\x00main"},
			}
			err := test.run(f, spec, func() { activeDuring = append(activeDuring, read("jad.runs.active")[""]) })
			if (test.status == "completed") != (err == nil) {
				t.Fatalf("run error = %v", err)
			}
			want := map[string]float64{"jad.run.source=subagent,jad.run.status=" + test.status: 1}
			if got := read("jad.runs"); !reflect.DeepEqual(got, want) {
				t.Fatalf("jad.runs = %v, want %v", got, want)
			}
			if got := read("jad.run.duration"); !reflect.DeepEqual(got, map[string]float64{"jad.run.status=" + test.status: 1}) {
				t.Fatalf("jad.run.duration = %v", got)
			}
			if got := read("jad.runs.active")[""]; got != 0 {
				t.Fatalf("active runs after the run = %v", got)
			}
			if test.status != "failed" && !reflect.DeepEqual(activeDuring, []float64{1}) {
				t.Fatalf("active runs while the child ran = %v, want [1]", activeDuring)
			}
		})
	}
}

// A panic in the child ends its run as failed and leaves the active gauge at 0; the panic is
// not swallowed.
func TestEphemeralRunPanicEndsTheRunAsFailed(t *testing.T) {
	f := newStartRunFixture(t, "never read")
	catalog, err := tools.NewCatalog(nil)
	if err != nil {
		t.Fatal(err)
	}
	read, restore := tracing.CaptureMetrics(sessionfs.DefaultMetricsSettings())
	defer restore()
	func() {
		defer func() {
			if recovered := recover(); recovered != "boom" {
				t.Fatalf("recovered %v, want the child's panic", recovered)
			}
		}()
		_, _ = f.resolver.StartRun(context.Background(), RunSpec{
			Kind:         RunEphemeral,
			Template:     RunTemplate{Base: f.config, Agent: f.agent},
			Input:        json.RawMessage(`"task"`),
			CallID:       "call_1",
			Tools:        catalog,
			OnTranscript: func(string) { panic("boom") },
		})
	}()
	want := map[string]float64{"jad.run.source=subagent,jad.run.status=failed": 1}
	if got := read("jad.runs"); !reflect.DeepEqual(got, want) {
		t.Fatalf("jad.runs = %v, want %v", got, want)
	}
	if got := read("jad.runs.active")[""]; got != 0 {
		t.Fatalf("active runs after the panic = %v", got)
	}
}

// The status of a run that timed out is aborted too, a plain error is failed, and a run that
// did not return (a panic) is failed.
func TestEphemeralRunStatus(t *testing.T) {
	for _, test := range []struct {
		finished bool
		err      error
		want     string
	}{
		{true, nil, "completed"},
		{true, context.Canceled, "aborted"},
		{true, context.DeadlineExceeded, "aborted"},
		{true, fmt.Errorf("run: %w", context.DeadlineExceeded), "aborted"},
		{true, errors.New("plain"), "failed"},
		{false, nil, "failed"},
		{false, context.Canceled, "aborted"},
	} {
		if got := ephemeralRunStatus(test.finished, test.err); got != test.want {
			t.Errorf("ephemeralRunStatus(%v, %v) = %q, want %q", test.finished, test.err, got, test.want)
		}
	}
}
