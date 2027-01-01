package service

import (
	"context"
	"errors"
	"log"
	"runtime/debug"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// SetSchemaAnnouncer sets how the engine is told that a migration changed a project's schema, which it otherwise
// serves from its cache for thirty minutes (EXC-1612). Without one nothing is told.
func (s *MigrationService) SetSchemaAnnouncer(announce func(ctx context.Context, projectID string)) {
	s.announce = announce
}

// announceSchemaChange tells the engine beside the run, which holds the migration lock and the customer's answer: a
// bus that hangs keeps neither. A stopping pod waits for it as it waits for its runs.
func (s *MigrationService) announceSchemaChange(projectID string) {
	if s.announce == nil {
		return
	}
	s.ending.Add(1)
	go func() {
		defer s.ending.Done()
		defer func() {
			if cause := recover(); cause != nil {
				log.Printf("ERROR: announcing the schema change of %s panicked: %v\n%s", projectID, cause, debug.Stack())
			}
		}()
		s.announce(context.Background(), projectID)
	}()
}

// mayHaveChangedSchema is whether a script that ran left something behind. A failure undoes a run made as one
// transaction; any other script may have committed some of its statements before the one that failed.
func (r *migrationRun) mayHaveChangedSchema(execErr error) bool {
	var unknown *outcomeUnknownError
	return execErr == nil || !r.snapshot().Atomic || errors.As(execErr, &unknown)
}

// announceReaped tells of a dead run this replica settled, unless the database is known to have undone it.
func (s *MigrationService) announceReaped(final domain.MigrationRecord) {
	if final.ErrorMessage != interruptedByRestart+interruptedRolledBack {
		s.announceSchemaChange(final.ProjectID)
	}
}

// announceExplained tells of a run now known to have committed: the engine may have read the schema again between
// the end of the run and its commit.
func (s *MigrationService) announceExplained(projectID string, outcome schema.TransactionOutcome) {
	if outcome == schema.TransactionCommitted {
		s.announceSchemaChange(projectID)
	}
}
