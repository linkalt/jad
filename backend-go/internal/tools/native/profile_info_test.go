package native

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
)

func profileInfoTestSettings() sessionfs.ExtensionProfileInfoSettings {
	return sessionfs.ExtensionProfileInfoSettings{MaxEntries: 50, ScanMaxEntries: 2000, ResponseMaxBytes: 16384, AllowOtherSessions: true, AllowOtherProfiles: true, AllowChildren: true}
}

// profileInfoActions is the recording port with a configurable config and an own history that
// pages like sessionfs.ReadProfileHistory: newest first, entries strictly older than before.
type profileInfoActions struct {
	*fakeProfileActions
	config  sessionfs.ProfileConfig
	entries []sessionfs.ProfileHistoryEntry
}

func (a *profileInfoActions) ProfileConfig(ctx context.Context, ownerKey string, run sessionfs.ProfileRun) (sessionfs.ProfileConfig, error) {
	_, err := a.fakeProfileActions.ProfileConfig(ctx, ownerKey, run)
	return a.config, err
}

func (a *profileInfoActions) ProfileHistory(_ context.Context, ownerKey string, limit int, before string) (sessionfs.ProfileHistory, error) {
	a.calls = append(a.calls, "history "+strings.ReplaceAll(ownerKey, "\x00", " ")+" "+strconv.Itoa(limit)+" "+before)
	start := 0
	if before != "" {
		for index, entry := range a.entries {
			if entry.ID == before {
				start = index + 1
			}
		}
	}
	rest := a.entries[start:]
	page := sessionfs.ProfileHistory{Profile: "own", Entries: []sessionfs.ProfileHistoryEntry{}}
	if limit > 0 && len(rest) > limit {
		rest, page.More = rest[:limit], true
	}
	page.Entries = append(page.Entries, rest...)
	return page, a.failErr
}

type profileInfoFixture struct {
	list    *listFixture
	actions *profileInfoActions
	tool    tools.Tool
}

func newProfileInfoFixture(t *testing.T, settings sessionfs.ExtensionProfileInfoSettings) *profileInfoFixture {
	t.Helper()
	f := &profileInfoFixture{list: newListFixture(t), actions: &profileInfoActions{fakeProfileActions: &fakeProfileActions{}}}
	f.tool = f.build(t, settings)
	return f
}

