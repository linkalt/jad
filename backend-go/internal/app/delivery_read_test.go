package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// The canonical reads (snapshot, cursor pages, history block, both full-message lookups)
// project the stored delivery fact onto the assistant rows of the exact run turn. These tests
// write the facts through the real bound-runner path and read them back through the real
// routes of a resolver.

func deliveryUserLine(text string) string {
	return `{"type":"message","role":"user","content":[{"type":"input_text","text":"` + text + `"}]}`
}

func deliveryResponseLine(session, step int, id, turnID, output string) string {
	meta := ""
	if turnID != "" {
		meta = `,"__agent_meta":{"ui":{"version":1,"turn_id":"` + turnID + `"}}`
	}
	return `{"type":"response.completed","session_turn":` + strconv.Itoa(session) + `,"session_step":` + strconv.Itoa(step) + `,"response":{"id":"` + id + `","status":"completed","output":[` + output + `]}` + meta + `}`
}

func deliveryText(text string) string {
	return `{"type":"message","content":[{"type":"output_text","text":"` + text + `"}]}`
}

// Four turns: delivered a and b, c without a record, and a grouped row whose responses name
// two different run turns (so it has no single identity).
func deliveryTranscript() string {
	call := `{"type":"function_call","call_id":"call-1","name":"exec","arguments":"{}"}`
	return strings.Join([]string{
		deliveryUserLine("q1"),
		deliveryResponseLine(1, 1, "resp-a", "web-a", deliveryText("answer a")),
		deliveryUserLine("q2"),
		deliveryResponseLine(2, 1, "resp-b", "web-b", deliveryText("answer b")),
		deliveryUserLine("q3"),
		deliveryResponseLine(3, 1, "resp-c", "web-c", deliveryText("answer c")),
		deliveryUserLine("q4"),
		deliveryResponseLine(4, 1, "resp-m1", "web-m1", call),
		`{"type":"function_call_output","call_id":"call-1","output":"ok"}`,
		deliveryResponseLine(4, 2, "resp-m2", "web-m2", deliveryText("answer mixed")),
	}, "\n") + "\n"
}

type deliveryFixture struct {
	resolver *Resolver
	location sessionfs.Location
	config   sessionfs.SessionConfig
	roots    []sessionfs.Root
}

func newDeliveryFixture(t *testing.T) *deliveryFixture {
	t.Helper()
	resolver, location, config := newRunErrorSnapshotFixture(t)
	if err := os.WriteFile(config.MessagesPath, []byte(deliveryTranscript()), 0o600); err != nil {
		t.Fatal(err)
	}
	return &deliveryFixture{resolver: resolver, location: location, config: config, roots: resolver.currentRoots()}
}

// publish writes the delivery fact of turnID through the bound runner of resolver, the one
// production writer.
func (f *deliveryFixture) publish(t *testing.T, resolver *Resolver, turnID string, at time.Time) transcript.DeliveryResult {
	t.Helper()
	config := f.config
	config.Persistence.Meta.UIHints = true
	shared, release, err := resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: resolver, shared: shared, config: config, reference: f.location.Reference}
	result, err := runner.RecordDelivery(turnID, at)
	if err != nil {
		t.Fatalf("RecordDelivery(%s) = %v", turnID, err)
	}
	return result
}

// restarted is a resolver with no memory of this one: a new process over the same files.
func (f *deliveryFixture) restarted(t *testing.T) *Resolver {
	t.Helper()
	resolver, err := NewResolver(f.roots, map[string]string{}, CatalogConfig{SnapshotTurns: 24, MaxPageTurns: 50})
	if err != nil {
		t.Fatal(err)
	}
	return resolver
}

type deliverySnapshot struct {
	Messages []webui.Message `json:"messages"`
	Page     struct {
		NextBefore *int64 `json:"next_before"`
		HasMore    bool   `json:"has_more"`
	} `json:"page"`
	History *struct {
		ETag  *string `json:"etag"`
		Count int     `json:"count"`
	} `json:"history"`
}

