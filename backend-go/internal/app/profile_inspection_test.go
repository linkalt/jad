package app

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

	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/tools"
	"jad/backend-go/internal/tools/native"
	"jad/backend-go/internal/webui"
)

// inspectionGuard is a transcript rule for an inspection that records the paths it judged and
// denies those in deny.
type inspectionGuard struct {
	judged []string
	deny   map[string]bool
}

func (g *inspectionGuard) denied(path string) bool {
	g.judged = append(g.judged, path)
	return g.deny[path]
}

func inspect(m profileMessenger, owner, address string, guard *inspectionGuard) (native.ProfileInspection, error) {
	return m.InspectProfile(context.Background(), native.ProfileInspectionRequest{
		Execution:        tools.ExecutionContext{SessionKey: owner},
		Address:          address,
		TranscriptDenied: guard.denied,
	})
}

// boundConfig is the configuration profileInfoTarget binds for owner and address.
func boundConfig(t *testing.T, m profileMessenger, owner, address string) sessionfs.SessionConfig {
	t.Helper()
	target, err := m.profileInfoTarget(owner, address)
	if err != nil {
		t.Fatal(err)
	}
	return target.Config
}

// refuseUsageReads fails the test on any record read of a transcript.
func refuseUsageReads(t *testing.T) {
	t.Helper()
	installUsageRecordsRead(t, func(path string, _, _ int64, _ func(int64, []byte) error) (int64, error) {
		t.Errorf("the transcript %s was read", path)
		return 0, errors.New("read refused")
	})
}

func inspectionClass(err error) (string, string, bool) {
	var failure *native.ProfileInspectionError
	if errors.As(err, &failure) {
		return failure.Class, failure.Reason, true
	}
	return "", "", false
}

// requireNoMarker fails when text has any of the markers.
func requireNoMarker(t *testing.T, what, text string, markers ...string) {
	t.Helper()
	for _, marker := range markers {
		if marker != "" && strings.Contains(text, marker) {
			t.Errorf("%s shows %q: %s", what, marker, text)
		}
	}
}