func (f *profileInfoFixture) build(t *testing.T, settings sessionfs.ExtensionProfileInfoSettings) tools.Tool {
	t.Helper()
	tool, err := NewProfileInfoTool(settings, uniqueProfiles{f.list.profiles}, f.actions, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func (f *profileInfoFixture) call(t *testing.T, arguments string, execution tools.ExecutionContext) string {
	t.Helper()
	if execution.SessionKey == "" {
		execution.SessionKey = listCaller
	}
	return callTranscripts(t, f.tool, arguments, execution)
}

// decodeInfo reads a compact JSON success result.
func decodeInfo(t *testing.T, out string, into any) {
	t.Helper()
	if strings.Contains(out, "\n") || strings.Contains(out, "error_code") {
		t.Fatalf("not a compact JSON success result:\n%s", out)
	}
	if err := json.Unmarshal([]byte(out), into); err != nil {
		t.Fatalf("%v:\n%s", err, out)
	}
}

type infoPage struct {
	Items []struct {
		Path    string   `json:"path"`
		Own     bool     `json:"own"`
		Active  string   `json:"active"`
		Bytes   *int64   `json:"bytes"`
		Backup  bool     `json:"backup"`
		State   string   `json:"state"`
		ID      string   `json:"id"`
		At      string   `json:"at"`
		Action  string   `json:"action"`
		Changed []string `json:"changed"`
		Revert  string   `json:"reverted_to"`
	} `json:"items"`
	Cursor string `json:"cursor"`
	Hidden int    `json:"hidden"`
}

func (f *profileInfoFixture) page(t *testing.T, arguments string, execution tools.ExecutionContext) infoPage {
	t.Helper()
	var page infoPage
	decodeInfo(t, f.call(t, arguments, execution), &page)
	return page
}

func infoPaths(page infoPage) []string {
	var paths []string
	for _, item := range page.Items {
		paths = append(paths, item.Path)
	}
	return paths
}

func TestProfileInfoSummaryOfSelfIsCompactJSON(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	tokens := int64(7)
	f.actions.tokens = &tokens
	for _, arguments := range []string{`{}`, `{"path":"self"}`, `{"section":"summary"}`, `{"path":"profile:dev/coder"}`, `{"path":"profile:demo/dev/coder"}`} {
		f.actions.calls = nil
		out := f.call(t, arguments, tools.ExecutionContext{})
		if out != `{"path":"profile:demo/dev/coder","context_tokens":7}` || strings.Join(f.actions.calls, "|") != "info demo dev/coder" {
			t.Fatalf("%s = %s, calls %v", arguments, out, f.actions.calls)
		}
	}
}

func TestProfileInfoSummaryWithNoUsageIsNullNotZero(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	if out := f.call(t, `{}`, tools.ExecutionContext{}); out != `{"path":"profile:demo/dev/coder","context_tokens":null}` {
		t.Fatalf("no usage = %s", out)
	}
}

func TestProfileInfoSummaryOfAnotherProfileAndSession(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	tokens := int64(9)
	f.actions.tokens = &tokens
	if out := f.call(t, `{"path":"profile:dev/reviewer"}`, tools.ExecutionContext{}); out != `{"path":"profile:demo/dev/reviewer","context_tokens":9}` {
		t.Fatalf("other profile = %s", out)
	}
	f.actions.calls = nil
	if out := f.call(t, `{"path":"profile:elsewhere/dev/reviewer"}`, tools.ExecutionContext{}); out != `{"path":"profile:elsewhere/dev/reviewer","context_tokens":9}` || f.actions.calls[0] != "info elsewhere dev/reviewer" {
		t.Fatalf("other session = %s, calls %v", out, f.actions.calls)
	}
}

func TestProfileInfoOtherSessionAndProfileSwitches(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.AllowOtherSessions, settings.AllowOtherProfiles = false, false
	f := newProfileInfoFixture(t, settings)
	for arguments, code := range map[string]string{
		`{"path":"profile:elsewhere/dev/coder"}`:    "profile_session_denied",
		`{"path":"profile:dev/reviewer"}`:           "profile_profile_denied",
		`{"path":"session:elsewhere"}`:              "profile_session_denied",
		`{"path":"profile:elsewhere/dev/reviewer"}`: "profile_session_denied",
	} {
		if out := f.call(t, arguments, tools.ExecutionContext{}); !strings.Contains(out, code) || !strings.Contains(out, "tools.extension.profile_info.allow_other_") {
			t.Fatalf("%s = %s, want %s naming the new key", arguments, out, code)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a refused call reached the port: %v", f.actions.calls)
	}
	// Self needs neither switch, nor does the own session listing.
	if out := f.call(t, `{}`, tools.ExecutionContext{}); !strings.Contains(out, "profile:demo/dev/coder") {
		t.Fatalf("self with both switches off = %s", out)
	}
	if page := f.page(t, `{"path":"session"}`, tools.ExecutionContext{}); strings.Join(infoPaths(page), ",") != "profile:demo/dev/coder" {
		t.Fatalf("own session listing with allow_other_profiles off = %v", infoPaths(page))
	}
}

func TestProfileInfoReadPolicyDeniesAnotherProfilesSummary(t *testing.T) {
	settings := profileInfoTestSettings()
	f := newProfileInfoFixture(t, settings)
	reviewer := f.list.profiles.targets["demo|dev/reviewer"].Files.Messages
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(reviewer)}}}
	f.tool = f.build(t, settings)
	if out := f.call(t, `{"path":"profile:dev/reviewer"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_denied") || len(f.actions.calls) != 0 {
		t.Fatalf("denied transcript = %s, calls %v", out, f.actions.calls)
	}
	if out := f.call(t, `{"path":"profile:dev/coder"}`, tools.ExecutionContext{}); strings.Contains(out, "error_code") {
		t.Fatalf("an allowed transcript was refused: %s", out)
	}
}

func TestProfileInfoChildren(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	child := tools.ExecutionContext{AgentDepth: 1}
	if out := f.call(t, `{}`, child); !strings.Contains(out, `"context_tokens"`) {
		t.Fatalf("a child's summary with allow_children on = %s", out)
	}
	if out := f.call(t, `{"path":"session"}`, child); !strings.Contains(out, `"items"`) {
		t.Fatalf("a child's listing with allow_children on = %s", out)
	}
	f.actions.calls = nil
	cursor := encodeProfileInfoCursor(profileInfoHistoryCursor{Kind: "h", Before: "000001-aaaaaaaaaaaa"})
	for _, arguments := range []string{`{"section":"config"}`, `{"section":"effective"}`, `{"section":"history"}`, `{"path":"profile:dev/reviewer","section":"config"}`, `{"cursor":"` + cursor + `"}`} {
		if out := f.call(t, arguments, child); !strings.Contains(out, "profile_children_denied") {
			t.Fatalf("%s from a child = %s", arguments, out)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a refused child call reached the port: %v", f.actions.calls)
	}
	settings := profileInfoTestSettings()
	settings.AllowChildren = false
	f.tool = f.build(t, settings)
	for _, arguments := range []string{`{}`, `{"path":"session"}`, `{"section":"config"}`, `{"path":"remote:peer/profile:a/b/c"}`, `{"path":"agent:x"}`} {
		if out := f.call(t, arguments, child); !strings.Contains(out, "profile_children_denied") || !strings.Contains(out, "tools.extension.profile_info.allow_children") {
			t.Fatalf("%s from a child with allow_children off = %s", arguments, out)
		}
	}
	if out := f.call(t, `{}`, tools.ExecutionContext{}); strings.Contains(out, "error_code") {
		t.Fatalf("the top-level run was refused by allow_children: %s", out)
	}
}

func TestProfileInfoSelfWithoutACallerIsRefusedBeforeThePort(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	for _, key := range []string{"test", "demo\x00", "\x00dev/coder"} {
		for _, arguments := range []string{`{}`, `{"path":"self"}`, `{"section":"config"}`, `{"section":"history"}`} {
			if out := f.call(t, arguments, tools.ExecutionContext{SessionKey: key}); !strings.Contains(out, "profile_caller_unknown") {
				t.Fatalf("%s with key %q = %s", arguments, key, out)
			}
		}
	}
	if out := f.call(t, `{"path":"profile:dev/coder","section":"config"}`, tools.ExecutionContext{SessionKey: "test"}); !strings.Contains(out, "profile_config_self_only") {
		t.Fatalf("a profile path without a caller = %s", out)
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a refused call reached the port: %v", f.actions.calls)
	}
}

func TestProfileInfoPathsAndSections(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	for arguments, code := range map[string]string{
		`{"path":"bogus"}`:                                       "invalid_path",
		`{"path":"profile:solo"}`:                                "invalid_path",
		`{"path":"session:"}`:                                    "invalid_path",
		`{"path":"transcript:a/b"}`:                              "invalid_path",
		`{"path":"remote:peer/profile:a/b/c"}`:                   "remote_disabled",
		`{"path":"session","section":"summary"}`:                 "invalid_input",
		`{"path":"session:demo","section":"config"}`:             "invalid_input",
		`{"filters":["a"]}`:                                      "invalid_input",
		`{"path":"profile:dev/reviewer","filters":["a"]}`:        "invalid_input",
		`{"limit":3}`:                                            "invalid_input",
		`{"section":"config","limit":3}`:                         "invalid_input",
		`{"path":"profile:dev/reviewer","section":"config"}`:     "profile_config_self_only",
		`{"path":"profile:other/dev/coder","section":"history"}`: "profile_config_self_only",
		`{"path":"profile:dev/reviewer","section":"effective"}`:  "profile_config_self_only",
	} {
		if out := f.call(t, arguments, tools.ExecutionContext{}); !strings.Contains(out, "error_code: "+code+"\n") {
			t.Errorf("%s = %s, want %s", arguments, out, code)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("a refused call reached the port: %v", f.actions.calls)
	}
}

func TestProfileInfoWithoutPortsAnswersUnavailable(t *testing.T) {
	tool, err := NewProfileInfoTool(profileInfoTestSettings(), nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []string{`{}`, `{"section":"config"}`, `{"section":"effective"}`, `{"section":"history"}`} {
		if out := callTranscripts(t, tool, arguments, tools.ExecutionContext{SessionKey: listCaller}); !strings.Contains(out, "profile_unavailable") {
			t.Fatalf("%s without a port = %s", arguments, out)
		}
	}
	var listing infoPage
	decodeInfo(t, callTranscripts(t, tool, `{"path":"session"}`, tools.ExecutionContext{SessionKey: listCaller}), &listing)
	if len(listing.Items) != 0 {
		t.Fatalf("a listing without profiles shows %v", listing.Items)
	}
}

func TestProfileInfoListingNewestFirstAndItemShape(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	if err := os.WriteFile(filepath.Join(f.list.dir, "demo", "dev/reviewer", "messages.backup.jsonl"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range []string{`{"path":"session"}`, `{"path":"session:demo"}`} {
		page := f.page(t, arguments, tools.ExecutionContext{})
		if got := strings.Join(infoPaths(page), ","); got != "profile:demo/dev/coder,profile:demo/dev/reviewer,profile:demo/ops/never" {
			t.Fatalf("%s order = %s", arguments, got)
		}
		coder, reviewer, never := page.Items[0], page.Items[1], page.Items[2]
		if !coder.Own || coder.Active == "" || coder.Bytes == nil || *coder.Bytes != 19 || coder.Backup || coder.State != "" {
			t.Errorf("own profile item = %+v", coder)
		}
		if reviewer.Own || !reviewer.Backup {
			t.Errorf("reviewer item = %+v", reviewer)
		}
		if never.State != "no_transcript" || never.Active != "" || never.Bytes != nil {
			t.Errorf("never item = %+v", never)
		}
	}
}

// A listing item carries neither an absolute path nor context tokens, whatever hide_paths says.
func TestProfileInfoListingHasNoAbsolutePathsOrTokens(t *testing.T) {
	for _, hide := range []bool{false, true} {
		settings := profileInfoTestSettings()
		settings.HidePaths = hide
		f := newProfileInfoFixture(t, settings)
		out := f.call(t, `{"path":"session"}`, tools.ExecutionContext{})
		if strings.Contains(out, f.list.dir) || strings.Contains(out, "context_tokens") || strings.Contains(out, `"file"`) || strings.Contains(out, "messages.jsonl") {
			t.Fatalf("listing (hide_paths %v) shows a path or tokens:\n%s", hide, out)
		}
	}
}

func TestProfileInfoListingHonoursAllowOtherProfilesAndFilters(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.AllowOtherProfiles = false
	f := newProfileInfoFixture(t, settings)
	if got := infoPaths(f.page(t, `{"path":"session"}`, tools.ExecutionContext{})); strings.Join(got, ",") != "profile:demo/dev/coder" {
		t.Fatalf("only the caller's profile may be listed: %v", got)
	}
	f = newProfileInfoFixture(t, profileInfoTestSettings())
	if got := infoPaths(f.page(t, `{"path":"session","filters":["dev/*"]}`, tools.ExecutionContext{})); len(got) != 2 || strings.Contains(strings.Join(got, ","), "ops") {
		t.Fatalf("filter dev/*: %v", got)
	}
	if got := infoPaths(f.page(t, `{"path":"session","filters":["REVIEW","dev*"]}`, tools.ExecutionContext{})); strings.Join(got, ",") != "profile:demo/dev/reviewer" {
		t.Fatalf("filters REVIEW and dev* together: %v", got)
	}
}

func TestProfileInfoListingPagesWithACursorThatStandsAlone(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	first := f.page(t, `{"path":"session","limit":1}`, tools.ExecutionContext{})
	if len(first.Items) != 1 || first.Cursor == "" || first.Items[0].Path != "profile:demo/dev/coder" {
		t.Fatalf("first page = %+v", first)
	}
	second := f.page(t, `{"cursor":"`+first.Cursor+`","limit":1}`, tools.ExecutionContext{})
	if len(second.Items) != 1 || second.Items[0].Path != "profile:demo/dev/reviewer" || second.Cursor == "" {
		t.Fatalf("second page = %+v", second)
	}
	third := f.page(t, `{"cursor":"`+second.Cursor+`"}`, tools.ExecutionContext{})
	if len(third.Items) != 1 || third.Items[0].Path != "profile:demo/ops/never" || third.Cursor != "" {
		t.Fatalf("last page = %+v", third)
	}
	for _, extra := range []string{`"path":"session"`, `"section":"summary"`, `"filters":["a"]`, `"path":"self"`} {
		if out := f.call(t, `{"cursor":"`+first.Cursor+`",`+extra+`}`, tools.ExecutionContext{}); !strings.Contains(out, "invalid_input") {
			t.Fatalf("a cursor with %s = %s", extra, out)
		}
	}
}

// The cursor holds the filters of the call that gave it.
func TestProfileInfoListingCursorKeepsTheFilters(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	first := f.page(t, `{"path":"session","filters":["DEV/*"],"limit":1}`, tools.ExecutionContext{})
	second := f.page(t, `{"cursor":"`+first.Cursor+`","limit":1}`, tools.ExecutionContext{})
	if len(second.Items) != 1 || second.Items[0].Path != "profile:demo/dev/reviewer" || second.Cursor != "" {
		t.Fatalf("the continuation dropped the filters: %+v", second)
	}
}

// A cursor of another session is gated again by allow_other_sessions.
func TestProfileInfoListingCursorIsGatedAgain(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.list.addProfile(t, "elsewhere", "dev/a", "x\n", time.Minute)
	f.list.addProfile(t, "elsewhere", "dev/b", "x\n", time.Hour)
	first := f.page(t, `{"path":"session:elsewhere","limit":1}`, tools.ExecutionContext{})
	if first.Cursor == "" {
		t.Fatalf("no cursor: %+v", first)
	}
	settings := profileInfoTestSettings()
	settings.AllowOtherSessions = false
	f.tool = f.build(t, settings)
	if out := f.call(t, `{"cursor":"`+first.Cursor+`"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_session_denied") {
		t.Fatalf("a cursor of another session = %s", out)
	}
}

func TestProfileInfoInvalidCursors(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	encode := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	for _, cursor := range []string{"!!!", encode("not json"), encode(`{"k":"x"}`), encode(`{}`), encode(`{"k":"h","b":""}`), encode(`{"k":"h","b":5}`), encode(`{"k":"l","s":5}`)} {
		if out := f.call(t, `{"cursor":"`+cursor+`"}`, tools.ExecutionContext{}); !strings.Contains(out, "invalid_cursor") {
			t.Errorf("cursor %q = %s", cursor, out)
		}
	}
	if len(f.actions.calls) != 0 {
		t.Fatalf("an invalid cursor reached the port: %v", f.actions.calls)
	}
}

func TestProfileInfoListingTooManyAsksForFilters(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.ScanMaxEntries = 1
	f := newProfileInfoFixture(t, settings)
	if out := f.call(t, `{"path":"session"}`, tools.ExecutionContext{}); !strings.Contains(out, "too_many") || !strings.Contains(out, "tools.extension.profile_info.scan_max_entries") {
		t.Fatalf("too many:\n%s", out)
	}
}

func TestProfileInfoListingUnknownSessionIsNotFound(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	if out := f.call(t, `{"path":"session:unknown"}`, tools.ExecutionContext{}); !strings.Contains(out, "no_such_session") {
		t.Fatalf("unknown session:\n%s", out)
	}
}

func TestProfileInfoListingHidesADeniedTranscriptAndCountsIt(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	secret := f.list.addProfile(t, "demo", "dev/spy", "x\n", time.Minute)
	settings := profileInfoTestSettings()
	settings.Policy = sessionfs.NativePathPolicy{Paths: []sessionfs.NativePathRule{{Action: "deny", Path: filepath.Dir(secret)}}}
	f.tool = f.build(t, settings)
	page := f.page(t, `{"path":"session"}`, tools.ExecutionContext{})
	if strings.Contains(strings.Join(infoPaths(page), ","), "dev/spy") || page.Hidden != 1 {
		t.Fatalf("a denied profile must be hidden and counted: %+v", page)
	}
}

func TestProfileInfoListingLimitIsCappedByTheConfiguration(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.MaxEntries = 1
	f := newProfileInfoFixture(t, settings)
	page := f.page(t, `{"path":"session","limit":50}`, tools.ExecutionContext{})
	if len(page.Items) != 1 || page.Cursor == "" {
		t.Fatalf("cap: %+v", page)
	}
}

// A limit below one (the schema refuses it, a direct call may give it) still gives a page of one.
func TestProfileInfoLimitBelowOneIsOne(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.entries = historyEntries()
	for _, limit := range []string{"0", "-3"} {
		if page := f.page(t, `{"path":"session","limit":`+limit+`}`, tools.ExecutionContext{}); len(page.Items) != 1 || page.Cursor == "" {
			t.Fatalf("listing limit %s = %+v", limit, page)
		}
		if page := f.page(t, `{"section":"history","limit":`+limit+`}`, tools.ExecutionContext{}); len(page.Items) != 1 || page.Cursor == "" {
			t.Fatalf("history limit %s = %+v", limit, page)
		}
	}
}

func TestProfileInfoListingSymlinkedTranscriptIsNotFollowedOutsideItsFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	outside := filepath.Join(t.TempDir(), "secret.jsonl")
	if err := os.WriteFile(outside, []byte(strings.Repeat("s", 4096)), 0o644); err != nil {
		t.Fatal(err)
	}
	messages := filepath.Join(f.list.dir, "demo", "dev/reviewer", "messages.jsonl")
	_ = os.Remove(messages)
	if err := os.Symlink(outside, messages); err != nil {
		t.Fatal(err)
	}
	out := f.call(t, `{"path":"session"}`, tools.ExecutionContext{})
	if !strings.Contains(out, `"state":"unreadable"`) || strings.Contains(out, "4096") {
		t.Fatalf("symlink out of the folder:\n%s", out)
	}
}