func (f *deliveryFixture) snapshot(t *testing.T, resolver *Resolver, options httpapi.SnapshotOptions, inm string, runs httpapi.SessionRunProvider) (httpapi.CatalogResponse, deliverySnapshot) {
	t.Helper()
	response, err := resolver.ReadSessionSnapshot(context.Background(), f.location.Reference, "", options, inm, runs)
	if err != nil {
		t.Fatal(err)
	}
	var decoded deliverySnapshot
	if !response.NotModified {
		if err := json.Unmarshal(response.Body, &decoded); err != nil {
			t.Fatalf("decode snapshot: %v", err)
		}
	}
	return response, decoded
}

// deliveredByText maps the text of every assistant row to its deliveredAt ("" when absent).
func deliveredByText(messages []webui.Message) map[string]string {
	result := make(map[string]string)
	for _, message := range messages {
		if message.Sender == "assistant" {
			result[message.Text] = message.DeliveredAt
		}
	}
	return result
}

func formatted(at time.Time) string { return transcript.FormatDeliveredAt(at) }

var (
	deliveryTimeA = time.Date(2026, 5, 6, 7, 8, 9, 123456789, time.UTC)
	deliveryTimeB = time.Date(2026, 5, 6, 8, 9, 10, 987654321, time.UTC)
)

// The delivery time of exactly the turns that have a record reaches their rows; the rows of a
// turn without a record, the grouped row without a single identity and every user row get
// none. Nothing else of any message moves, and the transcript bytes stay as they were.
func TestSnapshotProjectsTheDeliveryOfTheExactTurnOnly(t *testing.T) {
	f := newDeliveryFixture(t)
	_, before := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	transcriptBefore, err := os.ReadFile(f.config.MessagesPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range deliveredByText(before.Messages) {
		if at != "" {
			t.Fatalf("a row had a delivery before any record: %+v", before.Messages)
		}
	}
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	f.publish(t, f.resolver, "web-b", deliveryTimeB)
	// The grouped row's two responses name different turns; both have a record, and still
	// the row is no single turn's, so it gets neither.
	f.publish(t, f.resolver, "web-m1", deliveryTimeA)
	f.publish(t, f.resolver, "web-m2", deliveryTimeB)

	_, after := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	want := map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB), "answer c": "", "answer mixed": ""}
	got := deliveredByText(after.Messages)
	for text, at := range want {
		if got[text] != at {
			t.Fatalf("delivery of %q = %q, want %q (all: %v)", text, got[text], at, got)
		}
	}
	for _, message := range after.Messages {
		if message.Sender != "assistant" && message.DeliveredAt != "" {
			t.Fatalf("a %s row carries a delivery: %+v", message.Sender, message)
		}
	}
	// Apart from the new member, the rows are what they were: status, timestamps, usage, ids.
	for index := range after.Messages {
		after.Messages[index].DeliveredAt = ""
	}
	if left, right := deliveryJSON(t, before.Messages), deliveryJSON(t, after.Messages); left != right {
		t.Fatalf("a delivery changed more than deliveredAt:\n%s\n%s", left, right)
	}
	transcriptAfter, err := os.ReadFile(f.config.MessagesPath)
	if err != nil || string(transcriptAfter) != string(transcriptBefore) {
		t.Fatalf("a delivery changed the transcript: %v", err)
	}
	// Only the written transcript has a revision entry, and a read adds none.
	if len(f.resolver.deliveries.revisions) != 1 {
		t.Fatalf("revisions = %v", f.resolver.deliveries.revisions)
	}
	other := f.restarted(t)
	f.snapshot(t, other, httpapi.SnapshotOptions{}, "", nil)
	if len(other.deliveries.revisions) != 0 {
		t.Fatalf("a read created revision state: %v", other.deliveries.revisions)
	}
}

func deliveryJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// The same rows read through a cursor page, a page that does not hold the last response, and
// through a resolver that never saw the writes (a restart) agree on the stored time.
func TestDeliveryIsProjectedOnPagesAndAfterARestart(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	f.publish(t, f.resolver, "web-b", deliveryTimeB)
	for name, resolver := range map[string]*Resolver{"same resolver": f.resolver, "restarted": f.restarted(t)} {
		// Current page: the last turn only.
		one := 1
		_, newest := f.snapshot(t, resolver, httpapi.SnapshotOptions{Turns: &one}, "", nil)
		if got := deliveredByText(newest.Messages); len(got) != 1 || got["answer mixed"] != "" {
			t.Fatalf("%s: newest page = %v", name, got)
		}
		// Walk older pages to the one holding turn b and the one holding turn a: neither holds
		// the last response of the transcript.
		seen := map[string]string{}
		cursor := newest.Page.NextBefore
		for pages := 0; cursor != nil && pages < 10; pages++ {
			_, page := f.snapshot(t, resolver, httpapi.SnapshotOptions{Before: cursor, Turns: &one}, "", nil)
			for text, at := range deliveredByText(page.Messages) {
				seen[text] = at
			}
			cursor = page.Page.NextBefore
		}
		if seen["answer a"] != formatted(deliveryTimeA) || seen["answer b"] != formatted(deliveryTimeB) || seen["answer c"] != "" {
			t.Fatalf("%s: older pages = %v", name, seen)
		}
	}
}

// Without the cursor the lookup searches the history block, with it the transcript turn; both
// show the fact for an attributable row.
func TestFullMessageLookupsCarryTheDelivery(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	_, snapshot := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	var assistant *webui.Message
	for index := range snapshot.Messages {
		if snapshot.Messages[index].Text == "answer a" {
			assistant = &snapshot.Messages[index]
		}
	}
	if assistant == nil {
		t.Fatalf("no row in %+v", snapshot.Messages)
	}
	// The first turn starts at the beginning of the transcript.
	cursor := ptr(int64(0))
	for name, resolver := range map[string]*Resolver{"same resolver": f.resolver, "restarted": f.restarted(t)} {
		raw, err := resolver.ReadSessionMessage(context.Background(), f.location.Reference, "", assistant.ID, cursor)
		if err != nil {
			t.Fatalf("%s: cursor lookup: %v", name, err)
		}
		var message webui.Message
		if err := json.Unmarshal(raw, &message); err != nil || message.DeliveredAt != formatted(deliveryTimeA) {
			t.Fatalf("%s: cursor lookup = %s (%v), want delivery %s", name, raw, err, formatted(deliveryTimeA))
		}
	}
}

