package asyncmgr

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// peerSet is the set of server processes the test calls running (Options.ServerAlive).
type peerSet struct {
	mu    sync.Mutex
	alive map[int]bool
}

func (p *peerSet) set(pid int, alive bool) {
	p.mu.Lock()
	p.alive[pid] = alive
	p.mu.Unlock()
}

func (p *peerSet) isAlive(id ServerID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.alive[id.PID]
}

// foreignFixture starts the handles ids of owner s1 as server 100, leaves them running the way a
// server still running on the folder does, and opens the folder as server 200, which holds them
// as foreign handles of server 100.
func foreignFixture(t *testing.T, ids ...string) (*fixture, *peerSet) {
	t.Helper()
	return foreignFixtureWith(t, nil, ids...)
}

// foreignFixtureWith is foreignFixture where adjust, when set, changes the fixture after the
// handles are started and before server 200 opens the folder.
func foreignFixtureWith(t *testing.T, adjust func(*fixture), ids ...string) (*fixture, *peerSet) {
	t.Helper()
	f := newFixture(t, nil)
	for _, id := range ids {
		f.start(t, "s1", id)
	}
	f.abandon()
	peers := &peerSet{alive: map[int]bool{100: true, 200: true}}
	f.opts.Server = ServerID{PID: 200, Start: 2}
	f.opts.ServerAlive = peers.isAlive
	if adjust != nil {
		adjust(f)
	}
	f.open(t)
	return f, peers
}

// takeOver is what server 300 does to a handle of server 100 that it reopened: the record is
// rewritten as running under its own identity.
func takeOver(t *testing.T, f *fixture, id string) ServerID {
	t.Helper()
	taker := ServerID{PID: 300, Start: 3}
	takeOverBy(t, f, id, taker)
	return taker
}

// takeOverBy is takeOver by the server taker.
func takeOverBy(t *testing.T, f *fixture, id string, taker ServerID) {
	t.Helper()
	rec, err := f.m.readRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	rec.State, rec.Server = StateRunning, &taker
	if err := f.m.writeRecord(rec); err != nil {
		t.Fatal(err)
	}
}

func foreignServer(f *fixture, id string) (ServerID, bool) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	s, ok := f.m.foreign[id]
	return s, ok
}

// A handle that another live server took over is that server's: the check of the server that
// held it at Open must not end it as lost (writing lost over the new owner's record), and the
// handle is judged on the new server from then on.
func TestForeignHandleTakenOverByAnotherLiveServerIsNotEnded(t *testing.T) {
	cases := []struct {
		name     string
		oldAlive bool
		check    func(m *Manager)
	}{
		{"old server dead, peer check", false, func(m *Manager) { m.checkForeign(true) }},
		{"old server dead, endDeadForeign", false, func(m *Manager) { m.endDeadForeign() }},
		{"old server alive, peer check", true, func(m *Manager) { m.checkForeign(true) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, peers := foreignFixture(t, "h")
			peers.set(100, tc.oldAlive)
			peers.set(300, true)
			taker := takeOver(t, f, "h")
			onDisk, err := f.m.readRecord("h")
			if err != nil {
				t.Fatal(err)
			}

			tc.check(f.m)
			if got, ok := foreignServer(f, "h"); !ok || got != taker {
				t.Fatalf("foreign server after the check = %+v, %v, want %+v", got, ok, taker)
			}
			if e, err := f.m.Status("s1", "h"); err != nil || e.State.Terminal() {
				t.Fatalf("handle another server took over = %+v, %v, want still live", e, err)
			}
			rec, err := f.m.readRecord("h")
			if err != nil || rec.State != StateRunning || rec.Server == nil || *rec.Server != taker || rec.Unread != onDisk.Unread {
				t.Fatalf("record after the check = %+v, %v, want the new owner's record unchanged", rec, err)
			}

			// The new owner stops: its handle ends as lost on the next pass.
			peers.set(300, false)
			f.m.endDeadForeign()
			e, err := f.m.Status("s1", "h")
			if err != nil || e.State != StateLost || e.Reason != ReasonRestarted {
				t.Fatalf("handle after the new owner stopped = %+v, %v, want lost (restarted)", e, err)
			}
			if rec, err := f.m.readRecord("h"); err != nil || rec.State != StateLost {
				t.Fatalf("record after the new owner stopped = %+v, %v", rec, err)
			}
		})
	}
}