func TestProfileInfoListingNeverWritesATranscript(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	messages := f.list.addProfile(t, "demo", "dev/partial", "{\"type\":\"message\"}\n{\"type\":\"mess", time.Minute)
	before, _ := os.ReadFile(messages)
	info, _ := os.Stat(messages)
	f.call(t, `{"path":"session"}`, tools.ExecutionContext{})
	after, _ := os.ReadFile(messages)
	later, _ := os.Stat(messages)
	if string(before) != string(after) || !info.ModTime().Equal(later.ModTime()) {
		t.Fatal("listing changed a transcript with a partial last line")
	}
}

func TestProfileInfoListingConcurrentCallsLeaveNoGoroutines(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	stop := make(chan struct{})
	go func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			messages := filepath.Join(f.list.dir, "demo", "dev/coder", "messages.jsonl")
			_ = os.WriteFile(messages+".tmp", []byte("x\n"), 0o644)
			_ = os.Rename(messages+".tmp", messages)
		}
	}()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if out := callTranscripts(t, f.tool, `{"path":"session"}`, tools.ExecutionContext{SessionKey: listCaller}); !strings.HasPrefix(out, `{"items":[`) {
					t.Errorf("call failed:\n%s", out)
					return
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if after := runtime.NumGoroutine(); after > before {
		t.Fatalf("goroutines: %d before, %d after", before, after)
	}
}