// The history block is the backup's rows; the fact is looked up in the delivery directory of
// the main transcript they belong to, for the rows' own turn IDs.
func TestHistoryBlockAndItsMessageLookupCarryTheDelivery(t *testing.T) {
	f := newDeliveryFixture(t)
	backup := strings.Join([]string{
		deliveryUserLine("archived"),
		deliveryResponseLine(1, 1, "resp-h", "web-a", deliveryText("archived answer")),
		deliveryResponseLine(1, 2, "resp-h2", "web-nothing", deliveryText("archived other")),
	}, "\n") + "\n"
	config := f.config
	if config.BackupTurns <= 0 {
		t.Fatalf("fixture has no backup turns")
	}
	if err := os.WriteFile(config.MessagesBackupPath, []byte(backup), 0o600); err != nil {
		t.Fatal(err)
	}
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	for name, resolver := range map[string]*Resolver{"same resolver": f.resolver, "restarted": f.restarted(t)} {
		response, err := resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", "")
		if err != nil {
			t.Fatal(err)
		}
		var history struct {
			Messages []webui.Message `json:"messages"`
		}
		if err := json.Unmarshal(response.Body, &history); err != nil {
			t.Fatal(err)
		}
		got := deliveredByText(history.Messages)
		if got["archived answer"] != formatted(deliveryTimeA) {
			t.Fatalf("%s: history = %v", name, got)
		}
		var viaLookup *webui.Message
		for index := range history.Messages {
			if history.Messages[index].Text == "archived answer" {
				viaLookup = &history.Messages[index]
			}
		}
		if viaLookup == nil {
			t.Fatalf("%s: no archived row in %+v", name, history.Messages)
		}
		raw, err := resolver.ReadSessionMessage(context.Background(), f.location.Reference, "", viaLookup.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		var message webui.Message
		if err := json.Unmarshal(raw, &message); err != nil || message.DeliveredAt != formatted(deliveryTimeA) {
			t.Fatalf("%s: history lookup = %s (%v)", name, raw, err)
		}
	}
	// The backup itself is only read, never changed.
	after, err := os.ReadFile(config.MessagesBackupPath)
	if err != nil || string(after) != backup {
		t.Fatalf("backup changed: %v", err)
	}
}

// Only the captured summary of this profile that still names the exact turn as running holds
// its rows back, in this snapshot. Past turns, another profile's run and a finished run of the
// same turn do not suppress anything.
func TestSnapshotHoldsBackOnlyTheRunningTurnsOfThisProfile(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	f.publish(t, f.resolver, "web-b", deliveryTimeB)
	profile := f.config.Profile
	running := func(turn string) httpapi.SessionRunState {
		return httpapi.SessionRunState{TurnID: turn, Status: "running"}
	}
	for _, test := range []struct {
		name string
		runs httpapi.SessionRunSummaries
		want map[string]string
	}{
		{"no run", httpapi.SessionRunSummaries{}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB)}},
		{"default slot running b", httpapi.SessionRunSummaries{Default: ptr(running("web-b"))}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": ""}},
		{"profile entry running b", httpapi.SessionRunSummaries{ByProfile: map[string]httpapi.SessionRunState{profile: running("web-b")}}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": ""}},
		{"profile entry running a", httpapi.SessionRunSummaries{ByProfile: map[string]httpapi.SessionRunState{profile: running("web-a")}}, map[string]string{"answer a": "", "answer b": formatted(deliveryTimeB)}},
		{"unrelated running turn", httpapi.SessionRunSummaries{ByProfile: map[string]httpapi.SessionRunState{profile: running("web-other")}}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB)}},
		{"another profile running b", httpapi.SessionRunSummaries{ByProfile: map[string]httpapi.SessionRunState{"someone-else": running("web-b")}}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB)}},
		{"default slot already completed", httpapi.SessionRunSummaries{Default: &httpapi.SessionRunState{TurnID: "web-b", Status: "completed"}}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB)}},
		{"same turn already completed", httpapi.SessionRunSummaries{ByProfile: map[string]httpapi.SessionRunState{profile: {TurnID: "web-b", Status: "completed"}}}, map[string]string{"answer a": formatted(deliveryTimeA), "answer b": formatted(deliveryTimeB)}},
	} {
		_, snapshot := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", fixedCatalogRunProvider{summaries: test.runs})
		got := deliveredByText(snapshot.Messages)
		for text, at := range test.want {
			if got[text] != at {
				t.Fatalf("%s: delivery of %q = %q, want %q", test.name, text, got[text], at)
			}
		}
		// The held-back row keeps its content.
		if _, ok := got["answer b"]; !ok {
			t.Fatalf("%s: the row was dropped: %v", test.name, got)
		}
	}
}

func ptr[T any](value T) *T { return &value }

