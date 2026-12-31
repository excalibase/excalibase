//go:build integration

package postgres

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// way is a road to the database that fails one statement: its answer is lost, or the server that sent it stands
// still before it arrives.
type way struct {
	dsn, what   string
	armed       atomic.Bool
	freeze, cut bool // cut: after the failure no new connection gets through
	frozen      chan struct{}
	ln          net.Listener
	server      string
	mu          sync.Mutex
	open        []net.Conn
}

func newWay(t *testing.T, dsn, what string) *way {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	w := &way{what: what, ln: ln, server: u.Host, frozen: make(chan struct{})}
	u.Host = ln.Addr().String()
	w.dsn = u.String()
	t.Cleanup(w.close)
	go w.serve()
	return w
}

func (w *way) close() {
	_ = w.ln.Close()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.open {
		_ = c.Close()
	}
}

func (w *way) serve() {
	for {
		c, err := w.ln.Accept()
		if err != nil {
			return
		}
		s, err := net.Dial("tcp", w.server)
		if err != nil {
			_ = c.Close()
			continue
		}
		w.mu.Lock()
		w.open = append(w.open, c, s)
		w.mu.Unlock()
		mute := &atomic.Bool{}
		go w.send(c, s, mute)
		go answer(s, c, mute)
	}
}

// send passes what the client says, and springs the failure on the statement with what in it.
func (w *way) send(c, s net.Conn, mute *atomic.Bool) {
	b, parsed := make([]byte, 1<<20), false
	for {
		n, err := c.Read(b)
		if n > 0 {
			hit := bytes.Contains(b[:n], []byte(w.what))
			if (b[0] == 'Q' && hit || b[0] == 'B' && parsed) && w.armed.CompareAndSwap(true, false) && !w.fail(mute) {
				return // the statement never arrives and the connection stays open
			}
			parsed = b[0] == 'P' && hit
			_, _ = s.Write(b[:n])
		}
		if err != nil {
			_ = s.Close()
			return
		}
	}
}

// fail springs the failure and says whether the statement still goes to the database.
func (w *way) fail(mute *atomic.Bool) bool {
	if w.cut {
		_ = w.ln.Close()
	}
	if w.freeze {
		close(w.frozen)
		return false
	}
	mute.Store(true)
	return true
}

// answer passes what the server says until it is muted: then the client's connection ends instead.
func answer(s, c net.Conn, mute *atomic.Bool) {
	b := make([]byte, 1<<16)
	for {
		n, err := s.Read(b)
		if n > 0 && mute.Load() {
			_ = c.Close()
			_ = s.Close()
			return
		}
		if n > 0 {
			_, _ = c.Write(b[:n])
		}
		if err != nil {
			_ = c.Close()
			return
		}
	}
}

const dueRows = 9

// claimRig is a database with nine due rows, a store beside it and a store that reaches it by a failing way.
func claimRig(t *testing.T, what string) (*Store, *Store, *way) {
	t.Helper()
	base := platformTemplate.Database(t)
	store, err := New(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	now := time.Now()
	for i := range dueRows {
		if err := store.SeedDueWork(context.Background(), storage.DueBackup, fmt.Sprint("p", i), now.Add(-time.Minute), now); err != nil {
			t.Fatal(err)
		}
	}
	w := newWay(t, base, what)
	away, err := NewWithMaxConns(w.dsn, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = away.Close() })
	return store, away, w
}

func claimBackups(store *Store, owner string, now time.Time, limit int) ([]storage.DueWork, error) {
	return store.ClaimDueWork(context.Background(), owner, now, 2*time.Minute, limit, []string{storage.DueBackup})
}

