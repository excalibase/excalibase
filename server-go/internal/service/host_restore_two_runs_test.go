package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1395 on a single host: a run that lost its lease ends while a second restore holds the database closed.

// askedHost answers the two pg_hba questions as the database stands.
type askedHost struct {
	*hostWorld
	onReopen func()
}

func (h *askedHost) ExecInContainerStdin(ctx context.Context, id string, cmd []string, in string) (string, error) {
	if in == reopenHBASQL && h.onReopen != nil {
		h.onReopen()
	}
	out, err := h.hostWorld.ExecInContainerStdin(ctx, id, cmd, in)
	yes := map[bool]string{true: "t\n", false: "f\n"}
	switch in {
	case hbaOpenSQL:
		return yes[!h.closed], err
	case hbaAdmittedSQL:
		return yes[!h.shut], err
	}
	return out, err
}

// stagedRun is one restore; copied runs once its safety copy is there.
type stagedRun struct {
	*DockerBackupAdapter
	// recorded runs once the copy is on the project's record too.
	copied, recorded func()
}

func (r *stagedRun) InPlaceRecoveryTarget(ctx context.Context, inst *domain.DatabaseInstance, req domain.RestoreRequest) (map[string]interface{}, error) {
	if req.BackupID != "" && r.recorded != nil {
		f := r.recorded
		r.recorded = nil
		f()
	}
	return r.DockerBackupAdapter.InPlaceRecoveryTarget(ctx, inst, req)
}

func (r *stagedRun) TakeSafetyBackup(ctx context.Context, inst *domain.DatabaseInstance) (string, error) {
	id, err := r.DockerBackupAdapter.TakeSafetyBackup(ctx, inst)
	if err == nil && r.copied != nil {
		f := r.copied
		r.copied = nil
		f()
	}
	return id, err
}

// failingReads fails the reads numbered in fail, counted from arm on.
type failingReads struct {
	storage.InstanceStore
	mu    sync.Mutex
	armed bool
	seen  int
	fail  map[int]bool
}

func (s *failingReads) FindByProjectID(id string) (*domain.DatabaseInstance, error) {
	s.mu.Lock()
	bad := false
	if s.armed {
		s.seen++
		bad = s.fail[s.seen]
	}
	s.mu.Unlock()
	if bad {
		return nil, errors.New("the platform database does not answer")
	}
	return s.InstanceStore.FindByProjectID(id)
}

func (s *failingReads) arm(on bool) { s.mu.Lock(); s.armed = on; s.mu.Unlock() }

// ownLeases gives every run a lease of its own, as each has a session of its own: the shared fixture has one
// flag, so an old run that ends would take the lease of the new one with it.
type ownLeases struct {
	*inPlaceWorld
	mu  sync.Mutex
	now int
}

func (o *ownLeases) HoldForInPlaceRestore(ctx context.Context, id string) (*domain.DatabaseInstance, func(), error) {
	inst, err := o.instances.FindByProjectID(id)
	if err != nil {
		return nil, nil, err
	}
	o.hold(true)
	o.mu.Lock()
	o.now++
	mine := o.now
	o.mu.Unlock()
	alive := func(context.Context) bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.inPlaceWorld.mu.Lock()
		defer o.inPlaceWorld.mu.Unlock()
		return o.now == mine && o.held
	}
	noteLease(ctx, alive)
	return inst, func() {
		if alive(ctx) {
			o.hold(false)
		}
	}, nil
}

func twoRuns(t *testing.T, documentDB bool, fail map[int]bool, lateReopen bool) (*hostWorld, error, error) {
	t.Helper()
	w := newHostWorld(t, documentDB)
	h := &askedHost{hostWorld: w}
	w.adapter.SetDockerClient(h)
	rows := &failingReads{InstanceStore: w.c.restorer.instances, fail: fail}
	w.c.restorer.instances = rows
	w.c.restorer.projects = &ownLeases{inPlaceWorld: w.c.world}
	restore := func(run *stagedRun) error {
		return w.c.restorer.Restore(context.Background(), run, "dk-1", w.c.request)
	}
	aStops, aGoes, aDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var aErr error
	a := &stagedRun{DockerBackupAdapter: w.adapter, recorded: func() { aStops <- struct{}{}; <-aGoes }}
	go func() { defer close(aDone); aErr = restore(a) }()
	<-aStops
	w.pass()
	if w.closed || w.rows == 0 {
		t.Fatalf("the pass did not open the database")
	}
	if lateReopen {
		// The old run finds it lost its project and opens the database, as it had closed it; that takes a while.
		h.onReopen = func() { h.onReopen = nil; aStops <- struct{}{}; <-aGoes }
		aGoes <- struct{}{}
		<-aStops
	}
	b := &stagedRun{DockerBackupAdapter: w.adapter, recorded: func() {
		rows.arm(true)
		aGoes <- struct{}{}
		<-aDone
		rows.arm(false)
	}}
	bErr := restore(b)
	w.c.restorer.newBackups.Wait()
	return w, aErr, bErr
}

func TestASecondSingleHostRestoreBesideAnOldRunReplacesOnce(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w, _, b := twoRuns(t, documentDB, nil, false)
		if w.lost != 0 || b != nil || w.removals != 1 {
			t.Errorf("control: lost %d", w.lost)
		}
	}
}

func TestADatabaseOpenedByAnOldRunThatCannotReadTheRowIsNotRemoved(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		for n := 1; n <= 3; n++ {
			w, _, b := twoRuns(t, documentDB, map[int]bool{n: true}, false)
			if w.lost != 0 {
				t.Errorf("documentdb=%v: one failed read (number %d of the old run): %d confirmed rows lost, the second restore answers %v",
					documentDB, n, w.lost, b)
			}
		}
	}
}

func TestADatabaseOpenedSlowlyByAnOldRunIsNotRemoved(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		w, _, b := twoRuns(t, documentDB, nil, true)
		if w.lost != 0 {
			t.Errorf("documentdb=%v: %d confirmed rows lost, the second restore answers %v", documentDB, w.lost, b)
		}
	}
}