// A cancel of an owner stops its own live handles; a foreign handle, which another running server
// drives, is not stopped through this server's driver and is not counted, but it takes the end
// action, so the end this server records for it later is the one the cancel asked for.
func TestCancelEachLeavesForeignHandlesAloneButRaisesTheirEnd(t *testing.T) {
	cases := []struct {
		name   string
		cancel func(m *Manager) int
		// check runs after the foreign server stopped and the handle ended.
		check func(t *testing.T, f *fixture)
	}{
		{"CancelOwner", func(m *Manager) int { return m.CancelOwner("s1", "why") }, func(t *testing.T, f *fixture) {
			if rec, err := f.m.readRecord("theirs"); err != nil || rec.State != StateLost || !rec.Unread || f.m.Counts("s1").Unread != 1 {
				t.Fatalf("foreign record = %+v, %v, want lost and unread", rec, err)
			}
		}},
		{"CancelOwnersWithPrefix", func(m *Manager) int { return m.CancelOwnersWithPrefix("s", "why") }, func(t *testing.T, f *fixture) {
			if rec, err := f.m.readRecord("theirs"); err != nil || rec.State != StateLost || !rec.Unread || f.m.Counts("s1").Unread != 1 {
				t.Fatalf("foreign record = %+v, %v, want lost and unread", rec, err)
			}
		}},
		{"ResetOwner", func(m *Manager) int { return m.ResetOwner("s1", "why") }, func(t *testing.T, f *fixture) {
			if rec, err := f.m.readRecord("theirs"); err != nil || rec.State != StateLost || rec.Unread || f.m.Counts("s1").Unread != 0 {
				t.Fatalf("foreign record = %+v, %v, want lost and read", rec, err)
			}
		}},
		{"DeleteOwnersWithPrefix", func(m *Manager) int { return m.DeleteOwnersWithPrefix("s", "why") }, func(t *testing.T, f *fixture) {
			if _, err := f.m.Status("s1", "theirs"); !errors.Is(err, ErrUnknownHandle) {
				t.Fatalf("foreign handle status error = %v, want unknown handle", err)
			}
			if _, err := f.m.readRecord("theirs"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("foreign record read error = %v, want not exist", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, peers := foreignFixture(t, "theirs")
			f.start(t, "s1", "mine")
			if n := tc.cancel(f.m); n != 1 {
				t.Fatalf("cancel count = %d, want 1 (the own handle only)", n)
			}
			if got := f.driver.stopped(); len(got) != 1 || got[0] != "mine:why" {
				t.Fatalf("driver stops = %v, want only the own handle", got)
			}
			peers.set(100, false)
			f.m.endDeadForeign()
			tc.check(t, f)
		})
	}
}

func recordBytes(t *testing.T, f *fixture, id string) []byte {
	t.Helper()
	data, err := os.ReadFile(f.m.recordPath(id))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// A peer check that is already inside ServerAlive when Close starts judges its server dead after
// closed is set. The handle another live server took over meanwhile is still that server's: the
// check must not write lost over its record, and Close waits for the check before the files shut,
// so a stale write would land.
func TestCloseDuringAPeerCheckLeavesATakenOverRecordAlone(t *testing.T) {
	f := newFixture(t, nil)
	f.start(t, "s1", "h")
	f.abandon()
	peers := &peerSet{alive: map[int]bool{100: true, 200: true, 300: true}}
	var gate atomic.Bool
	entered, release := make(chan struct{}), make(chan struct{})
	f.opts.Server = ServerID{PID: 200, Start: 2}
	f.opts.Config.PeerCheckMs = 0 // no check is scheduled at Open; the test arms one
	f.opts.ServerAlive = func(id ServerID) bool {
		if id.PID == 100 && gate.CompareAndSwap(true, false) {
			close(entered)
			<-release
		}
		return peers.isAlive(id)
	}
	f.open(t)
	takeOver(t, f, "h")
	before := recordBytes(t, f, "h")

	peers.set(100, false)
	gate.Store(true)
	f.m.mu.Lock()
	f.m.cfg.PeerCheckMs = 1
	f.m.armPeerCheckLocked()
	f.m.mu.Unlock()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the peer check never asked about the old server")
	}
	closing := make(chan struct{})
	go func() {
		f.m.Close()
		close(closing)
	}()
	poll(t, "Close to set closed", func() bool {
		f.m.mu.Lock()
		defer f.m.mu.Unlock()
		return f.m.closed
	})
	close(release)
	select {
	case <-closing:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not return once the peer check was released")
	}
	if after := recordBytes(t, f, "h"); !bytes.Equal(after, before) {
		t.Fatalf("record of the handle the new owner runs changed across Close:\nbefore %s\nafter  %s", before, after)
	}
}

// A record this server cannot read (a newer build's version) is never unlinked, even when a delete
// of its owner asked for the handle to go: the row is forgotten in memory, the file stays as it is.
func TestEndForeignDoesNotUnlinkAnUnreadableRecord(t *testing.T) {
	f, peers := foreignFixture(t, "h")
	newer := []byte(`{"version":999,"id":"h","kind":"fake","owner":"s1","state":"running"}` + "\n")
	if err := os.WriteFile(f.m.recordPath("h"), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	if n := f.m.DeleteOwnersWithPrefix("s", "why"); n != 0 {
		t.Fatalf("delete count = %d, want 0 (the handle is foreign)", n)
	}
	peers.set(100, false)
	f.m.endDeadForeign()

	if got := recordBytes(t, f, "h"); !bytes.Equal(got, newer) {
		t.Fatalf("unreadable record after the dead-peer check = %q, want it untouched", got)
	}
	f.m.mu.Lock()
	row := f.m.rows["h"]
	f.m.mu.Unlock()
	if row != nil {
		t.Fatalf("row = %+v, want the handle forgotten", row)
	}
}

// parkNextForeignRead stops the next foreign check right after it read a handle's record, so
// the test can change the handle before that check acts on what it read. It returns a channel
// closed once the check is parked and the function that lets it go on. Set before any check runs.
func parkNextForeignRead(f *fixture) (parked <-chan struct{}, release func()) {
	entered, released := make(chan struct{}), make(chan struct{})
	var armed atomic.Bool
	armed.Store(true)
	f.m.afterForeignRead = func(string) {
		if armed.CompareAndSwap(true, false) {
			close(entered)
			<-released
		}
	}
	return entered, func() { close(released) }
}

// A foreign check that read a handle's record acts on that generation only. When another
// check ended the handle meanwhile and the app reopened it (queued, this server's), the first
// check must not write lost, or apply the terminal record it read, over the reopened handle
// (AT-002 D29).
func TestAStaleForeignCheckDoesNotEndAHandleThisServerReopened(t *testing.T) {
	cases := []struct {
		name string
		// ended rewrites the record the way the server that stopped left it before the checks run.
		ended func(t *testing.T, f *fixture)
	}{
		{"live record snapshot", func(*testing.T, *fixture) {}},
		{"terminal record snapshot", func(t *testing.T, f *fixture) {
			rec, err := f.m.readRecord("h")
			if err != nil {
				t.Fatal(err)
			}
			rec.State, rec.Reason, rec.Unread = StateLost, ReasonShutdown, true
			if err := f.m.writeRecord(rec); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, peers := foreignFixtureWith(t, func(f *fixture) { f.opts.Config.PeerCheckMs = 0 }, "h")
			peers.set(100, false)
			tc.ended(t, f)
			parked, release := parkNextForeignRead(f)
			done := make(chan struct{})
			go func() {
				f.m.checkForeign(true)
				close(done)
			}()
			select {
			case <-parked:
			case <-time.After(5 * time.Second):
				t.Fatal("the first check never read the record")
			}

			// A second check ends the handle, and the app reopens it before the first goes on.
			f.m.checkForeign(true)
			f.m.mu.Lock()
			ended := f.m.rows["h"].state.Terminal()
			f.m.mu.Unlock()
			if !ended {
				t.Fatal("the second check did not end the handle")
			}
			if err := f.m.ReopenRecoveredQueued("h", "s1", "fake"); err != nil {
				t.Fatal(err)
			}
			before := recordBytes(t, f, "h")
			release()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the first check did not finish")
			}

			if after := recordBytes(t, f, "h"); !bytes.Equal(after, before) {
				t.Fatalf("record of the reopened handle changed by the stale check:\nbefore %s\nafter  %s", before, after)
			}
			if e, err := f.m.Status("s1", "h"); err != nil || e.State != StateQueued {
				t.Fatalf("reopened handle after the stale check = %+v, %v, want queued", e, err)
			}
			if s, ok := foreignServer(f, "h"); ok {
				t.Fatalf("reopened handle is cached as foreign (%+v)", s)
			}
			if ok, err := f.m.Complete("h", Result{State: StateDone, OK: true, Summary: "answer"}); err != nil || !ok {
				t.Fatalf("its driver's Complete = %v, %v, want accepted", ok, err)
			}
			if e, err := f.m.Status("s1", "h"); err != nil || e.State != StateDone || e.Summary != "answer" {
				t.Fatalf("handle after its driver's end = %+v, %v", e, err)
			}
		})
	}
}

// With no driver here for the handle's kind (a build that does not know it), a delete of the
// owner still raises the end action of the foreign handle, and the unreadable record of the
// stopped server is neither overwritten nor unlinked (AT-002 D23).
func TestEndForeignDoesNotUnlinkAnUnreadableRecordWithoutADriver(t *testing.T) {
	f, peers := foreignFixtureWith(t, func(f *fixture) { f.noDriver = true }, "h")
	if d := f.m.Driver("fake"); d != nil {
		t.Fatalf("driver of the handle's kind = %v, want none", d)
	}
	newer := []byte(`{"version":999,"id":"h","kind":"fake","owner":"s1","state":"running"}` + "\n")
	if err := os.WriteFile(f.m.recordPath("h"), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	if n := f.m.DeleteOwnersWithPrefix("s", "why"); n != 0 {
		t.Fatalf("delete count = %d, want 0 (the handle is foreign)", n)
	}
	f.m.mu.Lock()
	after := f.m.rows["h"].after
	f.m.mu.Unlock()
	if after != endRemove {
		t.Fatalf("end action of the foreign handle = %v, want endRemove raised by the delete", after)
	}
	peers.set(100, false)
	f.m.endDeadForeign()

	if got := recordBytes(t, f, "h"); !bytes.Equal(got, newer) {
		t.Fatalf("unreadable record after the dead-peer check = %q, want it untouched", got)
	}
	f.m.mu.Lock()
	row := f.m.rows["h"]
	f.m.mu.Unlock()
	if row != nil {
		t.Fatalf("row = %+v, want the handle forgotten", row)
	}
}