// heldRows waits until no transaction locks a row, then counts the held rows and the most attempts.
func heldRows(t *testing.T, store *Store) (held, attempts int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := store.db.ExecContext(ctx, `SELECT 1 FROM due_work FOR UPDATE`); err != nil {
		t.Fatalf("the rows stay locked: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE lease_owner IS NOT NULL), max(attempts) FROM due_work`).Scan(&held, &attempts); err != nil {
		t.Fatal(err)
	}
	return held, attempts
}

// A claim is saved or not and its answer is lost. No row is held that the server does not know of, no second batch is
// taken, nothing counts as a run, and the next claim gets every row.
func TestAClaimWhoseAnswerIsLostHoldsNoRow(t *testing.T) {
	for _, lost := range []string{"UPDATE due_work", "COMMIT"} {
		t.Run(lost, func(t *testing.T) {
			store, away, w := claimRig(t, lost)
			w.armed.Store(true)
			rows, err := claimBackups(away, "a#1", time.Now(), 3)
			if err == nil || len(rows) != 0 || w.armed.Load() {
				t.Errorf("the lost answer gave %d rows, %v", len(rows), err)
			}
			if held, attempts := heldRows(t, store); held != 0 || attempts != 0 {
				t.Errorf("%d rows are held by nobody who knows it, attempts %d", held, attempts)
			}
			if rows, err := claimBackups(store, "b#1", time.Now(), dueRows); err != nil || len(rows) != dueRows {
				t.Errorf("the next claim got %d rows, %v", len(rows), err)
			}
		})
	}
}

// When the database is gone for the giving back too, the rows wait for their lease and are then taken: none is lost.
func TestRowsThatCannotBeGivenBackAreTakenAfterTheirLease(t *testing.T) {
	store, away, w := claimRig(t, "COMMIT")
	w.cut = true
	w.armed.Store(true)
	now := time.Now()
	if rows, err := claimBackups(away, "a#1", now, 3); err == nil || len(rows) != 0 {
		t.Fatalf("the lost answer gave %d rows, %v", len(rows), err)
	}
	if held, _ := heldRows(t, store); held != 3 {
		t.Fatalf("%d rows held, want the 3 of the lost claim", held)
	}
	for _, step := range []struct {
		at   time.Time
		want int
	}{{now, dueRows - 3}, {now.Add(3 * time.Minute), dueRows}} {
		if rows, err := claimBackups(store, "b#"+step.at.String(), step.at, dueRows); err != nil || len(rows) != step.want {
			t.Errorf("a claim at %v got %d rows, %v; want %d", step.at.Sub(now), len(rows), err, step.want)
		}
	}
}

// A server that stands still between taking rows and saving them does not keep them locked: others take the rest
// at once, and the database ends its transaction.
func TestAServerThatStandsStillInAClaimLocksNoRowForGood(t *testing.T) {
	store, away, w := claimRig(t, "COMMIT")
	w.freeze = true
	w.armed.Store(true)
	ended := make(chan error, 1)
	go func() {
		_, err := claimBackups(away, "a#1", time.Now(), 3)
		ended <- err
	}()
	select {
	case <-w.frozen:
	case <-time.After(time.Minute):
		t.Fatal("the claim never came to its save")
	}
	if rows, err := claimBackups(store, "b#1", time.Now(), dueRows); err != nil || len(rows) != dueRows-3 {
		t.Errorf("beside the frozen server a claim got %d rows, %v", len(rows), err)
	}
	if held, _ := heldRows(t, store); held != dueRows-3 {
		t.Errorf("%d rows held, want only the other server's", held)
	}
	if rows, err := claimBackups(store, "b#2", time.Now(), dueRows); err != nil || len(rows) != 3 {
		t.Errorf("the frozen server's rows: %d claimed, %v", len(rows), err)
	}
	select {
	case err := <-ended:
		if err == nil {
			t.Error("the frozen claim reports success")
		}
	case <-time.After(time.Minute):
		t.Fatal("the frozen claim never returned")
	}
}

// A database that cannot save a claim (no room on its disk), at the statement or at the commit, holds no row and
// gives the server none.
func TestAClaimTheDatabaseCannotSaveLeavesTheRowsDue(t *testing.T) {
	for name, trigger := range map[string]string{
		"statement": `CREATE TRIGGER no_room BEFORE UPDATE ON due_work FOR EACH ROW EXECUTE FUNCTION no_room()`,
		"commit":    `CREATE CONSTRAINT TRIGGER no_room AFTER UPDATE ON due_work DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION no_room()`,
	} {
		t.Run(name, func(t *testing.T) { claimWithoutRoom(t, trigger) })
	}
}

func claimWithoutRoom(t *testing.T, trigger string) {
	store, now := dueStore(t), time.Now()
	if err := store.SeedDueWork(context.Background(), storage.DueBackup, "p", now.Add(-time.Minute), now); err != nil {
		t.Fatal(err)
	}
	run := func(q string) {
		if _, err := store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	run(`CREATE FUNCTION no_room() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN RAISE EXCEPTION 'could not extend file' USING ERRCODE = 'disk_full'; END $$`)
	run(trigger)
	if rows, err := claimBackups(store, "a#1", now, 3); err == nil || len(rows) != 0 {
		t.Errorf("a claim that was not saved gave %d rows, %v", len(rows), err)
	}
	if held, attempts := heldRows(t, store); held != 0 || attempts != 0 {
		t.Errorf("%d rows held, attempts %d", held, attempts)
	}
	run(`DROP TRIGGER no_room ON due_work`)
	if rows, err := claimBackups(store, "a#2", now, 3); err != nil || len(rows) != 1 {
		t.Errorf("with room again the claim got %d rows, %v", len(rows), err)
	}
}

// A kind is named in Go only: a new one needs no migration, and a server that does not know it leaves its row alone.
func TestAKindNobodyListedIsKeptAndLeftAloneByServersThatDoNotKnowIt(t *testing.T) {
	store, ctx, now := dueStore(t), context.Background(), time.Now()
	if err := store.SeedDueWork(ctx, "project", "p", now.Add(-time.Minute), now); err != nil {
		t.Fatalf("a new kind is refused: %v", err)
	}
	for _, ask := range []struct {
		kind string
		want int
	}{{storage.DueBackup, 0}, {"project", 1}} {
		if rows, err := store.ClaimDueWork(ctx, "one#1", now, time.Minute, 5, []string{ask.kind}); err != nil || len(rows) != ask.want {
			t.Errorf("a server that knows %s claimed %v, %v", ask.kind, rows, err)
		}
	}
}

// The way back drops the rows the older check refuses, and the way forward works again.
func TestTheMigrationOfAnyKindGoesBackAndForward(t *testing.T) {
	ownServer(t)
	store, ctx, now := dueStore(t), context.Background(), time.Now()
	for _, kind := range []string{storage.DueBackup, "project"} {
		if err := store.SeedDueWork(ctx, kind, "p", now, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.migrateTo(221); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT count(*) FROM due_work`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d rows after the way back, %v", left, err)
	}
	if err := store.migrateToLatest(); err != nil {
		t.Fatal(err)
	}
	if err := store.SeedDueWork(ctx, "project", "p", now, now); err != nil {
		t.Error(err)
	}
}