// The caller's own profile shows the paths, usage, stored file and own-file revisions of exactly
// the configuration bound for it: by every form of its address, with the CAS revision of the
// file's original bytes, and nothing created for a file that is not there.
func TestInspectProfileShowsTheCallersOwnDetail(t *testing.T) {
	stored := "{\n  \"models\": [\"openai/default\"],\n  \"model_default\": \"openai/default\",\n  \"toolset\": \"coding/none\"\n}\n"
	w := startMessageWorkspaces(t, messageWorkspaceOptions{aProfile: stored})
	m := w.messenger()
	config := boundConfig(t, m, ownerA, "")
	profileFile := filepath.Join(w.a, ".jad", "profiles", "dev", "base.json")
	if config.ProfilePath != profileFile || filepath.Dir(config.MessagesPath) != config.ProfileStateDir || filepath.Base(config.MessagesPath) != "messages.jsonl" {
		t.Fatalf("the fixture binds %s, %s, %s", config.ProfilePath, config.MessagesPath, config.ProfileStateDir)
	}
	writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n"+usageReaderSecond+"\n")
	document := []byte("notes of dev/base\n")
	writeWorkspaceTestFile(t, filepath.Join(config.ProfileOwnDir, "documents", "notes.md"), string(document))
	before := profileFilesTree(t, config)

	want := native.ProfileInspection{Workspace: "a", Session: "s1", Profile: "dev/base", Detail: &native.ProfileDetail{
		StateDir:       config.ProfileStateDir,
		Messages:       config.MessagesPath,
		MessagesBackup: filepath.Join(config.ProfileStateDir, "messages.backup.jsonl"),
		ProfilePath:    profileFile,
		CurrentUsage:   &webui.TokenUsage{InputTokens: ptr[int64](250), OutputTokens: ptr[int64](3), TotalTokens: ptr[int64](253)},
		TotalUsage:     &webui.TokenUsage{InputTokens: ptr[int64](350), OutputTokens: ptr[int64](10), TotalTokens: ptr[int64](360), CachedInputTokens: ptr[int64](40)},
		ConfigRevision: sessionfs.CatalogETag([]byte(stored)),
		Config:         json.RawMessage(strings.TrimSpace(stored)),
		Documents:      &native.ProfileFileRevisions{Revisions: map[string]string{"notes.md": sessionfs.CatalogETag(document)}},
		Models:         &native.ProfileFileRevisions{Revisions: map[string]string{}},
		Toolsets:       &native.ProfileFileRevisions{Revisions: map[string]string{}},
	}}
	for _, address := range []string{"", "dev/base", "s1/dev/base", "a/s1/dev/base", "local:a/s1/dev/base"} {
		guard := &inspectionGuard{}
		got, err := inspect(m, ownerA, address, guard)
		if err != nil {
			t.Errorf("%q: %v", address, err)
			continue
		}
		if !reflect.DeepEqual(got, want) {
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(want)
			t.Errorf("%q:\n got %s\nwant %s", address, gotJSON, wantJSON)
		}
		if !reflect.DeepEqual(guard.judged, []string{config.MessagesPath}) {
			t.Errorf("%q: the guard judged %v, want the loaded transcript", address, guard.judged)
		}
	}
	// The revision is that of the stored bytes, which an edit compares, not of a compacted view.
	compact, _ := json.Marshal(json.RawMessage(stored))
	if want.Detail.ConfigRevision == sessionfs.CatalogETag(compact) {
		t.Fatal("the fixture's stored bytes are already compact")
	}
	if _, err := os.Stat(want.Detail.MessagesBackup); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the backup %s: %v, want absent", want.Detail.MessagesBackup, err)
	}
	if after := profileFilesTree(t, config); !reflect.DeepEqual(after, before) {
		t.Errorf("the inspection changed the profile's files:\nbefore %v\n after %v", before, after)
	}
}

// A profile that never ran has no usage and no transcript, and its inspection creates none.
func TestInspectProfileOfAProfileThatNeverRan(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	got, err := inspect(m, ownerA, "", &inspectionGuard{})
	if err != nil {
		t.Fatal(err)
	}
	detail := got.Detail
	if detail == nil || detail.CurrentUsage != nil || detail.TotalUsage != nil || detail.HistoryPartial || detail.Messages == "" || detail.MessagesBackup == "" {
		t.Fatalf("a profile that never ran: %+v", detail)
	}
	if _, err := os.Stat(detail.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the state folder %s: %v, want absent", detail.StateDir, err)
	}
	// A response without metrics is unknown, a real zero is known.
	writeTranscript(t, boundConfig(t, m, ownerA, ""), usageReaderUser+"\n"+usageReaderNoMetrics+"\n")
	if got, err = inspect(m, ownerA, "", &inspectionGuard{}); err != nil || got.Detail.CurrentUsage != nil || got.Detail.TotalUsage != nil {
		t.Fatalf("a response without metrics: %+v, %v", got.Detail, err)
	}
	appendTranscript(t, boundConfig(t, m, ownerA, ""), usageReaderRealZero+"\n")
	zero := &webui.TokenUsage{InputTokens: ptr[int64](0), OutputTokens: ptr[int64](0), TotalTokens: ptr[int64](0)}
	if got, err = inspect(m, ownerA, "", &inspectionGuard{}); err != nil || !reflect.DeepEqual(got.Detail.CurrentUsage, zero) || !reflect.DeepEqual(got.Detail.TotalUsage, zero) {
		t.Fatalf("a real zero: %+v, %v", got.Detail, err)
	}
}

