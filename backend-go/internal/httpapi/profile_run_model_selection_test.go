package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"jad/backend-go/internal/session"
)

func TestProfileRunModelSelection(t *testing.T) {
	for _, outcome := range []string{"completed", "failed", "unselected"} {
		t.Run(outcome, func(t *testing.T) {
			f := newProfileRunFixture(t, 0)
			original := f.resolver.resolved.Runner
			entered := make(chan struct{})
			publish := make(chan struct{})
			published := make(chan struct{})
			want := session.ModelSelection{File: "/models/selected.json", Effort: "high", Own: true}
			f.resolver.resolved.Runner = runnerFunc(func(ctx context.Context, input json.RawMessage, options session.RunOptions) (session.RunResult, error) {
				close(entered)
				select {
				case <-publish:
				case <-ctx.Done():
					return session.RunResult{}, ctx.Err()
				}
				if outcome != "unselected" {
					options.OnModelSelected(want)
				}
				close(published)
				result, err := original.Run(ctx, input, options)
				if outcome != "completed" {
					return session.RunResult{}, errors.New("fixture failure")
				}
				return result, err
			})
			run := f.start(t, context.Background())
			<-entered
			if got, ok := run.ModelSelection(); ok || got != (session.ModelSelection{}) {
				t.Fatalf("before preparation: %+v, %v", got, ok)
			}
			// Read concurrently with publication and termination, as a tool polling
			// a still-running handle would. Every read must be a whole value copy.
			reading := make(chan struct{})
			stopReading := make(chan struct{})
			readResult := make(chan bool, 1)
			go func() {
				close(reading)
				valid := true
				for {
					select {
					case <-stopReading:
						readResult <- valid
						return
					default:
						got, ok := run.ModelSelection()
						valid = valid && ((ok && got == want && outcome != "unselected") || (!ok && got == (session.ModelSelection{})))
					}
				}
			}()
			t.Cleanup(func() {
				close(stopReading)
				if !<-readResult {
					t.Error("concurrent reader observed an inconsistent selection")
				}
			})
			<-reading
			close(publish)
			<-published
			<-f.started
			got, ok := run.ModelSelection()
			if outcome == "unselected" {
				if ok || got != (session.ModelSelection{}) {
					t.Fatalf("unselected run: %+v, %v", got, ok)
				}
			} else if !ok || got != want {
				t.Fatalf("running selection: %+v, %v; want %+v", got, ok, want)
			}
			// Mutating the returned value must not change the retained snapshot.
			got.File = "changed copy"
			close(f.release)
			awaitProfileRunDone(t, run)
			if outcome == "completed" && run.Status() != "completed" || outcome != "completed" && run.Status() != "failed" {
				t.Fatalf("terminal status = %s", run.Status())
			}
			got, ok = run.ModelSelection()
			if outcome == "unselected" {
				if ok || got != (session.ModelSelection{}) {
					t.Fatalf("terminal unselected run: %+v, %v", got, ok)
				}
			} else if !ok || got != want {
				t.Fatalf("terminal selection: %+v, %v; want %+v", got, ok, want)
			}
		})
	}
}
