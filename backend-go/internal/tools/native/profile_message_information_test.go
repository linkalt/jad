package native

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// These adapters leave the existing legacy controlRun without the optional interface.
type profileInformationRun struct {
	*controlRun
	model string
}

func (r *profileInformationRun) Model() string { return r.model }

type profileInformationPlan struct {
	run   ProfileMessageRun
	start func()
	err   error
}

func (p profileInformationPlan) Start(context.Context) (ProfileMessageRun, error) {
	if p.start != nil {
		p.start()
	}
	return p.run, p.err
}
func (profileInformationPlan) Transcripts() (string, string) {
	return "/state/demo/review/reviewer/messages.jsonl", "/state/demo/dev/coder/messages.jsonl"
}
func (profileInformationPlan) Notes() []tools.Information {
	return []tools.Information{{Key: "note", Value: "unchanged"}}
}

func wantProfileMessageMeta(t *testing.T, output string, meta tools.ToolMeta, model, transcript string) {
	t.Helper()
	if meta.CallerTranscript != "" {
		t.Errorf("caller transcript exposed in meta: %+v", meta)
	}
	if meta.Model != model {
		t.Errorf("meta.Model = %q, want %q", meta.Model, model)
	}
	if meta.Transcript != transcript {
		t.Errorf("meta.Transcript = %q, want %q", meta.Transcript, transcript)
	}
	if head, _, _ := strings.Cut(output, "\n"); strings.Contains(head, "/state/") || strings.Contains(head, "model") || strings.Contains(head, "transcript") {
		t.Errorf("v2 head leaked model or transcript: %s", output)
	}
}

func TestProfileMessageModelInformation(t *testing.T) {
	for _, mode := range []string{"inline", "handled"} {
		for _, value := range []struct {
			name, model string
			legacy      bool
		}{
			{"effort", "/models/shared.json@high", false},
			{"no-effort", "/models/shared.json", false},
			{"unavailable-or-withheld", "", false},
			{"legacy", "", true},
		} {
			for _, failed := range []bool{false, true} {
				name := value.name + "/answered"
				if failed {
					name = value.name + "/failed"
				}
				t.Run(mode+"/"+name, func(t *testing.T) {
					f := newProfileMessageHandleFixture(t, nil, nil)
					p := &profileMessageTool{host: f.host, settings: sessionfs.NativeProfileMessageSettings{ResultMaxBytes: 1024}}
					r := &controlRun{started: make(chan struct{}), done: make(chan struct{})}
					r.begin()
					var run ProfileMessageRun = &profileInformationRun{controlRun: r, model: value.model}
					if value.legacy {
						run = r
					}
					outcome := ProfileMessageOutcome{Text: "caller_transcript: answer text\nmodel: not metadata"}
					if failed {
						outcome.Err = ErrProfileNoAnswer
					}
					// Completion after Start is synchronized with the caller, not a sleep.
					started := make(chan struct{})
					go func() { <-started; r.finish(outcome) }()
					plan := profileInformationPlan{run: run, start: func() { close(started) }}
					var res tools.Result
					var err error
					if mode == "inline" {
						res, err = p.runInline(context.Background(), "call", "review/reviewer", plan)
					} else {
						res, err = p.runHandle(context.Background(), "call", "review/reviewer", "check", "owner", plan, 5*time.Second)
					}
					if err != nil {
						t.Fatal(err)
					}
					out, err := tools.Render(tools.ResultFormatV2, "call", res)
					if err != nil {
						t.Fatal(err)
					}
					wantProfileMessageMeta(t, out, res.Meta, value.model, "/state/demo/review/reviewer/messages.jsonl")
					if !failed && !strings.Contains(out, outcome.Text) {
						t.Errorf("answer text changed: %s", out)
					}
					if mode == "handled" && strings.Contains(out, "is still working") {
						t.Fatalf("did not complete within block: %s", out)
					}
				})
			}
		}
	}
}

func TestProfileMessageModelInformationRunningAndQueued(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "running-known", true: "queued-unselected"}[queued], func(t *testing.T) {
			f := newProfileMessageHandleFixture(t, nil, nil)
			p := &profileMessageTool{host: f.host}
			r := &controlRun{queued: queued, started: make(chan struct{}), done: make(chan struct{})}
			model := "/models/shared.json@high"
			if queued {
				model = ""
			} else {
				r.begin()
			}
			defer r.finish(ProfileMessageOutcome{Text: "done"})
			run := &profileInformationRun{controlRun: r, model: model}
			res, err := p.runHandle(context.Background(), "call", "review/reviewer", "check", "owner", profileInformationPlan{run: run}, 0)
			if err != nil {
				t.Fatal(err)
			}
			out, err := tools.Render(tools.ResultFormatV2, "call", res)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out, "/state/") || strings.Contains(out, "model") {
				t.Errorf("v2 running handle leaked host path or model: %s", out)
			}
			state := "running"
			if queued {
				state = "queued"
			}
			if res.Meta.State != state || res.Meta.Summary == "" {
				t.Errorf("meta = %+v, want state %s", res.Meta, state)
			}
			head := v2HeadOf(t, out)
			if queued && head["state"] != "queued" {
				t.Errorf("queued head = %v", head)
			} else if !queued && head["state"] != nil {
				t.Errorf("running head must omit state: %v", head)
			}
		})
	}
}

func TestProfileMessageModelInformationCancellationAndStartFailure(t *testing.T) {
	f := newProfileMessageHandleFixture(t, nil, nil)
	p := &profileMessageTool{host: f.host}
	r := &controlRun{started: make(chan struct{}), done: make(chan struct{})}
	r.begin()
	run := &profileInformationRun{controlRun: r, model: "/models/shared.json@high"}
	ctx, cancel := context.WithCancel(context.Background())
	plan := profileInformationPlan{run: run, start: cancel}
	res, err := p.runInline(ctx, "call", "review/reviewer", plan)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(tools.ResultFormatV2, "call", res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"error":"cancelled"`) || res.Meta.State != "stopped" || len(r.stopped()) != 1 {
		t.Fatalf("cancellation changed: %s (%+v)", out, res.Meta)
	}

	// The handled branch still propagates the context error rather than synthesizing text.
	r = &controlRun{started: make(chan struct{}), done: make(chan struct{})}
	r.begin()
	defer r.finish(ProfileMessageOutcome{})
	ctx, cancel = context.WithCancel(context.Background())
	plan = profileInformationPlan{run: &profileInformationRun{controlRun: r, model: run.model}, start: cancel}
	res, err = p.runHandle(ctx, "call", "review/reviewer", "check", "owner", plan, time.Second)
	if !errors.Is(err, context.Canceled) || res.Body != "" {
		t.Fatalf("want propagated cancellation, got %+v, %v", res, err)
	}

	plan = profileInformationPlan{err: ErrProfileNoAnswer}
	res, err = p.runHandle(context.Background(), "call", "review/reviewer", "check", "owner", plan, 0)
	if err != nil {
		t.Fatal(err)
	}
	out, err = tools.Render(tools.ResultFormatV2, "call", res)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"error":"profile_no_answer"`) || strings.Contains(out, "/state/") {
		t.Fatalf("start failure = %s", out)
	}
	// A nil run is safe at the shared information boundary.
	info := profileMessageInformation(plan, nil)
	if len(info) != 2 {
		t.Fatalf("nil run changed plan information: %#v", info)
	}
}