func TestProfileInfoListingCancelledCallStops(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := f.tool.ExecuteResult(ctx, map[string]any{"path": "session"}, tools.ExecutionContext{CallID: "c", SessionKey: listCaller})
	out := ""
	if err == nil {
		out, err = tools.Render(tools.ResultFormatV1, "c", result)
	}
	if err != nil || !strings.Contains(out, "profile_cancelled") {
		t.Fatalf("out = %s, err = %v", out, err)
	}
}

func sampleProfileConfig() sessionfs.ProfileConfig {
	return sessionfs.ProfileConfig{
		Profile:      "dev/coder",
		File:         "/work/profiles/dev/coder/profile.json",
		Revision:     "r7",
		Contents:     json.RawMessage("{\n  \"description\": \"a <b> & c\",\n  \"models\": [\"x\"]\n}"),
		Effective:    map[string]json.RawMessage{"model": json.RawMessage(`"global:fast"`), "max_tool_rounds": json.RawMessage(`40`), "sandbox": json.RawMessage(`{"mode":"x"}`)},
		SetBy:        map[string][]string{"model": {"profile"}, "max_tool_rounds": {"built-in"}, "sandbox.mode": {"global", "profile"}, "name": {"built-in", "workspace"}, "empty": {}},
		OwnDir:       "/work/own/coder",
		DataDir:      "/work/data/coder",
		DataWritable: true,
		DataAccess:   "writable in this run's sandbox",
		SelfEdit:     "on",
		Editable:     []string{"description", "models"},
		Documents:    []sessionfs.ProfileDocument{{Path: "notes.md", Size: 3, Revision: "d3"}},
		Toolsets:     []sessionfs.ProfileDocument{{Path: "dev/lean", Size: 9, Revision: "t1"}},
	}
}

