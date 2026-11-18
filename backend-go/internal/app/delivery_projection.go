package app

import (
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"jad/backend-go/internal/httpapi"
	"jad/backend-go/internal/sessionfs"
	"jad/backend-go/internal/transcript"
	"jad/backend-go/internal/webui"
)

// deliveryRevisions is the validator half of the delivery fact that a directory stamp alone
// cannot give. Two records published inside one filesystem timestamp tick leave the
// delivery directory's stamp unchanged, so each transcript this resolver has published a
// record for also has a revision that moves with every new visible record. The revision is
// read before a snapshot or history block is assembled and travels with it, so a body that
// was built before a publication can never carry the version that follows it.
//
// The zero value is ready to use. Revisions are kept for the life of the resolver (not
// dropped with an idle transcript store) and cost one small entry per transcript written.
// Nothing here touches the disk, and the lock is never held over anything slower than a map
// access. The incarnation separates resolvers: after a restart the revisions begin again
// from zero, and the incarnation keeps a version handed out by the earlier process from
// ever equaling one of the new process.
type deliveryRevisions struct {
	mu          sync.Mutex
	incarnation string
	revisions   map[string]uint64
}

// deliveryIncarnation is unique per resolver. It is opaque: only its inequality matters.
func newDeliveryIncarnation() string {
	var random [8]byte
	if _, err := rand.Read(random[:]); err == nil {
		return hex.EncodeToString(random[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

// current is the revision token of the transcript at path (already cleaned).
func (d *deliveryRevisions) current(path string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tokenLocked(path)
}

func (d *deliveryRevisions) tokenLocked(path string) string {
	if d.incarnation == "" {
		d.incarnation = newDeliveryIncarnation()
	}
	return d.incarnation + "." + strconv.FormatUint(d.revisions[path], 10)
}

// advance records that a new delivery record became visible for the transcript at path.
func (d *deliveryRevisions) advance(path string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.revisions == nil {
		d.revisions = make(map[string]uint64)
	}
	d.revisions[path]++
}

// deliverySample is the delivery component of a snapshot or history version for the
// transcript of config: the publication revision followed by the delivery directory's stamp
// (which also notices an out-of-band change). A reader takes it before it reads anything and
// carries that one sample to every validator of its response.
func (r *Resolver) deliverySample(config sessionfs.SessionConfig) string {
	if config.MessagesPath == "" {
		return ""
	}
	stamp := fileStamp
	if r.deliveryStamp != nil {
		stamp = r.deliveryStamp
	}
	// The revision is read first: a record published after this point makes the body newer
	// than its tag, which only costs a refetch, never an older body under a newer tag.
	revision := r.deliveries.current(filepath.Clean(config.MessagesPath))
	return revision + "|" + stamp(transcript.DeliveryDirectory(config.MessagesPath))
}

// deliveryProjection adds the delivery fact to the assistant rows of one read. It looks a
// turn up once, whatever the number of rows, and never infers a delivery: a row gets the time
// only from the record stored for its own exact run turn ID, in the delivery directory of the
// transcript the rows were read from.
type deliveryProjection struct {
	messagesPath string
	// running is the run turn this read's captured run summary reports as still going; its
	// rows keep no delivery in this read.
	running string
	// looked holds the answer per turn ID ("" when there is no record).
	looked map[string]string
	// after, when set (a test), runs once the rows have their delivery.
	after func()
}

func (r *Resolver) newDeliveryProjection(config sessionfs.SessionConfig, runningTurn string) *deliveryProjection {
	return &deliveryProjection{messagesPath: config.MessagesPath, running: runningTurn, after: r.afterDeliveryProjection}
}

// apply sets DeliveredAt on every assistant message whose projected UI names a run turn with
// a delivery record. A message without that identity (none stored, or contributions of
// different turns grouped into one row) is left as it is.
func (p *deliveryProjection) apply(messages []webui.Message) {
	if p == nil || p.messagesPath == "" {
		return
	}
	for index := range messages {
		message := &messages[index]
		if message.Sender != "assistant" || message.UI == nil || message.UI.TurnID == "" {
			continue
		}
		if at := p.deliveredAt(message.UI.TurnID); at != "" {
			message.DeliveredAt = at
		}
	}
	if p.after != nil {
		p.after()
	}
}

func (p *deliveryProjection) deliveredAt(turnID string) string {
	if turnID == p.running {
		return ""
	}
	if at, ok := p.looked[turnID]; ok {
		return at
	}
	at := ""
	if record, found := transcript.ReadDelivery(p.messagesPath, turnID); found {
		at = transcript.FormatDeliveredAt(record.DeliveredAt)
	}
	if p.looked == nil {
		p.looked = make(map[string]string)
	}
	p.looked[turnID] = at
	return at
}

// runningTurn is the run turn the captured summaries report as going for the resolved
// profile of config: the run of this profile (the default slot is filled only for it) and
// the same profile's own entry. Other profiles' runs and finished runs are not named.
func runningTurn(runs httpapi.SessionRunSummaries, profile string) string {
	if runs.Default != nil && runs.Default.Status == "running" {
		return runs.Default.TurnID
	}
	if state, ok := runs.ByProfile[profile]; ok && state.Status == "running" {
		return state.TurnID
	}
	return ""
}
