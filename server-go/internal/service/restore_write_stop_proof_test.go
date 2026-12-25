//go:build integration || live

package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1219 on real engines: rows written while a restore runs, the restore
// made to fail after the database was replaced, and every acknowledged row
// counted afterwards.

// lateFailure really replaces the database and then says it failed, once,
// so the rollback rebuilds it again.
type lateFailure struct {
	InPlaceCluster
	beforeStop, afterStop, beforeReplace func()
	afterReplace, beforeRollback         func()
	mu                                   sync.Mutex
	replaced                             int
	stoppedAt                            time.Time
	failedLate                           atomic.Bool
}

func (f *lateFailure) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	f.mu.Lock()
	later := f.replaced > 0
	f.mu.Unlock()
	// A rollback may close the rebuilt database: the figures are those of the first stop.
	if later {
		return f.InPlaceCluster.StopWrites(ctx, inst)
	}
	f.beforeStop()
	f.stoppedAt = time.Now()
	err := f.InPlaceCluster.StopWrites(ctx, inst)
	f.afterStop()
	return err
}

func (f *lateFailure) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	f.mu.Lock()
	f.replaced++
	first := f.replaced == 1
	f.mu.Unlock()
	if first {
		f.beforeReplace()
	} else {
		f.beforeRollback()
	}
	return f.InPlaceCluster.ReplaceDatabase(ctx, inst, target)
}

// AdmitCustomers fails the restore once the first rebuilt database is open: nobody writes to it before that.
// The rollback's own database is never made to fail.
func (f *lateFailure) AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error {
	err := f.InPlaceCluster.AdmitCustomers(ctx, inst)
	f.mu.Lock()
	first := f.replaced == 1
	f.mu.Unlock()
	if err == nil && first && f.failedLate.CompareAndSwap(false, true) {
		f.afterReplace()
		return errors.New("made to fail after the replace")
	}
	return err
}

// hostParts is what a single host's adapter offers a restore besides InPlaceCluster.
type hostParts interface {
	DatabaseIdentifier
	DatabaseReviver
	HostFirewallWaiter
	ReplacedDatabaseBackupper
}

// asItsAdapter gives the restore the wrapper with every optional part the adapter under it has, as the server
// gives it the adapter itself.
func asItsAdapter(f *lateFailure) InPlaceCluster {
	if parts, ok := f.InPlaceCluster.(hostParts); ok {
		return struct {
			*lateFailure
			hostParts
		}{f, parts}
	}
	identifier, identifies := f.InPlaceCluster.(DatabaseIdentifier)
	backupper, backsUp := f.InPlaceCluster.(ReplacedDatabaseBackupper)
	switch {
	case identifies && backsUp:
		return struct {
			*lateFailure
			DatabaseIdentifier
			ReplacedDatabaseBackupper
		}{f, identifier, backupper}
	case identifies:
		return struct {
			*lateFailure
			DatabaseIdentifier
		}{f, identifier}
	case backsUp:
		return struct {
			*lateFailure
			ReplacedDatabaseBackupper
		}{f, backupper}
	}
	return f
}

// writerLog is what a client was told is stored.
type writerLog struct {
	mu       sync.Mutex
	acked    []int
	next     int
	lastFail string
	at       map[int]time.Time
}

func (l *writerLog) when(id int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at[id].Format("15:04:05.000")
}

func (l *writerLog) refusal() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastFail
}

func (l *writerLog) write(insert func(id int) error) {
	l.mu.Lock()
	l.next++
	id := l.next
	l.mu.Unlock()
	err := insert(id)
	l.mu.Lock()
	defer l.mu.Unlock()
	if err == nil {
		l.acked = append(l.acked, id)
		if l.at == nil {
			l.at = map[int]time.Time{}
		}
		l.at[id] = time.Now()
		return
	}
	l.lastFail = err.Error()
}

