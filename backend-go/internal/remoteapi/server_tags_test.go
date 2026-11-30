package remoteapi

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

// taggedFakeRun is a fake run that reports tags, as the application's sub-agent runs do.
type taggedFakeRun struct {
	*fakeRun
	mu    sync.Mutex
	tags  []string
	calls int
}

func (r *taggedFakeRun) Tags() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	return append([]string(nil), r.tags...)
}

// wrappingBackend hands out the fake backend's runs through wrap, when set.
type wrappingBackend struct {
	*fakeBackend
	wrap func(*fakeRun) Run
}

func (b *wrappingBackend) StartSubagent(ctx context.Context, r SubagentRequest) (Run, error) {
	run, err := b.fakeBackend.StartSubagent(ctx, r)
	if err != nil || b.wrap == nil {
		return run, err
	}
	return b.wrap(run.(*fakeRun)), nil
}

func subagentBody(requestID string, tags any) map[string]any {
	body := map[string]any{"session": "main", "profile": "review/a", "agent": "explore", "task": "t", "request_id": requestID}
	if tags != nil {
		body["tags"] = tags
	}
	return body
}

func TestStartSubagentTagsKeepPresence(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	for _, c := range []struct {
		name string
		tags any
		want []string
	}{
		{"absent", nil, nil},
		{"empty", json.RawMessage(`[]`), []string{}},
		{"list", json.RawMessage(` [ "a" , "b c" ] `), []string{"a", "b c"}},
	} {
		if status, body := f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-tags-"+c.name, c.tags)); status != 202 {
			t.Fatalf("%s: %d %v", c.name, status, body)
		}
		f.backend.mu.Lock()
		got := f.backend.subs[len(f.backend.subs)-1].Tags
		f.backend.mu.Unlock()
		if (got == nil) != (c.want == nil) || !reflect.DeepEqual(append([]string{}, got...), append([]string{}, c.want...)) {
			t.Fatalf("%s: tags %#v, want %#v", c.name, got, c.want)
		}
	}
}

func TestStartRefusesMalformedTagsBeforeTheBackend(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	for name, tags := range map[string]string{"null": `null`, "string": `"a"`, "object": `{}`, "null item": `[null]`, "number item": `[123]`, "mixed": `["a",1]`, "nested": `[["a"]]`} {
		status, body := f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-badtags-1", json.RawMessage(tags)))
		if status != 400 || body["code"] != "bad_request" {
			t.Fatalf("%s: %d %v", name, status, body)
		}
	}
	for name, tags := range map[string]string{"list": `["a"]`, "empty": `[]`, "null": `null`} {
		message := map[string]any{"session": "main", "profile": "review/a", "message": "hi", "request_id": "req-badtags-2", "tags": json.RawMessage(tags)}
		if status, body := f.do("POST", Prefix+"/messages", secretA, message); status != 400 || body["code"] != "bad_request" {
			t.Fatalf("message with %s tags: %d %v", name, status, body)
		}
	}
	f.backend.mu.Lock()
	defer f.backend.mu.Unlock()
	if len(f.backend.subs) != 0 || len(f.backend.messages) != 0 {
		t.Fatalf("a refused start reached the backend: %d subagents, %d messages", len(f.backend.subs), len(f.backend.messages))
	}
}

func TestStartRequestIDFingerprintCoversTags(t *testing.T) {
	f := newFixture(t, defaultTable(t), nil)
	for index, c := range []struct {
		name        string
		first, then any
	}{
		{"absent then empty", nil, json.RawMessage(`[]`)},
		{"empty then absent", json.RawMessage(`[]`), nil},
		{"empty then list", json.RawMessage(`[]`), json.RawMessage(`["a"]`)},
		{"list then other", json.RawMessage(`["a"]`), json.RawMessage(`["b"]`)},
	} {
		id := fmt.Sprintf("req-fp-%d", index)
		if status, body := f.do("POST", Prefix+"/subagents", secretA, subagentBody(id, c.first)); status != 202 {
			t.Fatalf("%s first: %d %v", c.name, status, body)
		}
		if status, body := f.do("POST", Prefix+"/subagents", secretA, subagentBody(id, c.then)); status != 409 || body["code"] != "request_id_reused" {
			t.Fatalf("%s: reuse with other tags gave %d %v", c.name, status, body)
		}
	}
	// The same tags in other spacing are the same request: the run comes back.
	status, first := f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-fp-same-1", json.RawMessage(`["a","b"]`)))
	if status != 202 {
		t.Fatalf("first: %d %v", status, first)
	}
	status, again := f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-fp-same-1", json.RawMessage(` [ "a" ,"b" ] `)))
	if status != 200 || again["id"] != first["id"] {
		t.Fatalf("repeat: %d %v, want the run %v", status, again, first["id"])
	}
}

func TestRunViewShowsTagsLiveAndAfterTheEnd(t *testing.T) {
	wrapping := &wrappingBackend{}
	f := newFixture(t, defaultTable(t), func(opts *Options) {
		wrapping.fakeBackend = opts.Backend.(*fakeBackend)
		opts.Backend = wrapping
	})
	var tagged *taggedFakeRun
	wrapping.wrap = func(run *fakeRun) Run {
		tagged = &taggedFakeRun{fakeRun: run, tags: []string{"alpha", "beta"}}
		return tagged
	}
	status, body := f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-view-tags", nil))
	if status != 202 || body["state"] != "running" || !reflect.DeepEqual(body["tags"], []any{"alpha", "beta"}) {
		t.Fatalf("live view: %d %v", status, body)
	}
	id := body["id"].(string)
	tagged.finish(RunResult{State: "done", Text: "ok"})
	status, body = f.do("GET", Prefix+"/runs/"+id, secretA, nil)
	if status != 200 || body["state"] != "done" || !reflect.DeepEqual(body["tags"], []any{"alpha", "beta"}) {
		t.Fatalf("ended view: %d %v", status, body)
	}

	// An untagged run, one with an empty list and a plain Run have no tags key.
	for name, wrap := range map[string]func(*fakeRun) Run{
		"plain": nil,
		"empty": func(run *fakeRun) Run { return &taggedFakeRun{fakeRun: run, tags: []string{}} },
	} {
		wrapping.wrap = wrap
		status, body = f.do("POST", Prefix+"/subagents", secretA, subagentBody("req-view-"+name, nil))
		if _, present := body["tags"]; status != 202 || present {
			t.Fatalf("%s: %d %v", name, status, body)
		}
	}
	status, body = f.do("POST", Prefix+"/messages", secretA, map[string]any{"session": "main", "profile": "review/a", "message": "hi", "request_id": "req-view-msg"})
	if _, present := body["tags"]; status != 202 || present {
		t.Fatalf("message run: %d %v", status, body)
	}
}

// The view's tags are its own: changing them does not change the run's.
func TestRunViewTagsAreACopy(t *testing.T) {
	run := &taggedFakeRun{fakeRun: newFakeRun(), tags: []string{"alpha"}}
	server := &Server{}
	server.opts.Store(&Options{Now: time.Now})
	view := server.view(&runEntry{id: "rr_x", kind: "subagent", run: run, started: time.Now()}, 0)
	view.Tags[0] = "changed"
	if got := run.Tags(); got[0] != "alpha" {
		t.Fatalf("the run's tags changed through the view: %v", got)
	}
}
