package native

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"jad/backend-go/internal/asyncmgr"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

// Tests construct settings directly, bypassing the config loader's defaults.
func localTagsSettings(agents ...sessionfs.NativeSubagentAgent) sessionfs.NativeSubagentSettings {
	settings := subagentSettings(agents...)
	settings.MaxTags, settings.MaxTagChars = 4, 20
	return settings
}

func localTagsPersistedCatalog(t *testing.T, root string, launcher SubagentLauncher, keep int) (*tools.Catalog, *SubagentManager) {
	t.Helper()
	_, manager := persistedCatalog(t, root, launcher, keep)
	settings := localTagsSettings(agentNamed("explore"))
	settings.StorageDir, settings.PersistRuns, settings.KeepFinished = root, true, int64(keep)
	parent := withExecutors(t, readOnlyTool("read"))
	tool, err := NewSubagentToolWithManager(settings, parent, launcher, nil, manager)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := tools.NewCatalog(append(parent, tool))
	if err != nil {
		t.Fatal(err)
	}
	return catalog.WithResultFormat(tools.ResultFormatV2), manager
}

func TestSubagentLocalTagsQueued(t *testing.T) {
	first, second := make(chan struct{}), make(chan struct{})
	launched := make(chan string, 2)
	launcher := &fakeLauncher{run: func(ctx context.Context, r SubagentRequest) (SubagentResult, error) {
		launched <- r.Task
		release := first
		if r.Task == "second" {
			release = second
		}
		select {
		case <-release:
			return SubagentResult{Text: "answer"}, nil
		case <-ctx.Done():
			return SubagentResult{}, ctx.Err()
		}
	}}
	settings := localTagsSettings(agentNamed("explore"))
	settings.MaxConcurrent = 1
	f := newSubagentAsyncFixtureV2(t, asyncmgr.DefaultConfig(), settings, launcher)
	// This hook runs after registration but before publication or launcher startup.
	f.manager.afterBegin = func(id string) {
		entry, err := f.host.Manager().Status("s1", id)
		if err != nil || !reflect.DeepEqual(entry.Tags, []string{"work"}) {
			t.Errorf("registration: %+v %v", entry, err)
		}
		if f.manager.byID(id) != nil {
			t.Error("run published before registration hook")
		}
	}
	args := map[string]any{"task": "first", "tags": []any{" WORK ", "work"}, "block_ms": int64(0)}
	one := runIDOf(t, f.start(t, "s1", args))
	if task := <-launched; task != "first" {
		t.Fatalf("first launch = %s", task)
	}
	args["tags"].([]any)[0] = "mutated"
	out, outMeta := f.startMeta(t, "s1", map[string]any{"task": "second", "tags": []any{"work"}, "block_ms": int64(0)})
	two := runIDOf(t, out)
	// v2 shows the model the queued state only; the tags are in meta.
	if !strings.Contains(out, `"state":"queued"`) || strings.Contains(out, "tags") || outMeta.State != subagentRunQueued || !reflect.DeepEqual(outMeta.Tags, []string{"work"}) {
		t.Fatalf("queued result (meta %+v): %s", outMeta, out)
	}
	for id, state := range map[string]asyncmgr.State{one: asyncmgr.StateRunning, two: asyncmgr.StateQueued} {
		entry, err := f.host.Manager().Status("s1", id)
		if err != nil || entry.State != state || !reflect.DeepEqual(entry.Tags, []string{"work"}) {
			t.Fatalf("live: %+v %v", entry, err)
		}
		if entry.Label != "explore: "+f.manager.byID(id).view().task {
			t.Errorf("label changed: %q", entry.Label)
		}
		run := f.manager.byID(id)
		if !reflect.DeepEqual(run.view().tags, []string{"work"}) || !reflect.DeepEqual(run.manifest().Tags, []string{"work"}) {
			t.Fatal("live run lost tags")
		}
	}
	list, err := f.host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all"})
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("list = %+v %v", list, err)
	}
	for _, item := range list.Items {
		if !reflect.DeepEqual(item.Tags, []string{"work"}) {
			t.Fatalf("list item = %+v", item)
		}
	}
	select {
	case task := <-launched:
		t.Fatalf("queued run launched: %s", task)
	default:
	}
	close(first)
	<-f.manager.byID(one).done
	if task := <-launched; task != "second" {
		t.Fatalf("next launch = %s", task)
	}
	entry, err := f.host.Manager().Status("s1", two)
	if err != nil || entry.State != asyncmgr.StateRunning || !reflect.DeepEqual(entry.Tags, []string{"work"}) {
		t.Fatalf("dequeued = %+v %v", entry, err)
	}
	close(second)
	<-f.manager.byID(two).done
	for _, id := range []string{one, two} {
		wait, err := f.host.Manager().Wait(context.Background(), "s1", []string{id}, 0)
		if err != nil || len(wait.Signals) != 1 || !reflect.DeepEqual(wait.Signals[0].Tags, []string{"work"}) {
			t.Fatalf("wait = %+v %v", wait, err)
		}
	}
	// Terminal/read rows must retain the registration metadata through async restart.
	f.host.Close()
	recovered, err := NewAsyncHost(filepath.Join(f.dir, ".async"), asyncmgr.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	for _, id := range []string{one, two} {
		entry, err := recovered.Manager().Status("s1", id)
		if err != nil || entry.State != asyncmgr.StateDone || !reflect.DeepEqual(entry.Tags, []string{"work"}) {
			t.Fatalf("restart = %+v %v", entry, err)
		}
	}
}