// A transcript at another path (another profile's or a fork's transcript) has its own
// delivery directory and inherits nothing, even for the same turn ID.
func TestDeliveryDoesNotCrossTranscripts(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	other := f.config
	other.MessagesPath = other.MessagesPath + ".fork"
	messages := []webui.Message{{Sender: "assistant", UI: &webui.MessageUI{TurnID: "web-a"}}}
	f.resolver.newDeliveryProjection(other, "").apply(messages)
	if messages[0].DeliveredAt != "" {
		t.Fatalf("a delivery crossed to another transcript: %+v", messages[0])
	}
	f.resolver.newDeliveryProjection(f.config, "").apply(messages)
	if messages[0].DeliveredAt != formatted(deliveryTimeA) {
		t.Fatalf("the transcript's own record was not found: %+v", messages[0])
	}
}

// Rows without an identity are never looked up: no UI, an empty turn ID, a user row, an
// invalid turn ID; and one turn is read once however many rows share it.
func TestDeliveryProjectionNeedsAnExactAssistantIdentity(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	messages := []webui.Message{
		{Sender: "assistant"},
		{Sender: "assistant", UI: &webui.MessageUI{}},
		{Sender: "user", UI: &webui.MessageUI{TurnID: "web-a"}},
		{Sender: "assistant", UI: &webui.MessageUI{TurnID: "../web-a"}},
		{Sender: "assistant", UI: &webui.MessageUI{TurnID: "web-a"}},
		{Sender: "assistant", UI: &webui.MessageUI{TurnID: "web-a"}},
	}
	projection := f.resolver.newDeliveryProjection(f.config, "")
	projection.apply(messages)
	for index, want := range []string{"", "", "", "", formatted(deliveryTimeA), formatted(deliveryTimeA)} {
		if messages[index].DeliveredAt != want {
			t.Fatalf("message %d delivery = %q, want %q", index, messages[index].DeliveredAt, want)
		}
	}
	if len(projection.looked) != 2 {
		t.Fatalf("looked up %v, want only the two turn IDs an assistant row names", projection.looked)
	}
}

// A conditional request whose inputs did not change is answered before any row, backup or
// delivery record is read.
func TestUnchangedSnapshotAndHistoryAreAnswered304BeforeAnyRead(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(deliveryUserLine("archived")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	first, _ := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	history, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", "")
	if err != nil || history.ETag == "" {
		t.Fatalf("history = %+v, %v", history, err)
	}
	reads := 0
	f.resolver.afterDeliveryProjection = func() { reads++ }
	again, _ := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, first.ETag, nil)
	if !again.NotModified || again.ETag != first.ETag {
		t.Fatalf("unchanged snapshot = %+v", again)
	}
	cheap, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", history.ETag)
	if err != nil || !cheap.NotModified {
		t.Fatalf("unchanged history = %+v, %v", cheap, err)
	}
	if reads != 0 {
		t.Fatalf("an unchanged request projected rows %d times", reads)
	}
}

