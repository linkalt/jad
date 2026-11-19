package native

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/remoteapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// taggedPeerRun is a peer run with the tags its backend resolved, as the app's remote run has.
type taggedPeerRun struct {
	*peerRun
	tags []string
}

func (r *taggedPeerRun) Tags() []string { return append([]string(nil), r.tags...) }

// taggedPeerBackend resolves tags as the app does: a request's tags replace (or, as [], clear), and
// a resume that names none keeps its source's. inherited seeds sources the peer API no longer keeps.
type taggedPeerBackend struct {
	*peerBackend
	mu        sync.Mutex
	inherited map[string][]string
}

func (b *taggedPeerBackend) StartSubagent(ctx context.Context, r remoteapi.SubagentRequest) (remoteapi.Run, error) {
	run, err := b.peerBackend.StartSubagent(ctx, r)
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	tags := r.Tags
	if tags == nil && r.Resume != "" {
		tags = b.inherited[r.Resume]
	}
	b.inherited[r.RunID] = append([]string(nil), tags...)
	return &taggedPeerRun{peerRun: run.(*peerRun), tags: append([]string(nil), tags...)}, nil
}

// wireLog records each request the peer is sent (method, path and body) before the peer's own
// handler, or a stand-in for an old or refusing server, answers it.
type wireLog struct {
	mu       sync.Mutex
	requests []wireRequest
}

type wireRequest struct {
	method, path string
	body         []byte
}

func (l *wireLog) all() []wireRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]wireRequest(nil), l.requests...)
}

// posts are the bodies of the sub-agent starts the peer was sent.
func (l *wireLog) posts() [][]byte {
	var bodies [][]byte
	for _, request := range l.all() {
		if request.method == http.MethodPost && strings.HasSuffix(request.path, "/subagents") {
			bodies = append(bodies, request.body)
		}
	}
	return bodies
}

// tagsPeer is a peer whose backend resolves tags, with its wire logged. answer, when set, answers a
// request in place of the peer API (return false to pass it on).
type tagsPeer struct {
	*peer
	tagged *taggedPeerBackend
	wire   *wireLog
}

func startTagsPeer(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, body []byte) bool) *tagsPeer {
	t.Helper()
	var tagged *taggedPeerBackend
	p := startPeerWith(t, peerGrant, func(options *remoteapi.Options) {
		tagged = &taggedPeerBackend{peerBackend: options.Backend.(*peerBackend), inherited: map[string][]string{}}
		options.Backend = tagged
	}, 0)
	wire := &wireLog{}
	p.handler.mu.Lock()
	api := p.handler.next
	p.handler.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		wire.mu.Lock()
		wire.requests = append(wire.requests, wireRequest{method: r.Method, path: r.URL.Path, body: body})
		wire.mu.Unlock()
		if answer != nil && answer(w, r, body) {
			return
		}
		api.ServeHTTP(w, r)
	})
	p.handler.mu.Unlock()
	return &tagsPeer{peer: p, tagged: tagged, wire: wire}
}

func (f *remoteSubagentFixture) call(t *testing.T, arguments map[string]any) string {
	t.Helper()
	arguments["agent"] = remoteAgent
	if _, ok := arguments["task"]; !ok {
		arguments["task"] = "find the answer"
	}
	out, err := execToolText(f.tool, context.Background(), arguments, tools.ExecutionContext{CallID: "call", SessionKey: remoteCaller.SessionKey, ResultFormat: f.format})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// callMeta is call that also returns the run's meta, where its tags are: v2 never shows them to
// the model.
func (f *remoteSubagentFixture) callMeta(t *testing.T, arguments map[string]any) (string, tools.ToolMeta) {
	t.Helper()
	arguments["agent"] = remoteAgent
	if _, ok := arguments["task"]; !ok {
		arguments["task"] = "find the answer"
	}
	execution := tools.ExecutionContext{CallID: "call", SessionKey: remoteCaller.SessionKey, ResultFormat: f.format}
	res, err := f.tool.ExecuteResult(context.Background(), arguments, execution)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Render(f.format, execution.CallID, res)
	if err != nil {
		t.Fatal(err)
	}
	return out, res.Meta.Clone()
}

// handles are the caller's async handles, newest first. It is also read from the peer's start hook,
// off the test goroutine, so a failed list is no handles rather than a t.Fatal.
func (f *remoteSubagentFixture) handles() []asyncmgr.ListItem {
	list, err := f.host.Manager().List(asyncmgr.ListQuery{Owner: remoteCaller.SessionKey})
	if err != nil {
		return nil
	}
	return list.Items
}

// bodyTags is the raw tags value of a start body: absent is "", otherwise the JSON as sent.
func bodyTags(t *testing.T, body []byte) string {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatalf("start body %q: %v", body, err)
	}
	return string(fields["tags"])
}