func TestSubagentLocalTagsTerminal(t *testing.T) {
	for _, state := range []string{subagentRunDone, subagentRunFailed, subagentRunStopped} {
		t.Run(state, func(t *testing.T) {
			release := make(chan struct{})
			launcher := &fakeLauncher{run: func(ctx context.Context, r SubagentRequest) (SubagentResult, error) {
				select {
				case <-release:
					if state == subagentRunFailed {
						return SubagentResult{}, errors.New("failed")
					}
					return SubagentResult{Text: "answer"}, nil
				case <-ctx.Done():
					return SubagentResult{Text: "partial"}, ctx.Err()
				}
			}}
			f := newSubagentAsyncFixture(t, asyncmgr.DefaultConfig(), localTagsSettings(agentNamed("explore")), launcher)
			id := runIDOf(t, f.start(t, "s1", map[string]any{"task": "go", "tags": []any{"task"}, "block_ms": int64(0)}))
			run := f.manager.byID(id)
			if state == subagentRunStopped {
				stop, err := f.host.Manager().Stop(context.Background(), "s1", id, "user_stop")
				if err != nil || !reflect.DeepEqual(stop.Tags, []string{"task"}) {
					t.Fatalf("stop = %+v %v", stop, err)
				}
			} else {
				close(release)
			}
			<-run.done
			view := run.view()
			if view.state != state || !reflect.DeepEqual(view.tags, []string{"task"}) {
				t.Fatalf("terminal = %+v", view)
			}
			output, err := tools.Render(tools.ResultFormatV1, "call", (&subagentTool{}).renderRun("call", view, ""))
			if err != nil || strings.Count(output, "tags: [\"task\"]") != 1 {
				t.Fatalf("render = %q %v", output, err)
			}
			wait, err := f.host.Manager().Wait(context.Background(), "s1", []string{id}, 0)
			if state == subagentRunStopped {
				// Stop consumes its terminal signal; it already returned the full metadata.
				if err != nil || len(wait.Signals) != 0 {
					t.Fatalf("stop wait = %+v %v", wait, err)
				}
			} else if err != nil || len(wait.Signals) != 1 || !reflect.DeepEqual(wait.Signals[0].Tags, []string{"task"}) {
				t.Fatalf("wait = %+v %v", wait, err)
			}
		})
	}
	// Stop before a queued child's launcher is called, not just a running child.
	settings := localTagsSettings(agentNamed("explore"))
	settings.MaxConcurrent = 1
	f := newSubagentAsyncFixture(t, asyncmgr.DefaultConfig(), settings, blockedLauncher(make(chan struct{}), nil))
	f.start(t, "s1", map[string]any{"task": "hold", "block_ms": int64(0)})
	id := runIDOf(t, f.start(t, "s1", map[string]any{"task": "queued", "tags": []any{"queued"}, "block_ms": int64(0)}))
	if _, err := f.host.Manager().Stop(context.Background(), "s1", id, "user_stop"); err != nil {
		t.Fatal(err)
	}
	run := f.manager.byID(id)
	<-run.done
	if v := run.view(); v.state != subagentRunStopped || !reflect.DeepEqual(v.tags, []string{"queued"}) {
		t.Fatalf("queued stop = %+v", v)
	}
}

