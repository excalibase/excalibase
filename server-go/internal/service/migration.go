package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

// MigrationStatementTimeout bounds each statement of a customer migration. It
// replaces the plan's short limit (15 s on the Free plan) for the migration only; the
// SQL editor and the API keep their own. It stays under the 100 s after which Cloudflare
// closes a proxied request: a longer one would end in an edge 524 page while the SQL keeps
// running, never in the plain sentence. Longer migrations need to run in the background (EXC-1155).
const MigrationStatementTimeout = 90 * time.Second

type MigrationService struct {
	store         storage.InstanceStore
	vault         vaultclient.VaultClient
	history       *MigrationHistory
	overrides     dsnOverrides
	now           func() time.Time
	queueWait     time.Duration
	recordBackoff time.Duration
	recordTimeout time.Duration
	locks         schema.LockPolicy
	// statementTimeout is how long one statement of a migration may run.
	statementTimeout time.Duration
}

// dsnOverrides lets local dev point the tenant connection at a port-forward
// (SCHEMA_DB_HOST/PORT/SSLMODE), mirroring the schema handler.
type dsnOverrides struct {
	host    string
	port    string
	sslmode string
}

func NewMigrationService(store storage.InstanceStore, vault vaultclient.VaultClient, history *MigrationHistory) *MigrationService {
	return &MigrationService{
		store:         store,
		vault:         vault,
		history:       history,
		now:           time.Now,
		queueWait:     migrationQueueWait,
		recordBackoff: recordWait,
		recordTimeout: recordAttemptTimeout,
		locks:         schema.DefaultLockPolicy(),

		statementTimeout: MigrationStatementTimeout,
		overrides: dsnOverrides{
			host:    os.Getenv("SCHEMA_DB_HOST"),
			port:    os.Getenv("SCHEMA_DB_PORT"),
			sslmode: os.Getenv("SCHEMA_DB_SSLMODE"),
		},
	}
}

// WithLockPolicy sets how long a migration waits for a lock and how often it is retried.
func (s *MigrationService) WithLockPolicy(policy schema.LockPolicy) *MigrationService {
	s.locks = policy
	return s
}

// withProjectSSLMode lets a single host's own row state that it serves no TLS.
func withProjectSSLMode(o dsnOverrides, inst *domain.DatabaseInstance) dsnOverrides {
	o.sslmode = projectdb.OverridesFor(projectdb.Overrides{SSLMode: o.sslmode, SingleHost: projectdb.OverridesFromEnv().SingleHost}, inst).SSLMode
	return o
}

// buildTenantDSN composes a lib/pq connection string from vault credentials.
// An explicit host override (local dev port-forward) flips sslmode to disable
// unless a mode is given.
func buildTenantDSN(creds map[string]string, o dsnOverrides) (string, error) {
	return projectdb.DSNFor(creds, projectdb.Overrides{Host: o.host, Port: o.port, SSLMode: o.sslmode})
}

// openTenantDB opens a connection to the project's database as the non-superuser
// excalibase_app role, using credentials from vault. This is the same role the
// schema editor and data plane use — it holds CREATE on the database (so DDL
// migrations work) but is NOT a superuser, so COPY ... TO PROGRAM and other
// OS-level escapes are rejected by Postgres (SEC-C2).
func (s *MigrationService) openTenantDB(inst *domain.DatabaseInstance) (*sql.DB, error) {
	projectID := inst.ProjectID
	creds, err := s.vault.Get(fmt.Sprintf("projects/%s/credentials/excalibase_app", projectID))
	if err != nil {
		return nil, fmt.Errorf("read excalibase_app credentials: %w", err)
	}
	dsn, err := buildTenantDSN(creds, withProjectSSLMode(s.overrides, inst))
	if err != nil {
		return nil, err
	}
	// The migration sets its own statement timeout (MigrationStatementTimeout); the read bound is longer still.
	db, err := projectdb.OpenPostgres(dsn, projectdb.MigrationIOTimeout)
	if err != nil {
		return nil, fmt.Errorf("open tenant connection: %w", err)
	}
	return db, nil
}

// ApplyMigration runs a migration and records the attempt. A versioned one is refused, running nothing, when its
// version is already applied (ErrMigrationApplied) or was applied with other SQL (ErrMigrationDrift); a failed run is
// rolled back by the database and kept as a FAILED record, which holds no version.
func (s *MigrationService) ApplyMigration(ctx context.Context, projectID string, req domain.MigrationRequest) (*domain.MigrationRecord, error) {
	version, err := normalizeVersion(req.Version)
	if err != nil {
		return nil, err
	}
	req.Version = version
	if err := refuseUnsafeScript(req.Version, req.SQL); err != nil {
		return nil, err
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf(errProjectNotFoundFmt, projectID)
	}

	db, err := s.openTenantDB(inst)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	release, lockErr := s.lockMigrations(ctx, db)
	if errors.Is(lockErr, ErrMigrationBusy) {
		return nil, lockErr
	}
	if lockErr == nil {
		defer release()
		if err := s.refuseRepeat(ctx, projectID, req); err != nil {
			return nil, err
		}
	}

	now := s.now()
	advice, _ := migrationAdvice(inst.DBType, req.SQL, true)

	start := time.Now()
	execErr := lockErr
	if execErr == nil {
		// Runs as excalibase_app (non-superuser). lib/pq sends the whole SQL as a simple query, so a
		// multi-statement migration is one implicit transaction, and waits for locks as SQL run from Studio does (EXC-934).
		_, execErr = s.execScript(ctx, db, req)
	}
	elapsed := time.Since(start).Milliseconds()
	advice, safeSQL := finalAdvice(ctx, inst.DBType, req.SQL, advice, execErr)

	record := &domain.MigrationRecord{
		ProjectID:       projectID,
		Version:         req.Version,
		Name:            req.Name,
		Description:     req.Description,
		SQL:             req.SQL,
		ExecutionTimeMs: elapsed,
		Checksum:        migrationChecksum(req.SQL),
		AppliedBy:       req.AppliedBy,
		Advice:          advice,
		SafeSQL:         safeSQL,
	}
	settleRecord(record, execErr, now)

	if err := s.recordWithRetry(ctx, now, record); err != nil {
		log.Printf("ERROR: migration %q of %s ran (%s) but its record was not saved: %v", req.Version, projectID, record.Status, err)
		if record.Status == migrationStatusApplied {
			return nil, NotRecordedError(req.Version, record.Checksum)
		}
	}

	return record, nil
}