// finishNext ends the peer's run index with a done answer once it starts.
func finishNext(t *testing.T, p *tagsPeer, index int, text string) {
	go func() { p.backend.run(t, index).finish(remoteapi.RunResult{State: "done", Text: text}) }()
}

// remoteRunPattern hides the random remote run id and content token, so two results can be compared byte for byte.
var remoteRunPattern = regexp.MustCompile(`rr_[0-9a-f]{16}|token=\S+`)

// A fresh call sends its canonical tags, its handle has them from registration on, and every result
// of its run shows them; an untagged call sends no tags key and its result has no tags line.
func TestRemoteSubagentFreshTagsInlineAndHandled(t *testing.T) {
	t.Run("inline", func(t *testing.T) {
		p := startTagsPeer(t, nil)
		f := newTagsFixture(t, p)
		finishNext(t, p, 0, "the answer")
		tagged, taggedMeta := f.callMeta(t, map[string]any{"tags": []any{" Alpha", "beta", "alpha"}, "block_ms": json.Number("5000")})
		finishNext(t, p, 1, "the answer")
		untagged, untaggedMeta := f.callMeta(t, map[string]any{"block_ms": json.Number("5000")})
		if !reflect.DeepEqual(taggedMeta.Tags, []string{"alpha", "beta"}) || untaggedMeta.Tags != nil {
			t.Fatalf("tagged inline meta tags = %q, untagged = %q:\n%s", taggedMeta.Tags, untaggedMeta.Tags, tagged)
		}
		posts := p.wire.posts()
		if len(posts) != 2 || bodyTags(t, posts[0]) != `["alpha","beta"]` || bodyTags(t, posts[1]) != "" {
			t.Fatalf("start bodies = %q", posts)
		}
		if subs := p.backend.subs; !reflect.DeepEqual(subs[0].Tags, []string{"alpha", "beta"}) || subs[1].Tags != nil {
			t.Fatalf("peer requests = %+v", subs)
		}
		// v2 never shows tags to the model: the tagged result is the untagged one byte for byte.
		if remoteRunPattern.ReplaceAllString(tagged, "rr_x") != remoteRunPattern.ReplaceAllString(untagged, "rr_x") {
			t.Fatalf("tagged and untagged results differ:\n%s\n----\n%s", tagged, untagged)
		}
		if strings.Contains(tagged, "tags") || strings.Contains(untagged, "tags") {
			t.Fatalf("a v2 result names tags:\n%s\n----\n%s", tagged, untagged)
		}
	})
	t.Run("handled", func(t *testing.T) {
		p := startTagsPeer(t, nil)
		f := newTagsFixture(t, p)
		atStart := make(chan []asyncmgr.ListItem, 2)
		p.backend.onSubagentStart = func() { atStart <- f.handles() }
		pending, pendingMeta := f.callMeta(t, map[string]any{"tags": []any{"alpha"}, "block_ms": json.Number("0")})
		id := remoteRunHandle.FindString(pending)
		if id == "" || !reflect.DeepEqual(pendingMeta.Tags, []string{"alpha"}) || pendingMeta.State != subagentRunRunning {
			t.Fatalf("pending result (meta %+v):\n%s", pendingMeta, pending)
		}
		if items := <-atStart; len(items) != 1 || items[0].ID != id || !reflect.DeepEqual(items[0].Tags, []string{"alpha"}) {
			t.Fatalf("handles when the remote run started = %+v", items)
		}
		// v2 text never shows tags; the handle carries them for the UI.
		if list := f.asyncCall(t, map[string]any{"action": "list"}); !strings.Contains(list, id+" running remote_subagent: ") || strings.Contains(list, "tags") {
			t.Fatalf("live list:\n%s", list)
		}
		if items := f.handles(); len(items) != 1 || items[0].ID != id || !reflect.DeepEqual(items[0].Tags, []string{"alpha"}) {
			t.Fatalf("live handle = %+v", items)
		}
		if status := f.asyncCall(t, map[string]any{"action": "status", "id": id}); !strings.Contains(status, "remote agent run") || strings.Contains(status, "tags") {
			t.Fatalf("live status:\n%s", status)
		}
		finishNext(t, p, 0, "found it")
		waited := f.asyncCall(t, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
		if !strings.Contains(waited, "== "+id+" done") || !strings.Contains(waited, "found it") || strings.Contains(waited, "tags") {
			t.Fatalf("wait:\n%s", waited)
		}
		// An untagged handle shows no tags anywhere.
		finishNext(t, p, 1, "found it")
		plain := remoteRunHandle.FindString(f.call(t, map[string]any{"block_ms": json.Number("0")}))
		if items := <-atStart; len(items) == 0 || items[0].ID != plain || items[0].Tags != nil {
			t.Fatalf("untagged handle at start = %+v", items)
		}
		if waited := f.asyncCall(t, map[string]any{"action": "wait", "ids": []any{plain}, "wait_ms": json.Number("10000")}); strings.Contains(waited, "tags") {
			t.Fatalf("untagged wait names tags:\n%s", waited)
		}
		// A restart of the async folder keeps the handle's tags.
		f.host.Close()
		recovered, err := NewAsyncHost(f.host.dir, asyncmgr.DefaultConfig(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer recovered.Close()
		entry, err := recovered.Manager().Status(remoteCaller.SessionKey, id)
		if err != nil || entry.State != asyncmgr.StateDone || !reflect.DeepEqual(entry.Tags, []string{"alpha"}) {
			t.Fatalf("after restart = %+v %v", entry, err)
		}
	})
}

// sourceRun starts and ends a tagged run on the peer and returns its "peer/rr_…" reference.
func sourceRun(t *testing.T, f *remoteSubagentFixture, p *tagsPeer, tags []any) string {
	t.Helper()
	finishNext(t, p, len(p.backend.subs), "source answer")
	out := f.call(t, map[string]any{"tags": tags, "block_ms": json.Number("5000")})
	reference, _ := v2HeadOf(t, out)["remote_run"].(string)
	if reference == "" {
		t.Fatalf("source run:\n%s", out)
	}
	return reference
}

// A handled resume that names no tags reads them from its source before it registers, so its handle
// has them from the start; the body still names none, so the remote resolves them itself.
func TestRemoteResumeOmittedTagsArePreflightedForTheHandle(t *testing.T) {
	p := startTagsPeer(t, nil)
	f := newTagsFixture(t, p)
	source := sourceRun(t, f, p, []any{"alpha", "beta"})
	atStart := make(chan []asyncmgr.ListItem, 1)
	p.backend.onSubagentStart = func() { atStart <- f.handles() }
	before := len(p.wire.all())
	pending, pendingMeta := f.callMeta(t, map[string]any{"resume": source, "task": "more", "block_ms": json.Number("0")})
	id := remoteRunHandle.FindString(pending)
	if id == "" || !reflect.DeepEqual(pendingMeta.Tags, []string{"alpha", "beta"}) {
		t.Fatalf("pending resume (meta %+v):\n%s", pendingMeta, pending)
	}
	if items := <-atStart; len(items) != 1 || items[0].ID != id || !reflect.DeepEqual(items[0].Tags, []string{"alpha", "beta"}) {
		t.Fatalf("handles when the resumed run started = %+v", items)
	}
	sent := p.wire.all()[before:]
	if len(sent) < 2 || sent[0].method != http.MethodGet || !strings.HasSuffix(sent[0].path, "/runs/"+strings.TrimPrefix(source, "peer/")) || sent[1].method != http.MethodPost {
		t.Fatalf("the resume did not read its source before the start: %+v", sent)
	}
	if posts := p.wire.posts(); bodyTags(t, posts[1]) != "" || p.backend.subs[1].Tags != nil {
		t.Fatalf("an omitted-tags resume sent tags: %q", posts[1])
	}
	finishNext(t, p, 1, "more found")
	waited := f.asyncCall(t, map[string]any{"action": "wait", "ids": []any{id}, "wait_ms": json.Number("10000")})
	if !strings.Contains(waited, "== "+id+" done") || !strings.Contains(waited, "more found") || strings.Contains(waited, "tags") {
		t.Fatalf("wait:\n%s", waited)
	}
}

// An inline resume has no handle, so it reads nothing before its start; its result has the tags the
// remote resolved.
func TestRemoteInlineResumeOmittedTagsHasNoPreflight(t *testing.T) {
	p := startTagsPeer(t, nil)
	f := newTagsFixture(t, p)
	source := sourceRun(t, f, p, []any{"alpha"})
	inline := newSyncRemoteTool(t, f)
	before := len(p.wire.all())
	finishNext(t, p, 1, "more found")
	res, err := inline.ExecuteResult(context.Background(), map[string]any{"task": "more", "agent": remoteAgent, "resume": source, "block_ms": json.Number("5000")}, f.callerContext(remoteCaller))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(res.Meta.Tags, []string{"alpha"}) || res.Error != "" || res.Body != "more found" {
		t.Fatalf("inline resume result (meta %+v): %+v", res.Meta, res)
	}
	if sent := p.wire.all()[before:]; len(sent) == 0 || sent[0].method != http.MethodPost {
		t.Fatalf("an inline resume read before its start: %+v", sent)
	}
}

// A source the remote no longer keeps answers the preflight 404; the resume goes on with an untagged
// handle, and its results carry the tags the remote resolved.
func TestRemoteResumePreflightNotFoundContinuesUntagged(t *testing.T) {
	p := startTagsPeer(t, nil)
	p.tagged.inherited["rr_0123456789abcdef"] = []string{"kept"}
	f := newTagsFixture(t, p)
	atStart := make(chan []asyncmgr.ListItem, 1)
	p.backend.onSubagentStart = func() { atStart <- f.handles() }
	finishNext(t, p, 0, "more found")
	out, meta := f.resumeRemoteMeta(t, 5000)
	if !reflect.DeepEqual(meta.Tags, []string{"kept"}) || !strings.HasSuffix(out, "\nmore found") || meta.State != subagentRunDone {
		t.Fatalf("resume result (meta %+v):\n%s", meta, out)
	}
	if items := <-atStart; len(items) != 1 || items[0].Tags != nil {
		t.Fatalf("handles when the resumed run started = %+v", items)
	}
	if sent := p.wire.all(); len(sent) < 2 || sent[0].method != http.MethodGet || sent[1].method != http.MethodPost {
		t.Fatalf("requests = %+v", sent)
	}
}

// Any other preflight failure refuses the resume before anything: no handle, no place, no start.
func TestRemoteResumePreflightFailureRefusesBeforeAnyWork(t *testing.T) {
	p := startTagsPeer(t, func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method != http.MethodGet {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"this token may not do that","code":"forbidden"}`))
		return true
	})
	f := newTagsFixture(t, p)
	out := f.resumeRemote(t, 0)
	if !strings.Contains(out, "remote_forbidden") || remoteRunHandle.MatchString(out) {
		t.Fatalf("refusal:\n%s", out)
	}
	if items := f.handles(); len(items) != 0 {
		t.Fatalf("a refused resume left handles: %+v", items)
	}
	if len(p.wire.posts()) != 0 || len(p.backend.subs) != 0 || f.manager.sessionRuns(remoteCaller.SessionKey) != 0 {
		t.Fatalf("a refused resume did work: posts %d subs %d", len(p.wire.posts()), len(p.backend.subs))
	}
}

// A resume that names tags reads nothing first: its tags replace the source's, and [] clears them,
// sent as a literal [] rather than null.
func TestRemoteResumeExplicitTagsReplaceOrClear(t *testing.T) {
	for _, test := range []struct {
		name      string
		tags      []any
		body      string
		want      []string
		shownTags []string
	}{
		{name: "replace", tags: []any{"Gamma"}, body: `["gamma"]`, want: []string{"gamma"}, shownTags: []string{"gamma"}},
		{name: "clear", tags: []any{}, body: `[]`, want: []string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := startTagsPeer(t, nil)
			f := newTagsFixture(t, p)
			source := sourceRun(t, f, p, []any{"alpha"})
			atStart := make(chan []asyncmgr.ListItem, 1)
			p.backend.onSubagentStart = func() { atStart <- f.handles() }
			before := len(p.wire.all())
			finishNext(t, p, 1, "more found")
			out, meta := f.callMeta(t, map[string]any{"resume": source, "task": "more", "tags": test.tags, "block_ms": json.Number("5000")})
			if !reflect.DeepEqual(meta.Tags, test.shownTags) || !strings.HasSuffix(out, "\nmore found") {
				t.Fatalf("result (meta %+v):\n%s", meta, out)
			}
			if sent := p.wire.all()[before:]; sent[0].method != http.MethodPost || bodyTags(t, sent[0].body) != test.body {
				t.Fatalf("requests = %+v", sent)
			}
			if !reflect.DeepEqual(p.backend.subs[1].Tags, test.want) {
				t.Fatalf("peer request tags = %#v", p.backend.subs[1].Tags)
			}
			items := <-atStart
			var registered []string
			if len(test.want) > 0 {
				registered = test.want
			}
			if len(items) != 1 || len(items[0].Tags) != len(registered) || (len(registered) > 0 && !reflect.DeepEqual(items[0].Tags, registered)) {
				t.Fatalf("handles when the resumed run started = %+v", items)
			}
		})
	}
}

// A server from before tags refuses a body with them. The refusal is the call's answer: the call is
// not sent again without its tags, and an untagged call still works there.
func TestRemoteOldServerRefusesTagsWithoutARetry(t *testing.T) {
	p := startTagsPeer(t, func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		if r.Method != http.MethodPost || !bytes.Contains(body, []byte(`"tags"`)) {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"json: unknown field \"tags\"","code":"bad_request"}`))
		return true
	})
	f := newTagsFixture(t, p)
	for _, block := range []string{"5000", "0"} {
		out := f.call(t, map[string]any{"tags": []any{"alpha"}, "block_ms": json.Number(block)})
		if !strings.Contains(out, "remote_failed") || remoteRunHandle.MatchString(out) {
			t.Fatalf("refused tags (block %s):\n%s", block, out)
		}
	}
	if posts := p.wire.posts(); len(posts) != 2 || len(p.backend.subs) != 0 {
		t.Fatalf("tagged calls were retried or started: %d posts, %d starts", len(posts), len(p.backend.subs))
	}
	finishNext(t, p, 0, "plain answer")
	if out := f.call(t, map[string]any{"block_ms": json.Number("5000")}); !strings.Contains(out, "plain answer") {
		t.Fatalf("untagged call on an old server:\n%s", out)
	}
}