func TestSubagentLocalTagsRendering(t *testing.T) {
	tags := []string{"a,b", "quote\"\n😀"}
	encoded, _ := tools.MarshalJSON(tags)
	for _, state := range []string{subagentRunQueued, subagentRunRunning, subagentRunDone, subagentRunFailed, subagentRunStopped, subagentRunTimedOut, subagentRunLost} {
		for _, text := range []string{"answer", ""} {
			plain := subagentRunView{state: state, agent: "explore", result: SubagentResult{Text: text}, dir: "/transcript", resumedFrom: "source", sandbox: "box", cut: true, resultMax: 1}
			before, err := tools.Render(tools.ResultFormatV1, "call", (&subagentTool{}).renderRun("call", plain, ""))
			if err != nil {
				t.Fatal(err)
			}
			plain.tags = tags
			after, err := tools.Render(tools.ResultFormatV1, "call", (&subagentTool{}).renderRun("call", plain, ""))
			if err != nil {
				t.Fatal(err)
			}
			line := "tags: " + string(encoded) + "\n"
			if strings.Count(after, line) != 1 || stripContentTokens(strings.Replace(after, line, "", 1)) != stripContentTokens(before) {
				t.Fatalf("%s text=%q:\nbefore=%s\nafter=%s", state, text, before, after)
			}
		}
	}
}

func TestSubagentLocalTagsRestoreAndResume(t *testing.T) {
	for _, restart := range []bool{false, true} {
		t.Run(fmt.Sprint("restart=", restart), func(t *testing.T) {
			root := t.TempDir()
			launcher := transcribingLauncher(t, root)
			catalog, manager := localTagsPersistedCatalog(t, root, launcher, 20)
			source := startedRunID(t, catalog, manager, "s1", `{"task":"first","tags":[" X ","y","x"]}`)
			if restart {
				_ = manager.Close()
				catalog, manager = localTagsPersistedCatalog(t, root, launcher, 20)
			}
			for _, tc := range []struct {
				suffix string
				want   []string
			}{
				{"", []string{"x", "y"}}, {`,"tags":[" NEW ","new"]`, []string{"new"}}, {`,"tags":[]`, nil}, {`,"tags":[" ","\t"]`, nil},
			} {
				before := len(manager.list("s1"))
				output := resumeCall(t, catalog, "s1", `{"resume":"`+source+`","task":"more"`+tc.suffix+`}`)
				if v2HeadOf(t, output)["resumed_from"] != source {
					t.Fatalf("resume = %s", output)
				}
				var child *subagentRun
				for _, view := range manager.list("s1") {
					if view.id != source && view.resumedFrom == source && view.task == "more" && !view.endedAt.IsZero() {
						run := manager.byID(view.id)
						// newest run is first in the manager's sorted list.
						child = run
						break
					}
				}
				if child == nil || len(manager.list("s1")) != before+1 {
					t.Fatal("resume did not create one child")
				}
				if child.config != manager.byID(source).config {
					t.Fatal("call tags changed config fingerprint")
				}
				if got := child.view().tags; !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("%s: tags=%v want=%v", tc.suffix, got, tc.want)
				}
				if got := manager.byID(source).view().tags; !reflect.DeepEqual(got, []string{"x", "y"}) {
					t.Fatalf("source mutated: %v", got)
				}
			}
			if output := restoredOutput(t, manager, "s1", source); strings.Count(output, "tags: [\"x\",\"y\"]") != 1 {
				t.Fatalf("source result = %s", output)
			}
			// The read-only manifest manager uses the same restore boundary, without recovery.
			reader := NewManifestSubagentManager(root)
			if got := reader.byID(source).view().tags; !reflect.DeepEqual(got, []string{"x", "y"}) {
				t.Fatalf("manifest reader = %v", got)
			}
			// An old manifest has no tags and loads as empty, without a version change.
			_ = manager.Close()
			path := filepath.Join(root, subagentManifestDir, source+".json")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var old map[string]any
			if err = json.Unmarshal(data, &old); err != nil {
				t.Fatal(err)
			}
			delete(old, "tags")
			data, _ = json.Marshal(old)
			if err = os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			_, legacy := localTagsPersistedCatalog(t, root, launcher, 20)
			if got := legacy.byID(source).view().tags; len(got) != 0 {
				t.Fatalf("old tags = %v", got)
			}
		})
	}
}

