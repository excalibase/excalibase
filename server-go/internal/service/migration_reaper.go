package service

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// reapAttemptTimeout bounds one look into a project's database for a dead run's sessions.
const reapAttemptTimeout = 30 * time.Second

// ReapInterval is how often the leader looks for runs whose owner stopped.
const ReapInterval = 30 * time.Second

// reapedBackend is a database session of a dead run that the reaper ended, and what it was doing.
type reapedBackend struct{ State string }

// working is a state in which a session holds an open statement or transaction: ending it rolls the work back.
func (b reapedBackend) working() bool {
	return slices.Contains([]string{"active", "idle in transaction", "idle in transaction (aborted)"}, b.State)
}

// terminateBackends is the one statement that ends a run's sessions: found by the tag the run gave them, never by a
// process id kept in a record, which another session may hold by now. The session of the reaper itself is left out.
const terminateBackends = `SELECT state, pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = $1 AND pid <> pg_backend_pid()`

func (s *MigrationService) terminatePostgresBackends(ctx context.Context, inst *domain.DatabaseInstance, tag string) ([]reapedBackend, error) {
	db, err := s.openTenantDB(inst, "")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(ctx, reapAttemptTimeout)
	defer cancel()
	rows, err := db.QueryContext(ctx, terminateBackends, tag)
	if err != nil {
		return nil, fmt.Errorf("end the sessions of a dead migration: %w", err)
	}
	defer rows.Close()
	var ended []reapedBackend
	for rows.Next() {
		var state *string
		var terminated bool
		if err := rows.Scan(&state, &terminated); err != nil {
			return nil, err
		}
		if terminated {
			ended = append(ended, reapedBackend{State: derefState(state)})
		}
	}
	return ended, rows.Err()
}

func derefState(state *string) string {
	if state == nil {
		return ""
	}
	return *state
}

// ReapOnce settles every RUNNING record whose owner stopped beating for the lease: it ends the run's sessions in the
// project's database, which frees the migration lock, and records FAILED with what is known. A run of this replica,
// or one whose heartbeat is inside the lease, is left alone; a database that cannot be reached leaves its record
// RUNNING for the next pass, never guessed. Only the leader calls it. It returns how many records it settled.
func (s *MigrationService) ReapOnce(ctx context.Context) (int, error) {
	running, err := s.history.ListRunning(ctx)
	if err != nil {
		return 0, fmt.Errorf("list running migrations: %w", err)
	}
	settled := 0
	for _, record := range running {
		if !s.orphaned(record) {
			continue
		}
		done, err := s.reap(ctx, record)
		if err != nil {
			log.Printf("WARN: migration %s of %s is not heard from and could not be settled yet: %v", record.ID, record.ProjectID, err)
			continue
		}
		if done {
			settled++
		}
	}
	return settled, nil
}

// orphaned is a RUNNING record nobody beats for: not run by this replica, and silent for longer than the lease.
func (s *MigrationService) orphaned(record domain.MigrationRecord) bool {
	if s.holdsRun(record.ID) {
		return false
	}
	beat := record.StartedAt
	if record.HeartbeatAt != nil {
		beat = record.HeartbeatAt
	}
	return beat == nil || s.now().Sub(beat.Time) > s.leaseTTL
}

func (s *MigrationService) reap(ctx context.Context, listed domain.MigrationRecord) (bool, error) {
	// The list may be a moment old: the owner could have settled or beaten since, and then nothing is ended.
	record, err := s.history.Get(ctx, listed.ProjectID, listed.ID)
	if err != nil || record == nil || record.Status != migrationStatusRunning || !s.orphaned(*record) {
		return false, err
	}
	inst, ended, err := s.endSessions(ctx, *record)
	if err != nil {
		return false, err
	}
	// The owner may have saved its transaction since the read above; with its sessions gone this read is the last word.
	record, err = s.history.Get(ctx, listed.ProjectID, listed.ID)
	if err != nil || record == nil || record.Status != migrationStatusRunning {
		return false, err
	}
	final := s.interrupted(ctx, inst, *record, ended)
	settled, err := s.history.SettleRead(ctx, final, record.TransactionID)
	if settled {
		s.announceReaped(final)
	}
	return settled, err
}

const interruptedByRestart = "The migration was interrupted when the service restarted. "

// interrupted is the final record of a dead run. A run that saved its transaction may have sent COMMIT, so only the
// database says what became of it. One without never sent it, and ending a working session rolls it back; a record
// of a release that saved nothing cannot tell the two apart, so no rollback is claimed for it.
func (s *MigrationService) interrupted(ctx context.Context, inst *domain.DatabaseInstance, record domain.MigrationRecord, ended []reapedBackend) domain.MigrationRecord {
	final := record
	final.Status = migrationStatusFailed
	outcome := interruptedPartial
	switch {
	case record.TransactionID != "":
		return s.askedAfterInterrupt(ctx, inst, final)
	case record.Atomic && record.SavesTransaction && slices.ContainsFunc(ended, reapedBackend.working):
		outcome = interruptedRolledBack
	}
	final.ErrorMessage, final.Output = interruptedByRestart+outcome, interruptedByRestart+outcome
	return final
}

// askedAfterInterrupt settles by the database's answer. Without one the record keeps the transaction, to be asked
// about again when its version is planned or run.
func (s *MigrationService) askedAfterInterrupt(ctx context.Context, inst *domain.DatabaseInstance, final domain.MigrationRecord) domain.MigrationRecord {
	answer := schema.TransactionUnknown
	if inst != nil {
		answer = s.ask(ctx, inst, schema.TransactionRef{ID: final.TransactionID, Database: final.TransactionDatabase})
	}
	switch answer {
	case schema.TransactionCommitted:
		applyOutcome(&final, answer)
	case schema.TransactionAborted:
		final.ErrorMessage, final.Output = interruptedByRestart+interruptedRolledBack, interruptedByRestart+interruptedRolledBack
	default:
		final.OutcomeUnknown = true
		final.ErrorMessage, final.Output = interruptedByRestart+commitUnanswered, interruptedByRestart+commitUnanswered
		return final
	}
	final.TransactionID, final.TransactionDatabase = "", ""
	return final
}

// endSessions ends what a dead run left in its project's database, and answers that database: nil for a project that
// no longer exists, which has nothing to end.
func (s *MigrationService) endSessions(ctx context.Context, record domain.MigrationRecord) (*domain.DatabaseInstance, []reapedBackend, error) {
	inst, err := s.store.FindByProjectID(record.ProjectID)
	if err != nil {
		return nil, nil, fmt.Errorf(readProjectFailed, record.ProjectID, err)
	}
	if inst == nil {
		return nil, nil, nil
	}
	ended, err := s.terminate(ctx, inst, migrationTag(record.ID))
	return inst, ended, err
}

// ReapLeader says whether this replica leads: only the leader reaps.
type ReapLeader interface {
	IsLeader(ctx context.Context) (bool, error)
}

// StartReaper reaps every interval while this replica leads, and returns the call that stops it.
func (s *MigrationService) StartReaper(ctx context.Context, leader ReapLeader, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			s.reapIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		cancel()
		<-stopped
	}
}

func (s *MigrationService) reapIfLeader(ctx context.Context, leader ReapLeader) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("migration reaper: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if n, err := s.ReapOnce(ctx); err != nil {
		log.Printf("migration reaper: %v", err)
	} else if n > 0 {
		log.Printf("migration reaper: settled %d interrupted migration(s)", n)
	}
}