func TestProfileInfoConfigShape(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.config = sampleProfileConfig()
	want := `{"revision":"r7","contents":{"description":"a <b> & c","models":["x"]},"documents":{"notes.md":"d3"},"models":{},"toolsets":{"dev/lean":"t1"},"self_edit":"on","editable":["description","models"]}`
	for _, arguments := range []string{`{"section":"config"}`, `{"path":"self","section":"config"}`, `{"path":"profile:demo/dev/coder","section":"config"}`, `{"path":"profile:dev/coder","section":"config"}`} {
		if out := f.call(t, arguments, tools.ExecutionContext{}); out != want {
			t.Fatalf("%s =\n%s\nwant\n%s", arguments, out, want)
		}
	}
	if f.actions.calls[0] != "config demo dev/coder" {
		t.Fatalf("calls = %v", f.actions.calls)
	}
	// Plan mode reads it too, and the run's facts reach the port unchanged.
	if out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{PlanMode: true}); out != want {
		t.Fatalf("config in plan mode = %s", out)
	}
}

func TestProfileInfoConfigWithoutAnOwnFolderHasNoInventories(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	config := sampleProfileConfig()
	config.OwnDir, config.Documents, config.Toolsets, config.Editable = "", nil, nil, nil
	f.actions.config = config
	if out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{}); strings.Contains(out, "documents") || strings.Contains(out, "models\":{") || !strings.Contains(out, `"editable":[]`) {
		t.Fatalf("config without an own folder = %s", out)
	}
}