func TestSubagentLocalTagsLoweredLimits(t *testing.T) {
	for _, restart := range []bool{false, true} {
		for _, limit := range []string{"count", "UTF16"} {
			t.Run(fmt.Sprintf("restart=%v/%s", restart, limit), func(t *testing.T) {
				root := t.TempDir()
				launcher := transcribingLauncher(t, root)
				catalog, manager := localTagsPersistedCatalog(t, root, launcher, 10)
				source := startedRunID(t, catalog, manager, "s1", `{"task":"first","tags":["😀😀","other"]}`)
				if restart {
					_ = manager.Close()
					_, manager = localTagsPersistedCatalog(t, root, launcher, 10)
				}
				settings := localTagsSettings(agentWithTools("explore", "read", "exec"))
				settings.BackgroundWriters, settings.MaxBackgroundWriters = true, 1
				settings.MaxTags = 1
				settings.MaxTagChars = 10
				if limit == "UTF16" {
					settings.MaxTags = 2
					settings.MaxTagChars = 3
				}
				host := newTestAsyncHost(t)
				tool, err := newSubagentToolAsync(settings, withExecutors(t, readOnlyTool("read"), writeTool("exec")), nil, launcher, nil, manager, host)
				if err != nil {
					t.Fatal(err)
				}
				calls := launcher.count()
				output, meta := execToolTextMeta(t, tool, context.Background(), map[string]any{"task": "more", "resume": source}, tools.ExecutionContext{CallID: "resume", SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
				if !strings.HasPrefix(output, `{"error":"invalid_tags"`) || meta.Code != "invalid_tags" || meta.Status != tools.StatusInvalidInput {
					t.Fatalf("inherited refusal = %q (meta %+v)", output, meta)
				}
				if launcher.count() != calls || len(manager.list("s1")) != 1 || host.Manager().Counts("s1").Total != 0 {
					t.Fatal("invalid inheritance started work")
				}
				manager.mu.Lock()
				running, queued := manager.running, manager.queued
				manager.mu.Unlock()
				manager.tree.mu.Lock()
				writers := len(manager.tree.writers)
				manager.tree.mu.Unlock()
				if running != 0 || queued != 0 || writers != 0 {
					t.Fatalf("reservation leak: %d %d %d", running, queued, writers)
				}
				for _, tags := range [][]any{{"ok"}, {}, {" "}} {
					output, meta = execToolTextMeta(t, tool, context.Background(), map[string]any{"task": "more", "resume": source, "tags": tags, "block_ms": int64(5000)}, tools.ExecutionContext{CallID: "resume", SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
					if !strings.HasSuffix(output, "\nthe answer") || !meta.OK {
						t.Fatalf("replacement/clear refused = %q (meta %+v)", output, meta)
					}
				}
				if got := manager.byID(source).view().tags; !reflect.DeepEqual(got, []string{"😀😀", "other"}) {
					t.Fatalf("source = %v", got)
				}
			})
		}
	}
}

func TestSubagentLocalTagsCopies(t *testing.T) {
	manager := NewSubagentManager()
	defer manager.Close()
	tags := []string{"owned"}
	run, err := manager.start(subagentStart{tags: tags, launcher: blockedLauncher(make(chan struct{}), nil), request: SubagentRequest{Agent: agentNamed("explore")}, admission: runAdmission{limit: 1}, keep: 10, resultMax: 1024})
	if err != nil {
		t.Fatal(err)
	}
	tags[0] = "spec mutated"
	if got := run.view().tags; !reflect.DeepEqual(got, []string{"owned"}) {
		t.Fatalf("spec alias: %v", got)
	}
	view := run.view()
	view.tags[0] = "view mutated"
	manifest := run.manifest()
	manifest.Tags[0] = "manifest mutated"
	if got := run.view().tags; !reflect.DeepEqual(got, []string{"owned"}) {
		t.Fatalf("projection alias: %v", got)
	}
	manifest = run.manifest()
	restored := restoredSubagentRun(manifest, nil)
	manifest.Tags[0] = "restore mutated"
	if got := restored.view().tags; !reflect.DeepEqual(got, []string{"owned"}) {
		t.Fatalf("restore alias: %v", got)
	}
	view = run.view()
	information := withTranscript(nil, view)
	for _, item := range information {
		if item.Key == "tags" {
			item.Value.([]string)[0] = "information mutated"
		}
	}
	if view.tags[0] != "owned" || run.view().tags[0] != "owned" {
		t.Fatal("information alias")
	}
	s := &subagentTool{settings: sessionfs.NativeSubagentSettings{MaxTags: 2, MaxTagChars: 10}}
	inherited, ok := s.effectiveTags(map[string]any{}, view.tags)
	if !ok {
		t.Fatal("valid inheritance refused")
	}
	inherited[0] = "new run"
	if view.tags[0] != "owned" {
		t.Fatal("resume source alias")
	}
	host := newTestAsyncHost(t)
	host.attachSubagent(manager)
	handleTags := []string{"handle"}
	handle := newSubagentAsyncHandle(host, "s1", "explore", "task", nil, handleTags)
	handleTags[0] = "constructor mutated"
	if err := handle.begin("sub_12345678", "key", false); err != nil {
		t.Fatal(err)
	}
	defer handle.abort("sub_12345678", errors.New("test cleanup"))
	handle.tags[0] = "handle mutated after registration"
	entry, err := host.Manager().Status("s1", "sub_12345678")
	if err != nil || !reflect.DeepEqual(entry.Tags, []string{"handle"}) {
		t.Fatalf("handle copy = %+v %v", entry, err)
	}
}

func TestSubagentLocalTagsNoAsyncExternal(t *testing.T) {
	for _, external := range []bool{false, true} {
		t.Run(fmt.Sprint("external=", external), func(t *testing.T) {
			manager := NewSubagentManager()
			defer manager.Close()
			var host *AsyncHost
			if external {
				host = newTestAsyncHost(t)
			}
			tool, err := newSubagentToolAsync(localTagsSettings(agentNamed("explore")), withExecutors(t, readOnlyTool("read")), nil, &fakeLauncher{}, nil, manager, host)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			var observed *ExternalRun
			if external {
				ctx = WithExternalRun(ctx, func(run *ExternalRun) { observed = run })
			}
			out, meta := execToolTextMeta(t, tool, ctx, map[string]any{"task": "go", "tags": []any{" LOCAL "}}, tools.ExecutionContext{CallID: "call", SessionKey: "s1", ResultFormat: tools.ResultFormatV2})
			if !reflect.DeepEqual(meta.Tags, []string{"local"}) || !strings.HasSuffix(out, "\nfound it") || strings.Contains(out, "tags") {
				t.Fatalf("result = %q (meta %+v)", out, meta)
			}
			views := manager.list("s1")
			if len(views) != 1 || !reflect.DeepEqual(views[0].tags, []string{"local"}) || manager.byID(views[0].id).async != nil {
				t.Fatalf("run = %+v", views)
			}
			if host != nil && host.Manager().Counts("s1").Total != 0 {
				t.Fatal("external run registered a local handle")
			}
			if external && (observed == nil || !reflect.DeepEqual(observed.run.view().tags, []string{"local"})) {
				t.Fatal("external observer lost metadata")
			}
		})
	}
}

func TestSubagentLocalTagsNoParentInheritance(t *testing.T) {
	settings := localTagsSettings(agentWithTools("nester", "read", "subagent"), agentWithTools("reader", "read"))
	settings.MaxDepth = 3
	launcher := &fakeLauncher{run: func(ctx context.Context, r SubagentRequest) (SubagentResult, error) {
		if r.Agent.Name == "nester" {
			execution := r.Execution
			execution.ResultFormat = tools.ResultFormatV2
			out, err := r.Tools.ExecuteFunctionCall(ctx, subagentFunctionCall(`{"task":"fresh child","agent":"reader","block_ms":5000}`), execution)
			if err != nil || strings.Contains(string(out), "tags") || !strings.Contains(string(out), `{\"run\":\"sub_`) || !strings.Contains(string(out), "answer") {
				return SubagentResult{}, fmt.Errorf("nested: %s %v", out, err)
			}
		}
		return SubagentResult{Text: "answer"}, nil
	}}
	f := newSubagentAsyncFixtureV2(t, asyncmgr.DefaultConfig(), settings, launcher)
	out, meta := f.startMeta(t, "s1", map[string]any{"task": "parent", "agent": "nester", "tags": []any{"parent"}, "block_ms": int64(5000)})
	if !strings.HasPrefix(out, `{"run":"sub_`) || !strings.HasSuffix(out, "\nanswer") || !reflect.DeepEqual(meta.Tags, []string{"parent"}) {
		t.Fatalf("parent = %s (meta %+v)", out, meta)
	}
	views := f.manager.list("s1")
	if len(views) != 2 {
		t.Fatalf("runs = %+v", views)
	}
	for _, view := range views {
		if view.task == "fresh child" && len(view.tags) != 0 {
			t.Fatalf("parent tags inherited: %v", view.tags)
		}
	}
}

func TestSubagentLocalTagsTightAsyncOutput(t *testing.T) {
	config := asyncmgr.DefaultConfig()
	config.ResponseMaxBytes = config.SummaryMaxBytes + asyncmgr.EntryOverheadBytes
	settings := localTagsSettings(agentNamed("explore"))
	settings.MaxTagChars = 200
	release := make(chan struct{})
	f := newSubagentAsyncFixtureV2(t, config, settings, blockedLauncher(release, nil))
	tags := []any{"a" + strings.Repeat("\x00", 199), "b" + strings.Repeat("\x00", 199), "c" + strings.Repeat("\x00", 199)}
	out, outMeta := f.startMeta(t, "s1", map[string]any{"task": "go", "tags": tags, "block_ms": int64(0)})
	id := runIDOf(t, out)
	if len(outMeta.Tags) != len(tags) {
		t.Fatalf("ordinary run meta omitted tags: %+v", outMeta)
	}
	entry, err := f.host.Manager().Status("s1", id)
	if err != nil || len(entry.Tags) != 0 || !entry.Cut {
		t.Fatalf("tight status = %+v %v", entry, err)
	}
	list, err := f.host.Manager().List(asyncmgr.ListQuery{Owner: "s1", State: "all"})
	if err != nil || len(list.Items) != 1 || len(list.Items[0].Tags) != 0 || !list.Items[0].Cut {
		t.Fatalf("tight list = %+v %v", list, err)
	}
	close(release)
	run := f.manager.byID(id)
	<-run.done
	wait, err := f.host.Manager().Wait(context.Background(), "s1", []string{id}, 0)
	if err != nil || len(wait.Signals) != 1 || len(wait.Signals[0].Tags) != 0 || !wait.Signals[0].Cut {
		t.Fatalf("tight wait = %+v %v", wait, err)
	}
	if len(run.view().tags) != len(tags) || len(run.manifest().Tags) != len(tags) {
		t.Fatal("response cut changed persisted metadata")
	}
}
