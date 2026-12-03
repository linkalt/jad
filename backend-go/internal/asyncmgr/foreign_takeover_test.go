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
	f := newFixture(t, nil)
	for _, id := range ids {
		f.start(t, "s1", id)
	}
	f.abandon()
	peers := &peerSet{alive: map[int]bool{100: true, 200: true}}
	f.opts.Server = ServerID{PID: 200, Start: 2}
	f.opts.ServerAlive = peers.isAlive
	f.open(t)
	return f, peers
}

// takeOver is what server 300 does to a handle of server 100 that it reopened: the record is
// rewritten as running under its own identity.
func takeOver(t *testing.T, f *fixture, id string) ServerID {
	t.Helper()
	rec, err := f.m.readRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	taker := ServerID{PID: 300, Start: 3}
	rec.State, rec.Server = StateRunning, &taker
	if err := f.m.writeRecord(rec); err != nil {
		t.Fatal(err)
	}
	return taker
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