func TestProfileInfoConfigReportsInventoryErrors(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	config := sampleProfileConfig()
	config.Documents, config.DocumentsError, config.ModelsError, config.ToolsetsError = nil, "no read", "no models", "no toolsets"
	f.actions.config = config
	out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{})
	for _, want := range []string{`"documents":{}`, `"documents_error":"no read"`, `"models_error":"no models"`, `"toolsets_error":"no toolsets"`} {
		if !strings.Contains(out, want) {
			t.Errorf("config misses %s:\n%s", want, out)
		}
	}
}

func TestProfileInfoConfigShowsNoAbsolutePath(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.config = sampleProfileConfig()
	out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{})
	if strings.Contains(out, "/work") || strings.Contains(out, "profile.json") || strings.Contains(out, "own_dir") {
		t.Fatalf("config shows a path:\n%s", out)
	}
}

func TestProfileInfoEffectiveHasASparseFrom(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.config = sampleProfileConfig()
	want := `{"settings":{"max_tool_rounds":40,"model":"global:fast","sandbox":{"mode":"x"}},"from":{"model":"profile","name":["built-in","workspace"],"sandbox.mode":["global","profile"]},"data_writable":true,"data_access":"writable in this run's sandbox","own_dir":"/work/own/coder","data_dir":"/work/data/coder"}`
	if out := f.call(t, `{"section":"effective"}`, tools.ExecutionContext{}); out != want {
		t.Fatalf("effective =\n%s\nwant\n%s", out, want)
	}
	settings := profileInfoTestSettings()
	settings.HidePaths = true
	f.tool = f.build(t, settings)
	out := f.call(t, `{"section":"effective"}`, tools.ExecutionContext{})
	if strings.Contains(out, "own_dir") || strings.Contains(out, "data_dir") || strings.Contains(out, "/work") {
		t.Fatalf("effective with hide_paths shows a path: %s", out)
	}
	config := sampleProfileConfig()
	config.Effective, config.SetBy, config.DataAccess = nil, nil, ""
	f.actions.config = config
	if out := f.call(t, `{"section":"effective"}`, tools.ExecutionContext{}); out != `{"settings":{},"from":{},"data_writable":true}` {
		t.Fatalf("empty effective = %s", out)
	}
}