// Another profile, the same session and profile in another workspace among them, shows only its
// identity and the input tokens of its last completed response: no path, usage total or file.
func TestInspectProfileRestrictsAnotherProfile(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	other := boundConfig(t, m, ownerA, "local:b/s1/dev/base")
	writeTranscript(t, other, usageReaderUser+"\n"+usageReaderFirst+"\n"+usageReaderSecond+"\n")
	own := boundConfig(t, m, ownerA, "")
	writeTranscript(t, own, usageReaderUser+"\n"+usageReaderFirst+"\n")
	cases := []struct {
		owner, address string
		want           native.ProfileInspection
	}{
		{ownerA, "local:b/s1/dev/base", native.ProfileInspection{Workspace: "b", Session: "s1", Profile: "dev/base", ContextTokens: ptr[int64](250)}},
		{ownerA, "b/s1/dev/base", native.ProfileInspection{Workspace: "b", Session: "s1", Profile: "dev/base", ContextTokens: ptr[int64](250)}},
		{ownerA, "b/s1/review/reviewer", native.ProfileInspection{Workspace: "b", Session: "s1", Profile: "review/reviewer"}},
		{accessPeer, "review/reviewer", native.ProfileInspection{Workspace: "b", Session: "s1", Profile: "review/reviewer"}},
		{accessPeer, "local:a/s1/dev/base", native.ProfileInspection{Workspace: "a", Session: "s1", Profile: "dev/base", ContextTokens: ptr[int64](100)}},
	}
	for _, c := range cases {
		guard := &inspectionGuard{}
		got, err := inspect(m, c.owner, c.address, guard)
		if err != nil {
			t.Errorf("%q from %q: %v", c.address, c.owner, err)
			continue
		}
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%q from %q:\n got %+v\nwant %+v", c.address, c.owner, got, c.want)
		}
		if len(guard.judged) != 1 || filepath.Base(guard.judged[0]) != "messages.jsonl" {
			t.Errorf("%q from %q: the guard judged %v", c.address, c.owner, guard.judged)
		}
		text, _ := json.Marshal(got)
		requireNoMarker(t, c.address, string(text), w.a, w.b, ".jad", "messages", "models", "revision")
	}
	// A hidden path setting refuses only the caller's own detail: another profile shows no path.
	hidden := native.ProfileInspectionRequest{Execution: tools.ExecutionContext{SessionKey: ownerA}, Address: "local:b/s1/dev/base", HidePaths: true, TranscriptDenied: (&inspectionGuard{}).denied}
	if got, err := m.InspectProfile(context.Background(), hidden); err != nil || got.Detail != nil || got.ContextTokens == nil || *got.ContextTokens != 250 {
		t.Errorf("another profile with paths hidden: %+v, %v", got, err)
	}
}