func (l *writerLog) snapshot() []int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]int(nil), l.acked...)
}

// keepWriting inserts without a pause until the returned stop is called.
func keepWriting(l *writerLog, insert func(id int) error) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			default:
				l.write(insert)
				time.Sleep(20 * time.Millisecond)
			}
		}
	}()
	return sync.OnceFunc(func() { close(done); <-stopped })
}

type restoreRun struct {
	cluster InPlaceCluster
	project *domain.DatabaseInstance
	// insert writes one row as the customer; stored lists the ids in the database.
	insert func(container string, id int) error
	stored func(container string) map[int]bool
	// container names the project's database now.
	container func() string
	// whileStopped looks at the database with writes stopped.
	whileStopped func()
	// reached says the injected failure happened; nil is the late failure.
	reached func() bool
	// session holds one connection open: it writes row 900001, waits, and
	// writes row 900002.
	session func() error
	// openCopy restores a backup into a database of its own and names its container; nil skips that check.
	openCopy func(ctx context.Context, source *domain.DatabaseInstance, backupID string) string
}

// openSessionBeforeTheRestore starts the session and waits for its first row.
func openSessionBeforeTheRestore(t *testing.T, run restoreRun) <-chan error {
	t.Helper()
	ended := make(chan error, 1)
	go func() { ended <- run.session() }()
	deadline := time.Now().Add(time.Minute)
	for !run.stored(run.container())[900001] {
		select {
		case err := <-ended:
			t.Fatalf("the open session ended before it wrote: %v", err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("the open session wrote nothing")
		}
		time.Sleep(200 * time.Millisecond)
	}
	return ended
}

// missing counts the acknowledged rows that are not stored.
func missing(acknowledged []int, stored map[int]bool) int {
	n := 0
	for _, id := range acknowledged {
		if !stored[id] {
			n++
		}
	}
	return n
}

func requireSessionEnded(t *testing.T, run restoreRun, session <-chan error) {
	t.Helper()
	if session == nil {
		return
	}
	select {
	case err := <-session:
		if err == nil || run.stored(run.container())[900002] {
			t.Errorf("a session opened before the restore wrote after the stop: %v", err)
		}
		t.Logf("the open session was ended: %v", err)
	case <-time.After(time.Minute):
		t.Error("a session opened before the restore is still open")
	}
}

func runFailedRestore(ctx context.Context, t *testing.T, world *inPlaceWorld, restorer *InPlaceRestore, run restoreRun) {
	t.Helper()
	acked := &writerLog{}
	insert := func(id int) error { return run.insert(run.container(), id) }
	var atStop, beforeReplace, atRollback []int
	cluster := &lateFailure{InPlaceCluster: run.cluster,
		// Rows written right up to the stop.
		beforeStop: func() {
			for range 10 {
				acked.write(insert)
			}
		},
		afterStop: func() { atStop = acked.snapshot() },
		beforeReplace: func() {
			beforeReplace = acked.snapshot()
			if run.whileStopped != nil {
				run.whileStopped()
			}
		},
		afterReplace:   func() { writeToTheRebuilt(t, acked, insert) },
		beforeRollback: func() { atRollback = acked.snapshot() },
	}
	var session <-chan error
	if run.session != nil {
		session = openSessionBeforeTheRestore(t, run)
	}
	// The backup the customer asks to go back to.
	project, err := world.instances.FindByProjectID(run.project.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := run.cluster.TakeSafetyBackup(ctx, project)
	if err != nil {
		t.Fatalf("the first backup: %v", err)
	}
	for range 5 {
		acked.write(insert)
	}
	stop := keepWriting(acked, insert)
	defer stop()

	err = restorer.Restore(ctx, asItsAdapter(cluster), run.project.ProjectID,
		domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, BackupID: asked})
	ended := time.Now()
	stop()

	// First: with the failure never injected, nothing below says anything.
	reached := run.reached
	if reached == nil {
		reached = cluster.failedLate.Load
	}
	if !reached() {
		t.Fatalf("the restore never reached the step made to fail (it answered: %v)", err)
	}

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) || !strings.Contains(outcome.Public, "when writes were stopped") {
		t.Fatalf("the restore should have failed and gone back: %v", err)
	}
	t.Logf("answer: %s", outcome.Public)
	stored := run.stored(run.container())
	lost, allAcked := missing(beforeReplace, stored), acked.snapshot()
	t.Logf("acknowledged before the replace: %d, lost: %d; acknowledged in all: %d, not stored: %d; stop to end %s; last refusal: %s",
		len(beforeReplace), lost, len(allAcked), missing(allAcked, stored), ended.Sub(cluster.stoppedAt).Round(time.Second), acked.lastFail)
	// The writer may have had one row on its way when the stop landed.
	if len(beforeReplace) > len(atStop)+1 {
		t.Errorf("%d rows were acknowledged with writes stopped", len(beforeReplace)-len(atStop))
	}
	if len(beforeReplace) < 15 || lost != 0 {
		t.Errorf("%d of %d rows acknowledged before the replace are gone", lost, len(beforeReplace))
	}
	requireSessionEnded(t, run, session)
	requireWritesOpen(t, world, run)
	if run.openCopy != nil {
		requireLateRowsKept(ctx, t, world, run, outcome.Public,
			lateRows{ids: after(allAcked, beforeReplace), rebuilt: len(after(atRollback, beforeReplace)), log: acked})
		requireSavedCopyHoldsLaterRows(ctx, t, world, restorer, run)
		requireStoppedProjectIsClosed(ctx, t, world, restorer, run)
	}
}

