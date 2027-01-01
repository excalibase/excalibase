package service

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// What a customer reads about a run whose COMMIT got no answer.
const (
	lostContactFirst = "The service lost contact with its own database during the migration. "
	commitUnanswered = "The database did not confirm the commit, and could not yet say whether it happened, " +
		"so the migration may or may not have been applied. Run or plan this version again to have it checked. " +
		"If it cannot be checked, look at your schema and data: if the change is there, do not run it again; " +
		"if it is not, run it under a new version."
	commitRolledBack = "The database did not confirm the commit and reports that it was rolled back. " +
		"Nothing was applied. Run it again."
)

// outcomeUnknownError is a run whose COMMIT got no answer the database could explain, whatever stopped it.
type outcomeUnknownError struct {
	lostContact bool
	transaction schema.TransactionRef
}

func (e *outcomeUnknownError) Error() string {
	return afterLostContact(e.lostContact, commitUnanswered)
}

func afterLostContact(lost bool, sentence string) string {
	if lost {
		return lostContactFirst + sentence
	}
	return sentence
}

// explainLostCommit is the sentence for a run whose COMMIT got no answer, or nil for any other failure.
func explainLostCommit(execErr error, lostContact bool) error {
	var unanswered *schema.CommitUnknownError
	if errors.As(execErr, &unanswered) {
		return &outcomeUnknownError{lostContact: lostContact, transaction: unanswered.Transaction}
	}
	var rolledBack *schema.CommitRolledBackError
	if errors.As(execErr, &rolledBack) {
		return errors.New(afterLostContact(lostContact, commitRolledBack))
	}
	return nil
}

// keepTransaction puts on the record of an unexplained run what the database can be asked about later.
func keepTransaction(record *domain.MigrationRecord, execErr error) {
	var unknown *outcomeUnknownError
	if errors.As(execErr, &unknown) {
		record.OutcomeUnknown = true
		record.TransactionID, record.TransactionDatabase = unknown.transaction.ID, unknown.transaction.Database
	}
}

// mayHaveApplied is whether a run of the version ended without anyone knowing if it committed.
func mayHaveApplied(history []domain.MigrationRecord, version string) bool {
	return slices.ContainsFunc(history, func(r domain.MigrationRecord) bool { return r.OutcomeUnknown && r.Version == version })
}

// explainedHistory is the history after the project's database has been asked about every unexplained run of the
// versions. A run it cannot speak for stays unexplained.
func (s *MigrationService) explainedHistory(ctx context.Context, inst *domain.DatabaseInstance, versions ...string) ([]domain.MigrationRecord, error) {
	history, err := s.history.List(ctx, inst.ProjectID)
	if err != nil {
		return nil, err
	}
	settled := false
	for _, record := range history {
		if !record.OutcomeUnknown || record.TransactionID == "" || !slices.Contains(versions, record.Version) {
			continue
		}
		outcome := s.ask(ctx, inst, schema.TransactionRef{ID: record.TransactionID, Database: record.TransactionDatabase})
		if outcome == schema.TransactionUnknown {
			continue
		}
		applyOutcome(&record, outcome)
		// False is another replica having explained it meanwhile; the list is read again either way.
		explained, err := s.history.Resolve(ctx, record)
		if err != nil {
			return nil, err
		}
		if explained {
			s.announceExplained(inst.ProjectID, outcome)
		}
		settled = true
	}
	if !settled {
		return history, nil
	}
	return s.history.List(ctx, inst.ProjectID)
}

// applyOutcome writes what the database said over a record whose outcome was unknown.
func applyOutcome(record *domain.MigrationRecord, outcome schema.TransactionOutcome) {
	record.OutcomeUnknown = false
	if outcome != schema.TransactionCommitted {
		record.ErrorMessage, record.Output = commitRolledBack, commitRolledBack
		return
	}
	record.Status, record.ErrorMessage, record.Output = migrationStatusApplied, "", "ok"
	if record.StartedAt != nil {
		applied := record.StartedAt.Time.Add(time.Duration(record.ExecutionTimeMs) * time.Millisecond)
		record.AppliedAt = &domain.UTCTime{Time: applied}
	}
}

// openAskingDB opens the project's database to ask about a transaction. The migration's own limit on a read is far
// too long for that: a server that stays connected and answers nothing would hold a plan, or the migration lock.
func (s *MigrationService) openAskingDB(inst *domain.DatabaseInstance) (*sql.DB, error) {
	return s.openTenantDBWithin(inst, "", projectdb.ProbeIOTimeout)
}

func (s *MigrationService) askPostgres(ctx context.Context, inst *domain.DatabaseInstance, ref schema.TransactionRef) schema.TransactionOutcome {
	db, err := s.openAskingDB(inst)
	if err != nil {
		log.Printf("WARN: transaction %s of %s: its database could not be opened to ask: %v", ref.ID, inst.ProjectID, err)
		return schema.TransactionUnknown
	}
	defer db.Close()
	return schema.AskTransaction(ctx, db, ref)
}