// recordWithRetry saves the record on a context the caller cannot cancel, a few times with a growing wait, each
// attempt within its own timeout: it runs under the migration lock, and a migration that ran must not be left out of
// the history. A retry keeps the id of the attempt before it, so a save whose reply was lost is not written twice.
func (s *MigrationService) recordWithRetry(ctx context.Context, now time.Time, record *domain.MigrationRecord) error {
	detached := context.WithoutCancel(ctx)
	wait := s.recordBackoff
	var err error
	for attempt := 0; attempt < recordAttempts; attempt++ {
		err = s.recordOnce(detached, now, record)
		if err == nil {
			return nil
		}
		time.Sleep(wait)
		wait *= 2
	}
	record.ID = ""
	return err
}

func (s *MigrationService) recordOnce(detached context.Context, now time.Time, record *domain.MigrationRecord) error {
	attemptCtx, cancel := context.WithTimeout(detached, s.recordTimeout)
	defer cancel()
	return s.history.Record(attemptCtx, now, record)
}

func settleRecord(record *domain.MigrationRecord, execErr error, now time.Time) {
	if execErr == nil {
		record.Status = migrationStatusApplied
		record.Output = "ok"
		record.AppliedAt = &domain.UTCTime{Time: now}
		return
	}
	record.Status = migrationStatusFailed
	record.ErrorMessage = execErr.Error()
	record.Output = execErr.Error()
	var busy *schema.LockBusyError
	if errors.As(execErr, &busy) {
		record.Guide = busy.Guide
	}
}

// execScript runs a versioned script as one transaction, so a failure leaves nothing and its version stays free;
// an unversioned one runs as it always has.
func (s *MigrationService) execScript(ctx context.Context, db *sql.DB, req domain.MigrationRequest) (int64, error) {
	if req.Version != "" && !schema.IsSingleConcurrentStatement(req.SQL) {
		return s.locks.ExecPostgresAtomicWithin(ctx, db, req.SQL, s.statementTimeout)
	}
	return s.locks.ExecPostgresWithin(ctx, db, req.SQL, s.statementTimeout)
}

func (s *MigrationService) refuseRepeat(ctx context.Context, projectID string, req domain.MigrationRequest) error {
	if req.Version == "" {
		return nil
	}
	history, err := s.history.List(ctx, projectID)
	if err != nil {
		return err
	}
	return refuseRepeat(history, req)
}

// finalAdvice is the advice and script to hand back once the migration has run. Advice read before it ran may offer
// to run a statement as a batched backfill, and a rewritten script; both would apply a bulk data change a second time
// if it had landed. The warning always stays; the offer and a script holding a bulk change stay only when the database
// server refused a script of one statement. A lost connection, a cancelled request, or a script of several statements
// (MySQL DDL commits by itself, a Postgres script can hold its own COMMIT) may be applied, wholly or in part.
func finalAdvice(ctx context.Context, dbType domain.DatabaseType, sql string, advice []migrationcheck.Finding, execErr error) ([]migrationcheck.Finding, string) {
	outcome := migrationcheck.OutcomeUnknown
	switch {
	case execErr == nil:
		outcome = migrationcheck.OutcomeRan
	case ctx.Err() == nil && schema.ServerReported(execErr):
		outcome = migrationcheck.OutcomeRefused
	}
	settled := migrationcheck.ForOutcome(advice, outcome)
	return settled, migrationcheck.SafeScriptAfter(sql, settled, outcome)
}

// migrationEngine is the dialect a project's SQL is read in.
func migrationEngine(dbType domain.DatabaseType) migrationcheck.Engine {
	if dbType == domain.MySQL {
		return migrationcheck.MySQL
	}
	return migrationcheck.Postgres
}

// migrationAdvice reads sql for what it would lock or break, and the script
// with each flagged statement made safe. It only reads text: nothing runs.
func migrationAdvice(dbType domain.DatabaseType, sql string, offerBackfill bool) ([]migrationcheck.Finding, string) {
	advice := migrationcheck.AnalyzeWith(migrationEngine(dbType), sql, migrationcheck.Options{OfferBackfill: offerBackfill})
	return advice, migrationcheck.SafeScript(sql, advice)
}

func (s *MigrationService) ListMigrations(ctx context.Context, projectID string) ([]domain.MigrationRecord, error) {
	return s.history.List(ctx, projectID)
}

// NotRecordedError says a migration ran and its record was lost. The warning and the checksum come before the
// version, so a cut of the message at the handler's limit takes only the end of the version.
func NotRecordedError(version, checksum string) error {
	return fmt.Errorf("%w: do not run it again; checksum %s; version %q", ErrMigrationNotRecorded, checksum, version)
}