// requireWritesOpen: the database takes writes, and the project no longer says they are stopped.
// writableChecks keeps one row id per look: a database is looked at more than once.
var writableChecks atomic.Int64

func requireWritesOpen(t *testing.T, world *inPlaceWorld, run restoreRun) {
	t.Helper()
	if err := run.insert(run.container(), int(1_000_000+writableChecks.Add(1))); err != nil {
		t.Errorf("the database takes no writes after the restore: %v", err)
	}
	row, err := world.instances.FindByProjectID(run.project.ProjectID)
	if err != nil || row == nil {
		t.Fatalf("read the project: %v", err)
	}
	if writesStoppedOn(row) {
		t.Error("the project still says its writes are stopped")
	}
}

func storedIDs(out string) map[int]bool {
	ids := map[int]bool{}
	for _, field := range strings.Fields(out) {
		if id, err := strconv.Atoi(field); err == nil {
			ids[id] = true
		}
	}
	return ids
}

// A part of the adapter the wrapper hides is a step the restore under test never takes.
func TestTheFailureWrapperHidesNoPartOfItsAdapter(t *testing.T) {
	parts := map[string]func(InPlaceCluster) bool{
		"DatabaseIdentifier":        func(c InPlaceCluster) bool { _, ok := c.(DatabaseIdentifier); return ok },
		"DatabaseReviver":           func(c InPlaceCluster) bool { _, ok := c.(DatabaseReviver); return ok },
		"HostFirewallWaiter":        func(c InPlaceCluster) bool { _, ok := c.(HostFirewallWaiter); return ok },
		"ReplacedDatabaseBackupper": func(c InPlaceCluster) bool { _, ok := c.(ReplacedDatabaseBackupper); return ok },
	}
	for _, adapter := range []InPlaceCluster{&DockerBackupAdapter{}, &K8sBackupAdapter{}, &MySQLBackupAdapter{}, &HostMySQLBackupAdapter{}} {
		wrapped := asItsAdapter(&lateFailure{InPlaceCluster: adapter})
		for name, has := range parts {
			if has(adapter) && !has(wrapped) {
				t.Errorf("%T is a %s, and its wrapper is not", adapter, name)
			}
		}
	}
}