// Nothing of a target is read before every gate passed: no transcript rules, a child, a caller
// that is no caller, a refused target, a denied transcript and hidden paths fail with their class
// and no usage read; a transcript denied is judged on the loaded path.
func TestInspectProfileReadsNothingBeforeItsGates(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bReviewer: reviewerWith(`,"access":"none"`)})
	m := w.messenger()
	own := boundConfig(t, m, ownerA, "")
	other := boundConfig(t, m, ownerA, "local:b/s1/dev/base")
	for _, config := range []sessionfs.SessionConfig{own, other} {
		writeTranscript(t, config, usageReaderUser+"\n"+usageReaderFirst+"\n")
	}
	refuseUsageReads(t)
	ctx := context.Background()

	if _, err := m.InspectProfile(ctx, native.ProfileInspectionRequest{Execution: tools.ExecutionContext{SessionKey: ownerA}}); !hasClass(err, native.ProfileInspectionUnavailable) {
		t.Errorf("no transcript rules: %v", err)
	}
	for _, address := range []string{"", "local:b/s1/dev/base"} {
		guard := &inspectionGuard{}
		child := native.ProfileInspectionRequest{Execution: tools.ExecutionContext{SessionKey: ownerA, AgentDepth: 1}, Address: address, TranscriptDenied: guard.denied}
		if _, err := m.InspectProfile(ctx, child); !hasClass(err, native.ProfileInspectionChildDenied) || len(guard.judged) != 0 {
			t.Errorf("a child, %q: %v (judged %v)", address, err, guard.judged)
		}
	}
	guard := &inspectionGuard{}
	if _, err := inspect(m, remoteTranscriptCaller, "local:b/s1/dev/base", guard); !hasClass(err, native.ProfileInspectionNoCaller) || len(guard.judged) != 0 {
		t.Errorf("the remote reader: %v (judged %v)", err, guard.judged)
	}
	if _, err := inspect(m, accessNeighbour, "s1/review/reviewer", guard); err == nil || len(guard.judged) != 0 {
		t.Errorf("a refusing target: %v (judged %v)", err, guard.judged)
	} else if by, denied := deniedBy(err); !denied || by != "profile" || err.Error() != (&native.ProfileDeniedError{By: "profile", Action: accessActionRead}).Error() {
		t.Errorf("a refusing target: %v, want only who refused", err)
	}
	for address, config := range map[string]sessionfs.SessionConfig{"local:a/s1/dev/base": own, "local:b/s1/dev/base": other} {
		guard := &inspectionGuard{deny: map[string]bool{config.MessagesPath: true}}
		if _, err := inspect(m, ownerA, address, guard); !hasClass(err, native.ProfileInspectionTranscriptDenied) || !reflect.DeepEqual(guard.judged, []string{config.MessagesPath}) {
			t.Errorf("%q with its transcript denied: %v (judged %v)", address, err, guard.judged)
		}
	}
	hidden := native.ProfileInspectionRequest{Execution: tools.ExecutionContext{SessionKey: ownerA}, HidePaths: true, TranscriptDenied: (&inspectionGuard{}).denied}
	if got, err := m.InspectProfile(ctx, hidden); !hasClass(err, native.ProfileInspectionPathsHidden) || got.Detail != nil {
		t.Errorf("the own detail with paths hidden: %+v, %v", got, err)
	} else {
		requireNoMarker(t, "paths hidden", err.Error(), w.a, w.b, "/")
	}
}

func hasClass(err error, class string) bool {
	got, reason, ok := inspectionClass(err)
	return ok && got == class && reason == ""
}

// A failed binding has no proven owner, and another profile's failure is not the caller's: both
// answer their class alone, with no path, file or diagnostic of any profile, whatever the
// address spells (the caller's own profile ID in another workspace among them).
func TestInspectProfileFailuresTellOnlyTheirClass(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{bToolset: "coding/ghost"})
	m := w.messenger()
	cases := []struct{ owner, address, class string }{
		{"", "", native.ProfileInspectionNoCaller},
		{"a:ghost\x00dev/base", "local:b/s1/review/reviewer", native.ProfileInspectionNoCaller},
		{"a:s1\x00base", "", native.ProfileInspectionNoCaller},
		{ownerA, "remote:peer/s1/dev/base", native.ProfileInspectionInvalidAddress},
		{ownerA, "self", native.ProfileInspectionInvalidAddress},
		{ownerA, "s1/dev/ghost", native.ProfileInspectionUnknown},
		{ownerA, "c/s1/dev/base", native.ProfileInspectionUnknown},
		{ownerA, "b/ghost/dev/base", native.ProfileInspectionUnknown},
	}
	// b's dev/base, the caller's profile ID in another workspace, does not load.
	sameName := []string{"local:b/s1/dev/base", "b/s1/dev/base"}
	for _, address := range sameName {
		cases = append(cases, struct{ owner, address, class string }{ownerA, address, ""})
	}
	for _, c := range cases {
		_, err := inspect(m, c.owner, c.address, &inspectionGuard{})
		class, reason, ok := inspectionClass(err)
		if !ok || reason != "" || c.class != "" && class != c.class {
			t.Errorf("%q from %q: %v, want class %q alone", c.address, c.owner, err, c.class)
			continue
		}
		requireNoMarker(t, c.address, err.Error(), w.a, w.b, "/", "ghost", "toolset", "json")
	}

	unlisted := startMessageWorkspaces(t, messageWorkspaceOptions{unlistedB: true})
	if _, err := inspect(unlisted.messenger(), ownerA, "local:b/s1/dev/base", &inspectionGuard{}); err == nil {
		t.Error("a workspace that is not listed is inspected")
	} else if _, reason, ok := inspectionClass(err); !ok || reason != "" {
		t.Errorf("a workspace that is not listed: %v", err)
	} else {
		requireNoMarker(t, "unlisted", err.Error(), unlisted.a, unlisted.b, "/")
	}

	service, _ := ownToolsetWorkspace(t, t.TempDir(), &recordingProvider{}, `{}`, `{"based_on":"global:coding/full","set":{"native":{"async":{"max_handles":9}}}}`)
	broken := profileMessenger{resolver: service.resolver}
	for _, owner := range []string{"s1\x00dev/other", "s1\x00dev/coder"} {
		if _, err := inspect(broken, owner, "dev/coder", &inspectionGuard{}); !hasClass(err, native.ProfileInspectionUnavailable) {
			t.Errorf("a profile whose own toolset does not load, from %q: %v", owner, err)
		}
	}
}