// Two records published with the file-system stamp of the delivery directory standing still
// (a coarse clock tick) must each invalidate the validator they were published under, through
// the real writer. A resolver that starts later cannot hand out a version an earlier one did.
func TestPublicationInvalidatesTheValidatorWithoutAMovingStamp(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(deliveryUserLine("archived")+"\n"+deliveryResponseLine(1, 1, "resp-h", "web-b", deliveryText("archived answer"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	first, _ := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	firstHistory, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", "")
	if err != nil {
		t.Fatal(err)
	}

	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	second, body := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, first.ETag, nil)
	if second.NotModified || second.ETag == first.ETag || deliveredByText(body.Messages)["answer a"] != formatted(deliveryTimeA) {
		t.Fatalf("the first publication did not invalidate the snapshot validator: %+v", second)
	}
	secondHistory, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", firstHistory.ETag)
	if err != nil || secondHistory.NotModified || secondHistory.ETag == firstHistory.ETag {
		t.Fatalf("the first publication did not invalidate the history validator: %+v, %v", secondHistory, err)
	}

	f.publish(t, f.resolver, "web-b", deliveryTimeB)
	third, body := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, second.ETag, nil)
	if third.NotModified || third.ETag == second.ETag || third.ETag == first.ETag || deliveredByText(body.Messages)["answer b"] != formatted(deliveryTimeB) {
		t.Fatalf("the second publication did not invalidate the snapshot validator: %+v", third)
	}
	thirdHistory, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", secondHistory.ETag)
	if err != nil || thirdHistory.NotModified || thirdHistory.ETag == secondHistory.ETag {
		t.Fatalf("the second publication did not invalidate the history validator: %+v, %v", thirdHistory, err)
	}
	if !strings.Contains(string(thirdHistory.Body), formatted(deliveryTimeB)) {
		t.Fatalf("history lacks the delivery: %s", thirdHistory.Body)
	}
	if steady, _ := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, third.ETag, nil); !steady.NotModified {
		t.Fatalf("nothing changed, but the snapshot was not 304: %+v", steady)
	}

	// A resolver that began later starts its revisions again; its tag for the same files
	// differs from every tag of the first, though the stamp is frozen the same way.
	later := f.restarted(t)
	later.deliveryStamp = f.resolver.deliveryStamp
	fresh, _ := f.snapshot(t, later, httpapi.SnapshotOptions{}, "", nil)
	if fresh.ETag == third.ETag || fresh.ETag == second.ETag || fresh.ETag == first.ETag {
		t.Fatalf("a new resolver reused a version of the old one: %s", fresh.ETag)
	}
}

// A repeat, a refused record and a store without UI hints leave the revision alone; only a
// newly visible record moves it.
func TestOnlyAVisibleNewRecordAdvancesTheRevision(t *testing.T) {
	f := newDeliveryFixture(t)
	// With the stamp standing still, only the revision can tell.
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	sample := func() string { return f.resolver.deliverySample(f.config) }
	start := sample()
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	published := sample()
	if published == start {
		t.Fatal("a new record did not move the revision")
	}
	f.publish(t, f.resolver, "web-a", deliveryTimeB)
	if sample() != published {
		t.Fatal("a repeat of a recorded turn moved the revision")
	}
	config := f.config
	config.Persistence.Meta.UIHints = true
	shared, release, err := f.resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: f.resolver, shared: shared, config: config, reference: f.location.Reference}
	if _, err := runner.RecordDelivery("web-z", time.Time{}); err == nil {
		t.Fatal("a zero time was accepted")
	}
	if sample() != published {
		t.Fatal("a refused record moved the revision")
	}
	config.Persistence.Meta.UIHints = false
	runner.config = config
	if result, err := runner.RecordDelivery("web-z", deliveryTimeA); err != nil || result.Visible {
		t.Fatalf("without UI hints: %+v, %v", result, err)
	}
	if sample() != published {
		t.Fatal("a record that was not written moved the revision")
	}
}

func TestDeliveryRevisionsAreSafeForConcurrentUse(t *testing.T) {
	var revisions deliveryRevisions
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for step := 0; step < 200; step++ {
				revisions.advance("a")
				_ = revisions.current("a")
				_ = revisions.current("b")
			}
		}()
	}
	group.Wait()
	if got := revisions.current("a"); !strings.HasSuffix(got, ".1600") {
		t.Fatalf("revision = %q, want 1600 advances", got)
	}
	if got := revisions.current("b"); !strings.HasSuffix(got, ".0") {
		t.Fatalf("an untouched transcript has revision %q", got)
	}
}

