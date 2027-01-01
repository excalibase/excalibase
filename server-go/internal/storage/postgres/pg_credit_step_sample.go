package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/metrics"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// stepSampleLimit is how long the sample inside a step may take in all, stepStatementLimit one statement of it: others
// of the org wait for the step meanwhile.
var (
	stepSampleLimit    = time.Second
	stepStatementLimit = 500 * time.Millisecond
)

var errOrgLockBusy = errors.New("another step of the org holds its lock")

// samplesSteps says whether a step of the org is sampled. A step asks once, before it locks a row: the answer can
// change while it runs, and the sample relies on the org lock the step took because of it.
func (s *Store) samplesSteps(ctx context.Context, orgID string) bool {
	return orgID != "" && s.budget.Observes(ctx)
}

// sampleInStep samples the org inside the step's own transaction: before the step changes anything, so what it stops
// counts for the slot it ran in, and once it has written its change, so the two are saved together and a pause ends the
// bill, and a resume begins it, at the moment of the step. The caller holds the org lock. It never fails the step: an
// error rolls back to a savepoint, is logged and counted, and is left to a later sample.
func (s *Store) sampleInStep(ctx context.Context, tx planbudget.Querier, orgID string) bool {
	if _, err := tx.ExecContext(ctx, `SAVEPOINT step_sample`); err != nil {
		stepSampleFailed(orgID, err)
		return false
	}
	if err := s.writeStepSample(ctx, limitedQuerier{tx: tx, until: time.Now().Add(stepSampleLimit)}, orgID); err != nil {
		stepSampleFailed(orgID, err)
		if _, rollbackErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT step_sample`); rollbackErr != nil {
			log.Printf("WARN: credit meter: roll back the sample in a step for %s: %v", orgID, rollbackErr)
		}
		return false
	}
	return true
}

// writeStepSample writes the sample and ends its savepoint. The statement limit is put back before that, so neither the
// limit nor an error about it reaches the step. Closed slots are left to the other samples.
func (s *Store) writeStepSample(ctx context.Context, q planbudget.Querier, orgID string) error {
	if _, err := q.ExecContext(ctx, `SELECT set_config('statement_timeout', $1, true)`, fmt.Sprint(stepStatementLimit.Milliseconds())); err != nil {
		return fmt.Errorf("limit the sample: %w", err)
	}
	if _, _, err := s.sampleOpenSlot(ctx, q, orgID, requireAsleep); err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx, `SET LOCAL statement_timeout TO DEFAULT`); err != nil {
		return fmt.Errorf("lift the sample's limit: %w", err)
	}
	if _, err := q.ExecContext(ctx, `RELEASE SAVEPOINT step_sample`); err != nil {
		return fmt.Errorf("keep the sample: %w", err)
	}
	return nil
}

func stepSampleFailed(orgID string, err error) {
	log.Printf("WARN: credit meter: sample in a step for %s: %v; a later sample covers it", orgID, err)
	metrics.CountCreditMeterEvent(metrics.CreditMeterFailedStepSample)
}

// sampleStepOrLater is sampleInStep for a step that no sample follows by itself.
func (s *Store) sampleStepOrLater(ctx context.Context, tx planbudget.Querier, orgID string) {
	if !s.sampleInStep(ctx, tx, orgID) {
		s.sampleAfterStep(orgID)
	}
}

// sampleFailedUpgrade samples the org of a database whose upgrade ended FAILED: it holds nothing from then on. That
// write holds the row but not the org lock, so the lock is only tried: waiting for it here would turn the lock order round.
func (s *Store) sampleFailedUpgrade(ctx context.Context, tx *sql.Tx, projectID, status string) error {
	if status != string(domain.StageFailed) || !s.budget.Observes(ctx) {
		return nil
	}
	orgID, err := projectOrg(tx, projectID)
	if errors.Is(err, storage.ErrProjectNotFound) || (err == nil && orgID == "") {
		return nil
	}
	if err != nil {
		return err
	}
	var free bool
	if err := tx.QueryRowContext(ctx, tryOrgLockSQL, planbudget.OrgLockSpace, orgID).Scan(&free); err != nil {
		return fmt.Errorf("try the org lock after an upgrade: %w", err)
	}
	if !free {
		stepSampleFailed(orgID, errOrgLockBusy)
		s.sampleAfterStep(orgID)
		return nil
	}
	s.sampleStepOrLater(ctx, tx, orgID)
	return nil
}

// limitedQuerier starts no statement once its time is over. A statement under way is ended by the database instead: a
// context that ends meanwhile would cost the step its connection, one that ended before never reaches it.
type limitedQuerier struct {
	tx    planbudget.Querier
	until time.Time
}

func (l limitedQuerier) within(ctx context.Context) context.Context {
	if time.Now().Before(l.until) {
		return ctx
	}
	ended, end := context.WithCancel(ctx)
	end()
	return ended
}

func (l limitedQuerier) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	return l.tx.ExecContext(l.within(ctx), query, args...)
}

func (l limitedQuerier) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return l.tx.QueryContext(l.within(ctx), query, args...)
}

func (l limitedQuerier) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return l.tx.QueryRowContext(l.within(ctx), query, args...)
}