// A usage read that fails tells its cause to the caller's own profile only; another profile's
// failure is its class.
func TestInspectProfileUsageFailureTellsOnlyTheOwnCause(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	corrupt := usageReaderUser + "\n{not json\n"
	writeTranscript(t, boundConfig(t, m, ownerA, ""), corrupt)
	writeTranscript(t, boundConfig(t, m, ownerA, "local:b/s1/dev/base"), corrupt)
	if _, err := inspect(m, ownerA, "local:b/s1/dev/base", &inspectionGuard{}); !hasClass(err, native.ProfileInspectionUnavailable) {
		t.Errorf("another profile's corrupt transcript: %v", err)
	} else {
		requireNoMarker(t, "another profile", err.Error(), w.a, w.b, "/", "json")
	}
	if _, err := inspect(m, ownerA, "", &inspectionGuard{}); err == nil {
		t.Error("the own corrupt transcript is inspected")
	} else if class, reason, _ := inspectionClass(err); class != native.ProfileInspectionUnavailable || reason == "" {
		t.Errorf("the own corrupt transcript: %v, want its cause", err)
	}
}

// Own files that cannot be listed are unavailable, not an empty folder; the other kinds are still
// listed.
func TestInspectProfileMarksAnUnlistableOwnFolder(t *testing.T) {
	w := startMessageWorkspaces(t, messageWorkspaceOptions{})
	m := w.messenger()
	config := boundConfig(t, m, ownerA, "")
	locked := filepath.Join(config.ProfileOwnDir, "documents", "locked.md")
	writeWorkspaceTestFile(t, locked, "secret")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o600) })
	if _, err := os.ReadFile(locked); err == nil {
		t.Skip("the file is readable without permission (root)")
	}
	got, err := inspect(m, ownerA, "", &inspectionGuard{})
	if err != nil {
		t.Fatal(err)
	}
	detail := got.Detail
	if detail.Documents == nil || !detail.Documents.Unavailable || detail.Documents.Revisions != nil {
		t.Errorf("unlistable documents: %+v", detail.Documents)
	}
	if detail.Models == nil || detail.Models.Unavailable || detail.Models.Revisions == nil {
		t.Errorf("models: %+v", detail.Models)
	}
	if text := fmt.Sprintf("%+v", *detail.Documents); strings.Contains(text, "locked") {
		t.Errorf("the failure is kept: %s", text)
	}
}