// A publication that lands after the rows were read but before the response is finished must
// not be named by the response's validator: the rows have no delivery, so the tag must be the
// one from before it. The next request then gets the new rows. Snapshot first, with the
// history reference it carries.
func TestSnapshotStraddlingAPublicationIsTaggedWithTheOlderDeliveryVersion(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(deliveryUserLine("archived")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	fired := false
	f.resolver.afterDeliveryProjection = func() {
		if !fired {
			fired = true
			f.publish(t, f.resolver, "web-a", deliveryTimeA)
		}
	}
	straddled, body := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	if !fired {
		t.Fatal("the publication seam did not run")
	}
	if got := deliveredByText(body.Messages)["answer a"]; got != "" {
		t.Fatalf("rows read before the publication carry its delivery: %q", got)
	}
	f.resolver.afterDeliveryProjection = nil
	next, nextBody := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, straddled.ETag, nil)
	if next.NotModified || next.ETag == straddled.ETag || deliveredByText(nextBody.Messages)["answer a"] != formatted(deliveryTimeA) {
		t.Fatalf("the straddled tag survived the publication: %+v", next)
	}
	// The history reference of the straddled snapshot was built under the same older
	// sample, so it names a block the history route no longer serves under that tag; the
	// next snapshot's reference names exactly the block the route serves now.
	if body.History == nil || body.History.ETag == nil || nextBody.History == nil || nextBody.History.ETag == nil {
		t.Fatalf("history references: %+v / %+v", body.History, nextBody.History)
	}
	if *body.History.ETag == *nextBody.History.ETag {
		t.Fatal("the straddled history reference already named the later delivery version")
	}
	route, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", `"`+*body.History.ETag+`"`)
	if err != nil || route.NotModified || route.ETag != `"`+*nextBody.History.ETag+`"` {
		t.Fatalf("history route = %+v, %v; want a fresh block tagged like the later reference %s", route, err, *nextBody.History.ETag)
	}
}

