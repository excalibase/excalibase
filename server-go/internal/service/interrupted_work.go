package service

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A pause, a resume or a deletion lives in the server that began it. When that server stops, its lease on the
// project ends with its connection and the row still says what was under way, with no failure on it. Every server
// looks for such rows and finishes them (EXC-1479); the lease keeps out a run that is alive. What failed, instead
// of being cut off, stays with the slower sweeps and their backoff.
const (
	interruptedLookEvery = 30 * time.Second
	// interruptedQuiet keeps a row somebody wrote a moment ago with whoever wrote it.
	interruptedQuiet = 15 * time.Second
	// interruptedAgainAfter is how long a server leaves a row alone after a try of its own.
	interruptedAgainAfter = 10 * time.Minute
	// interruptedTries bounds work that stops every server that takes it; the slower sweeps go on after that.
	interruptedTries = 3
)

// InterruptedDeletions finishes a deletion whose server stopped (ProvisioningService).
type InterruptedDeletions interface {
	FinishInterruptedDeletion(ctx context.Context, inst *domain.DatabaseInstance) error
}

// InterruptedWork finishes what a stopped server left half done.
type InterruptedWork struct {
	instances storage.InstanceStore
	pauses    IdlePauser
	resumes   IdleResumer
	deletions InterruptedDeletions
	// orgDeletes goes on with the organisations staff ordered deleted (EXC-1563); nil has none.
	orgDeletes func(ctx context.Context)
	now        func() time.Time

	mu    sync.Mutex
	tried map[string]time.Time
}

// NewInterruptedWork builds the pass; pauses and resumes are nil on an install that offers neither.
func NewInterruptedWork(instances storage.InstanceStore, pauses IdlePauser, resumes IdleResumer, deletions InterruptedDeletions) *InterruptedWork {
	return &InterruptedWork{instances: instances, pauses: pauses, resumes: resumes, deletions: deletions,
		now: time.Now, tried: map[string]time.Time{}}
}

// SetOrgDeletes wires the deletes of whole organisations.
func (w *InterruptedWork) SetOrgDeletes(goOn func(context.Context)) { w.orgDeletes = goOn }

// Start looks every 30 seconds until the returned stop is called. Deletions have a turn of their own, so a pause
// that waits for its backup holds none up. Stop does not wait: another server finishes what this one is at.
func (w *InterruptedWork) Start(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	// Not waited for: a pause that hangs keeps only itself, and the places bound how many run.
	go every(ctx, func() { go w.look(ctx, false) })
	go every(ctx, func() { w.look(ctx, true) })
	if w.orgDeletes != nil {
		go every(ctx, func() { w.orgDeletes(ctx) })
	}
	return cancel
}

func every(ctx context.Context, look func()) {
	ticker := time.NewTicker(interruptedLookEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			look()
		}
	}
}

// RunOnce looks once at everything.
func (w *InterruptedWork) RunOnce(ctx context.Context) {
	w.look(ctx, false)
	w.look(ctx, true)
	if w.orgDeletes != nil {
		w.orgDeletes(ctx)
	}
}

func (w *InterruptedWork) look(ctx context.Context, deletions bool) {
	listed, err := w.instances.FindAll()
	if err != nil {
		log.Printf("interrupted work: list projects: %v", err)
		return
	}
	for _, inst := range listed {
		if ctx.Err() != nil {
			return
		}
		if isInterruptedDeletion(inst) != deletions || !w.due(inst) {
			continue
		}
		// The list may be old by now: the ones before this one took their time.
		fresh, err := w.instances.FindByProjectID(inst.ProjectID)
		if err != nil || fresh == nil || isInterruptedDeletion(fresh) != deletions || !w.due(fresh) {
			continue
		}
		w.finish(ctx, fresh)
	}
}

// due reports a row that says work is under way, names no failure, and was not written or tried a moment ago.
func (w *InterruptedWork) due(inst *domain.DatabaseInstance) bool {
	now := w.now()
	if inst.UpdatedAt != nil && now.Sub(inst.UpdatedAt.Time) < interruptedQuiet || inst.PauseAttempts >= interruptedTries {
		return false
	}
	w.mu.Lock()
	last, tried := w.tried[inst.ProjectID]
	w.mu.Unlock()
	// Written after that try: it is a new order.
	if tried && now.Sub(last) < interruptedAgainAfter && (inst.UpdatedAt == nil || !inst.UpdatedAt.After(last)) {
		return false
	}
	switch inst.Status {
	case string(domain.StatusPausing):
		return w.pauses != nil && inst.FailureReason == "" && inst.PauseReason != pauseReasonLeftToCustomer
	case string(domain.StatusResuming):
		return w.resumes != nil && inst.FailureReason == ""
	}
	return isInterruptedDeletion(inst)
}

// isInterruptedDeletion reports a teardown without a failure, or a deletion whose stop is done and which nobody
// has scheduled yet.
func isInterruptedDeletion(inst *domain.DatabaseInstance) bool {
	return inst.Status == string(domain.StatusDeleting) && inst.DeletionError == "" ||
		inst.Status == string(domain.StatusPaused) && deletionRecorded(inst) || bareDeletionRecorded(inst)
}

func (w *InterruptedWork) finish(ctx context.Context, inst *domain.DatabaseInstance) {
	count := func() error {
		_, err := w.instances.RecordPauseAttempt(inst.ProjectID, w.now())
		return err
	}
	var err error
	switch inst.Status {
	case string(domain.StatusPausing):
		reason := inst.PauseReason
		if reason == "" {
			reason = domain.PauseReasonIdle
		}
		err = w.pauses.PauseStuck(ctx, inst.ProjectID, reason, count)
	case string(domain.StatusResuming):
		err = w.resumes.ResumeStuck(ctx, inst.ProjectID, count)
	default:
		err = w.deletions.FinishInterruptedDeletion(ctx, inst)
	}
	// Held by a run that is alive: it was not interrupted. Without a place or a lease it was not tried.
	if errors.Is(err, ErrProjectOperationRunning) || errors.Is(err, storage.ErrPoolBusy) {
		return
	}
	w.mu.Lock()
	if err == nil {
		// Its next part may be due at once: a stop that a deletion waited for.
		delete(w.tried, inst.ProjectID)
	} else {
		w.tried[inst.ProjectID] = w.now()
	}
	w.mu.Unlock()
	log.Printf("interrupted work: %s was %s and nobody was at it; finished: %t, err=%v", inst.ProjectID, inst.Status, err == nil, err)
}

// FinishInterruptedDeletion does at once what the deletion sweep would do at its next turn.
func (s *ProvisioningService) FinishInterruptedDeletion(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.Status == string(domain.StatusPaused) {
		return s.scheduleRecordedDeletion(ctx, inst.ProjectID)
	}
	if bareDeletionRecorded(inst) {
		return s.finishBareDeletion(ctx, inst.ProjectID)
	}
	now := s.deletionClock()
	return s.DeprovisionWithOptions(ctx, inst.ProjectID, DeprovisionOptions{dueAt: &now})
}

// runDeletionSteps runs the teardown to its end or its first failure, while the lease on the project is its own.
func (s *ProvisioningService) runDeletionSteps(ctx context.Context, inst *domain.DatabaseInstance, deleteBackups bool) error {
	for _, step := range s.deletionSteps(deleteBackups) {
		if err := leaseLost(ctx); err != nil {
			return err
		}
		if err := step.run(ctx, inst); err != nil {
			if leaseLost(ctx) != nil {
				return errLeaseLost
			}
			return s.recordDeletionFailure(ctx, inst, step.name, err)
		}
	}
	return nil
}