// A remote profile message has no tags: its body names none and its result shows none.
func TestRemoteProfileMessageCarriesNoTags(t *testing.T) {
	p := startTagsPeer(t, nil)
	f := newRemoteMessageFixtureOn(t, p.peer, nil)
	go func() { p.backend.run(t, 0).finish(remoteapi.RunResult{State: "done", Text: "checked"}) }()
	out := f.send(t, remoteTarget, 5000, remoteCaller)
	if !strings.Contains(out, "checked") || strings.Contains(out, "tags") {
		t.Fatalf("message result:\n%s", out)
	}
	for _, request := range p.wire.all() {
		if request.method == http.MethodPost && bytes.Contains(request.body, []byte(`"tags"`)) {
			t.Fatalf("a message start sent tags: %s", request.body)
		}
	}
}

// Every remote result of a run that existed shows its tags: stopped with partial text, and failed.
func TestRemoteStoppedAndFailedResultsShowTags(t *testing.T) {
	for name, end := range map[string]remoteapi.RunResult{
		"stopped": {State: "stopped", Reason: "caller_cancelled", Text: "partial"},
		"failed":  {State: "failed", Code: "profile_failed", Message: "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			p := startTagsPeer(t, nil)
			f := newTagsFixture(t, p)
			go func() { p.backend.run(t, 0).finish(end) }()
			out, meta := f.callMeta(t, map[string]any{"tags": []any{"alpha"}, "block_ms": json.Number("5000")})
			if !reflect.DeepEqual(meta.Tags, []string{"alpha"}) || meta.State != name {
				t.Fatalf("%s result (meta %+v):\n%s", name, meta, out)
			}
		})
	}

}

// newTagsFixture is a sub-agent fixture on the tags peer with tag limits set, as configuration does.
func newTagsFixture(t *testing.T, p *tagsPeer) *remoteSubagentFixture {
	t.Helper()
	return newRemoteSubagentFixtureOn(t, p.peer, func(s *sessionfs.NativeSubagentSettings) { s.MaxTags, s.MaxTagChars = 4, 20 }).v2()
}