// The history route's own assembly can straddle a publication the same way: rows read before
// it must be tagged with the sample taken before them.
func TestHistoryStraddlingAPublicationIsTaggedWithTheOlderDeliveryVersion(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(deliveryUserLine("archived")+"\n"+deliveryResponseLine(1, 1, "resp-h", "web-a", deliveryText("archived answer"))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	fired := false
	f.resolver.afterDeliveryProjection = func() {
		if !fired {
			fired = true
			f.publish(t, f.resolver, "web-a", deliveryTimeA)
		}
	}
	straddled, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", "")
	if err != nil || !fired {
		t.Fatalf("straddled history = %+v, %v (fired %v)", straddled, err, fired)
	}
	if strings.Contains(string(straddled.Body), "deliveredAt") {
		t.Fatalf("rows read before the publication carry its delivery: %s", straddled.Body)
	}
	f.resolver.afterDeliveryProjection = nil
	next, err := f.resolver.ReadSessionHistory(context.Background(), f.location.Reference, "", straddled.ETag)
	if err != nil || next.NotModified || next.ETag == straddled.ETag || !strings.Contains(string(next.Body), formatted(deliveryTimeA)) {
		t.Fatalf("the straddled history tag survived the publication: %+v, %v", next, err)
	}
	// Under stable inputs the snapshot's reference names the block the route serves.
	_, snapshot := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	if snapshot.History == nil || snapshot.History.ETag == nil || `"`+*snapshot.History.ETag+`"` != next.ETag {
		t.Fatalf("snapshot reference %+v does not match the route's tag %s", snapshot.History, next.ETag)
	}
}

// The history message count is kept under the backup's own identity: a delivery record does
// not make a snapshot read the backup again to refill it.
func TestDeliveryDoesNotInvalidateTheHistoryCount(t *testing.T) {
	f := newDeliveryFixture(t)
	if err := os.WriteFile(f.config.MessagesBackupPath, []byte(deliveryUserLine("archived")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	shared, release, err := f.resolver.sharedStore(f.config)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	base, ok, err := f.resolver.historyBase(f.config)
	if err != nil || !ok {
		t.Fatalf("historyBase = %q, %v, %v", base, ok, err)
	}
	// The first snapshot counts the backup and keeps the count under the backup's identity.
	f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	if count, hit := shared.cachedHistoryCount(base); !hit || count != 1 {
		t.Fatalf("count kept under the backup identity = %d, %v; want 1, true", count, hit)
	}
	shared.keepHistoryCount(base, 42)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	_, snapshot := f.snapshot(t, f.resolver, httpapi.SnapshotOptions{}, "", nil)
	if snapshot.History == nil || snapshot.History.Count != 42 {
		t.Fatalf("history reference = %+v; a delivery record must not force a backup read", snapshot.History)
	}
}

// One read looks a turn up once: both a found and a missing answer are kept for the rest of
// the read, so a transcript with many rows of one turn costs one file read.
func TestDeliveryProjectionMemoizesFoundAndMissingTurns(t *testing.T) {
	f := newDeliveryFixture(t)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	projection := f.resolver.newDeliveryProjection(f.config, "")
	if got := projection.deliveredAt("web-a"); got != formatted(deliveryTimeA) {
		t.Fatalf("found turn = %q", got)
	}
	if got := projection.deliveredAt("web-b"); got != "" {
		t.Fatalf("missing turn = %q", got)
	}
	// Whatever happens to the files now, this read keeps its answers.
	if err := os.RemoveAll(transcript.DeliveryDirectory(f.config.MessagesPath)); err != nil {
		t.Fatal(err)
	}
	f.publish(t, f.resolver, "web-b", deliveryTimeB)
	if got := projection.deliveredAt("web-a"); got != formatted(deliveryTimeA) {
		t.Fatalf("remembered found turn = %q", got)
	}
	if got := projection.deliveredAt("web-b"); got != "" {
		t.Fatalf("remembered missing turn = %q", got)
	}
	if got := f.resolver.newDeliveryProjection(f.config, "").deliveredAt("web-b"); got != formatted(deliveryTimeB) {
		t.Fatalf("a new read does not see the record: %q", got)
	}
}

// A record that became visible but whose directory entry could not be confirmed durable is
// still a record readers can see, so it moves the revision exactly like a clean publication;
// the error is the caller's to report.
func TestAVisibleRecordWithAnUnconfirmedDirectoryEntryAdvancesTheRevision(t *testing.T) {
	f := newDeliveryFixture(t)
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	config := f.config
	config.Persistence.Meta.UIHints = true
	config.Persistence.Durability = "turn"
	shared, release, err := f.resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: f.resolver, shared: shared, config: config, reference: f.location.Reference}
	// The session directory can be written and entered but not opened for reading: creating
	// the delivery directory works, syncing its entry in the parent does not.
	parent := filepath.Dir(config.MessagesPath)
	if err := os.Chmod(parent, 0o300); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })
	before := f.resolver.deliverySample(config)
	result, err := runner.RecordDelivery("web-a", deliveryTimeA)
	if err == nil || !result.Visible {
		t.Skipf("the directory sync did not fail here (%+v, %v)", result, err)
	}
	if f.resolver.deliverySample(config) == before {
		t.Fatal("a visible record with an unconfirmed directory entry did not move the revision")
	}
	if got, ok := transcript.ReadDelivery(config.MessagesPath, "web-a"); !ok || !got.DeliveredAt.Equal(deliveryTimeA) {
		t.Fatalf("the record is not visible: %+v, %v", got, ok)
	}
}

// The revision belongs to the resolver, not to the cached transcript store: a store dropped as
// idle keeps nothing, and the revision it advanced is still there for the next read.
func TestRevisionOutlivesTheIdleStore(t *testing.T) {
	f := newDeliveryFixture(t)
	f.resolver.deliveryStamp = func(string) string { return "frozen" }
	f.resolver.catalog.StoreIdle = 10 * time.Millisecond
	before := f.resolver.deliverySample(f.config)
	f.publish(t, f.resolver, "web-a", deliveryTimeA)
	published := f.resolver.deliverySample(f.config)
	waitForDrop(t, f.resolver, f.config)
	if got := f.resolver.deliverySample(f.config); got != published || got == before {
		t.Fatalf("sample after the store left the cache = %q, want %q (before: %q)", got, published, before)
	}
}
