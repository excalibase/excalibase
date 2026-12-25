package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
)

// migrationTagPrefix starts the application_name of every database session of a migration run.
const migrationTagPrefix = "excalibase-migration:"

// migrationTag names the sessions of one run. The reaper finds a dead run's statement by it, never by a process id,
// which another session could have taken since.
func migrationTag(id string) string { return migrationTagPrefix + id }

// saveTransaction keeps the transaction of a run before its COMMIT is sent.
type saveTransaction func(context.Context, schema.TransactionRef) error

// migrationSession is a project's database held for one run: its migration lock, and the connections the script
// runs on. Tests replace it with one that needs no database.
type migrationSession interface {
	// Tag names the lock's session and the script's, so the reaper can end them.
	Tag(ctx context.Context, tag string) error
	// Exec runs the script, each statement under limit. A script run as one transaction hands it to save before
	// its COMMIT, and does not commit when save fails.
	Exec(ctx context.Context, req domain.MigrationRequest, limit time.Duration, save saveTransaction) error
	// Close gives the lock back and closes the connections.
	Close()
}

type postgresSession struct {
	svc   *MigrationService
	inst  *domain.DatabaseInstance
	db    *sql.DB
	lock  *migrationLock
	runDB *sql.DB
}

// openPostgresSession opens the project's database and takes its migration lock. A lock held by another migration is
// ErrMigrationBusy; one that failed another way is a *lockFailure.
func (s *MigrationService) openPostgresSession(ctx context.Context, inst *domain.DatabaseInstance) (migrationSession, error) {
	db, err := s.openTenantDB(inst, "")
	if err != nil {
		return nil, err
	}
	lock, err := s.lockMigrations(ctx, db)
	if err != nil {
		_ = db.Close()
		if errors.Is(err, ErrMigrationBusy) {
			return nil, err
		}
		return nil, &lockFailure{err: err}
	}
	return &postgresSession{svc: s, inst: inst, db: db, lock: lock}, nil
}

func (p *postgresSession) Tag(ctx context.Context, tag string) error {
	if err := p.lock.tag(ctx, tag); err != nil {
		return fmt.Errorf("name the lock session: %w", err)
	}
	runDB, err := p.svc.openTenantDB(p.inst, tag)
	if err != nil {
		return err
	}
	p.runDB = runDB
	return nil
}

// Exec runs a versioned script as one transaction, so a failure leaves nothing and its version stays free; an
// unversioned one runs as it always has. Runs as excalibase_app (non-superuser). lib/pq sends the whole SQL as a
// simple query, so a multi-statement script is one implicit transaction, and waits for locks as SQL run from Studio
// does (EXC-934).
func (p *postgresSession) Exec(ctx context.Context, req domain.MigrationRequest, limit time.Duration, save saveTransaction) error {
	if p.runDB == nil {
		return errors.New("the migration session was not named")
	}
	var err error
	if req.Version != "" && !schema.IsSingleConcurrentStatement(req.SQL) {
		locks := p.svc.locks.AskingOn(func() (*sql.DB, error) { return p.svc.openAskingDB(p.inst) }).SavingBeforeCommit(save)
		_, err = locks.ExecPostgresAtomicWithin(ctx, p.runDB, req.SQL, limit)
	} else {
		_, err = p.svc.locks.ExecPostgresWithin(ctx, p.runDB, req.SQL, limit)
	}
	return err
}

func (p *postgresSession) Close() {
	p.lock.release(context.Background())
	if p.runDB != nil {
		_ = p.runDB.Close()
	}
	_ = p.db.Close()
}