func TestProfileInfoConfigFailureIsReported(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.failErr = os.ErrPermission
	for _, section := range []string{"config", "effective"} {
		if out := f.call(t, `{"section":"`+section+`"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_config_failed") {
			t.Fatalf("%s failure = %s", section, out)
		}
	}
	if out := f.call(t, `{"section":"history"}`, tools.ExecutionContext{}); !strings.Contains(out, "profile_history_failed") {
		t.Fatalf("history failure = %s", out)
	}
}

func TestProfileInfoTooLargeIsRefusedNotCut(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	config := sampleProfileConfig()
	config.Contents = json.RawMessage(`{"instructions":"` + strings.Repeat("x", 3000) + `"}`)
	f.actions.config = config
	full := f.call(t, `{"section":"config"}`, tools.ExecutionContext{})
	if !strings.Contains(full, strings.Repeat("x", 3000)) {
		t.Fatalf("the config is cut: %d bytes", len(full))
	}
	exact := profileInfoTestSettings()
	exact.ResponseMaxBytes = int64(len(full))
	f.tool = f.build(t, exact)
	if out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{}); out != full {
		t.Fatalf("a result of exactly response_max_bytes was refused: %.200s", out)
	}
	exact.ResponseMaxBytes = int64(len(full)) - 1
	f.tool = f.build(t, exact)
	out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{})
	for _, want := range []string{"too_large", "bytes", strconv.Itoa(len(full)), "response_max_bytes", strconv.Itoa(len(full) - 1), "/work/profiles/dev/coder/profile.json"} {
		if !strings.Contains(out, want) {
			t.Errorf("too_large misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "xxxx") {
		t.Fatalf("too_large carries content:\n%s", out)
	}
	exact.HidePaths = true
	f.tool = f.build(t, exact)
	if out := f.call(t, `{"section":"config"}`, tools.ExecutionContext{}); !strings.Contains(out, "too_large") || strings.Contains(out, "/work") {
		t.Fatalf("too_large with hide_paths:\n%s", out)
	}
	if out := f.call(t, `{"section":"effective"}`, tools.ExecutionContext{}); strings.Contains(out, "too_large") {
		t.Fatalf("a small effective is refused: %s", out)
	}
}

func TestProfileInfoTooLargePageSaysToLowerTheLimit(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.ResponseMaxBytes = 100
	f := newProfileInfoFixture(t, settings)
	if out := f.call(t, `{"path":"session"}`, tools.ExecutionContext{}); !strings.Contains(out, "too_large") || !strings.Contains(out, "lower limit") {
		t.Fatalf("too_large page = %s", out)
	}
}

func historyEntries() []sessionfs.ProfileHistoryEntry {
	return []sessionfs.ProfileHistoryEntry{
		{ID: "000003-cccccccccccc", Time: "2026-07-03T00:00:00Z", Action: "revert", RevertedTo: "000001-aaaaaaaaaaaa", ChangedKeys: []string{"description"}},
		{ID: "000002-bbbbbbbbbbbb", Time: "2026-07-02T00:00:00Z", Action: "edit", ChangedKeys: []string{"settings.max_tool_rounds"},
			Documents: []sessionfs.ProfileDocumentRecord{{Path: "notes.md", Change: "update"}}, Models: []sessionfs.ProfileDocumentRecord{{Path: "dev/m"}}, Toolsets: []sessionfs.ProfileDocumentRecord{{Path: "dev/lean"}}},
		{ID: "000001-aaaaaaaaaaaa", Time: "2026-07-01T00:00:00Z", Action: "edit", Documents: []sessionfs.ProfileDocumentRecord{{Path: "a/b.md"}}},
	}
}

func TestProfileInfoHistoryPagesWithACursor(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	f.actions.entries = historyEntries()
	first := f.page(t, `{"section":"history","limit":2}`, tools.ExecutionContext{})
	if len(first.Items) != 2 || first.Cursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	if item := first.Items[0]; item.ID != "000003-cccccccccccc" || item.At != "2026-07-03T00:00:00Z" || item.Action != "revert" || item.Revert != "000001-aaaaaaaaaaaa" || strings.Join(item.Changed, ",") != "description" {
		t.Fatalf("first item = %+v", item)
	}
	if got := strings.Join(first.Items[1].Changed, ","); got != "settings.max_tool_rounds,documents/notes.md,models/dev/m,toolsets/dev/lean" {
		t.Fatalf("changed = %s", got)
	}
	second := f.page(t, `{"cursor":"`+first.Cursor+`","limit":2}`, tools.ExecutionContext{})
	if len(second.Items) != 1 || second.Items[0].ID != "000001-aaaaaaaaaaaa" || second.Cursor != "" || strings.Join(second.Items[0].Changed, ",") != "documents/a/b.md" {
		t.Fatalf("second page = %+v", second)
	}
	if got := strings.Join(f.actions.calls, "|"); got != "history demo dev/coder 2 |history demo dev/coder 2 000002-bbbbbbbbbbbb" {
		t.Fatalf("port calls = %s", got)
	}
}

func TestProfileInfoHistoryLimitIsCappedAndEmptyIsAnEmptyList(t *testing.T) {
	settings := profileInfoTestSettings()
	settings.MaxEntries = 1
	f := newProfileInfoFixture(t, settings)
	if out := f.call(t, `{"section":"history"}`, tools.ExecutionContext{}); out != `{"items":[]}` {
		t.Fatalf("empty history = %s", out)
	}
	f.actions.entries = historyEntries()
	f.actions.calls = nil
	if page := f.page(t, `{"section":"history","limit":9}`, tools.ExecutionContext{}); len(page.Items) != 1 || page.Cursor == "" || f.actions.calls[0] != "history demo dev/coder 1 " {
		t.Fatalf("capped history = %+v, calls %v", page, f.actions.calls)
	}
	f.actions.entries = []sessionfs.ProfileHistoryEntry{{ID: "000001-aaaaaaaaaaaa", Time: "t", Action: "edit"}}
	if out := f.call(t, `{"section":"history"}`, tools.ExecutionContext{}); !strings.Contains(out, `"changed":[]`) {
		t.Fatalf("an entry without changes = %s", out)
	}
}

func TestProfileInfoSchemaValidates(t *testing.T) {
	f := newProfileInfoFixture(t, profileInfoTestSettings())
	valid := []string{`{}`, `{"path":"self"}`, `{"path":"session","filters":["a"],"limit":2}`, `{"section":"history","limit":1}`, `{"cursor":"abc"}`, `{"path":"agent:x","section":"effective"}`}
	invalid := []string{`{"path":""}`, `{"section":"all"}`, `{"limit":0}`, `{"cursor":""}`, `{"action":"info"}`, `{"filters":"a"}`}
	for _, arguments := range valid {
		if issues, err := f.tool.Validator.Validate([]byte(arguments)); err != nil || len(issues) != 0 {
			t.Errorf("%s refused: %v %v", arguments, issues, err)
		}
	}
	for _, arguments := range invalid {
		if issues, err := f.tool.Validator.Validate([]byte(arguments)); err == nil && len(issues) == 0 {
			t.Errorf("%s accepted", arguments)
		}
	}
	if !f.tool.ReadOnly || f.tool.Definition.ID != "extension.profile_info" || f.tool.Definition.Source != "extension" || f.tool.Definition.Name != "profile_info" || string(f.tool.ExampleOperation) != `{}` {
		t.Fatalf("tool = %+v", f.tool)
	}
}
