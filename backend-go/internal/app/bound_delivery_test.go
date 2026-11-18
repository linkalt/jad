package app

import (
	"os"
	"testing"
	"time"

	"jad/backend-go/internal/transcript"
)

// The bound runner writes the delivery fact through the real store, and the record is found
// where the canonical reads look: next to config.MessagesPath, by the run turn ID.
func TestBoundRunnerRecordsDeliveryBesideTheCanonicalTranscript(t *testing.T) {
	resolver, location, config := newRunErrorSnapshotFixture(t)
	config.Persistence.Meta.UIHints = true
	shared, release, err := resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: resolver, shared: shared, config: config, reference: location.Reference}
	before, err := os.ReadFile(config.MessagesPath)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 5, 6, 7, 8, 9, 123456789, time.UTC)
	result, err := runner.RecordDelivery("web-1", at)
	if err != nil {
		t.Fatalf("RecordDelivery() error = %v", err)
	}
	if !result.Visible || !result.Record.DeliveredAt.Equal(at) {
		t.Fatalf("result = %+v, want the record visible at %v", result, at)
	}
	got, ok := transcript.ReadDelivery(config.MessagesPath, "web-1")
	if !ok || !got.DeliveredAt.Equal(at) || got.TurnID != "web-1" {
		t.Fatalf("read back = %+v, %v; want the record at %v", got, ok, at)
	}
	if _, ok := transcript.ReadDelivery(config.MessagesPath, "web-2"); ok {
		t.Fatal("another turn must not read the record")
	}
	after, err := os.ReadFile(config.MessagesPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("the transcript changed: %v", err)
	}
	// A second write of the same turn keeps the first time.
	again, err := runner.RecordDelivery("web-1", at.Add(time.Hour))
	if err != nil || !again.AlreadyRecorded || !again.Record.DeliveredAt.Equal(at) {
		t.Fatalf("second write = %+v, %v; want the original time kept", again, err)
	}
}

// A store dropped as idle after the runner was resolved must not receive the write: the
// runner leases the cached store, like every other write of the run.
func TestBoundRunnerRecordsDeliveryAfterTheStoreWasDropped(t *testing.T) {
	resolver, location, config := newRunErrorSnapshotFixture(t)
	resolver.catalog.StoreIdle = 10 * time.Millisecond
	config.Persistence.Meta.UIHints = true
	shared, release, err := resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: resolver, shared: shared, config: config, reference: location.Reference}
	waitForDrop(t, resolver, config)
	at := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	if result, err := runner.RecordDelivery("web-9", at); err != nil || !result.Visible {
		t.Fatalf("RecordDelivery() = %+v, %v", result, err)
	}
	if got, ok := transcript.ReadDelivery(config.MessagesPath, "web-9"); !ok || !got.DeliveredAt.Equal(at) {
		t.Fatalf("read back = %+v, %v", got, ok)
	}
}

// Without the UI hints no transcript row names the run turn, so the fact would belong to no
// row: nothing is written and nothing is claimed.
func TestBoundRunnerRecordsNoDeliveryWithoutUIHints(t *testing.T) {
	resolver, location, config := newRunErrorSnapshotFixture(t)
	config.Persistence.Meta.UIHints = false
	shared, release, err := resolver.sharedStore(config)
	if err != nil {
		t.Fatal(err)
	}
	release()
	runner := boundRunner{resolver: resolver, shared: shared, config: config, reference: location.Reference}
	result, err := runner.RecordDelivery("web-1", time.Now())
	if err != nil || result.Visible {
		t.Fatalf("RecordDelivery() = %+v, %v; want nothing recorded and no error", result, err)
	}
	if _, err := os.Stat(transcript.DeliveryDirectory(config.MessagesPath)); !os.IsNotExist(err) {
		t.Fatalf("the delivery directory must not exist: %v", err)
	}
}
