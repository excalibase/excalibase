package service

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/migrationcheck"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"
)

const (
	// MigrationBackgroundTimeout is how long a migration may run in the background, for every plan; it sets both the
	// limit of each statement and of the whole run. MIGRATION_BACKGROUND_TIMEOUT changes it.
	MigrationBackgroundTimeout = 15 * time.Minute
	// MigrationSyncWait is how long a request waits for its migration before it answers 202 and leaves it running.
	// It is under Studio's 30 s client timeout.
	MigrationSyncWait = 20 * time.Second
	// migrationHeartbeatEvery and migrationLeaseTTL: the run writes a heartbeat every 30 s, and the reaper takes a
	// run for dead when none came for 90 s (the numbers of an app deploy's claim).
	migrationHeartbeatEvery = 30 * time.Second
	migrationLeaseTTL       = 90 * time.Second
	// migrationMaxRuns caps the migrations one replica runs at once.
	migrationMaxRuns = 8
	// migrationRunGrace is how long past the limit a run's context lives, so the database's own timeout answers first.
	migrationRunGrace = 30 * time.Second
	// migrationReadMargin is how much longer than a run a read on its connection waits.
	migrationReadMargin = time.Minute
	// migrationSettleGiveUp is how long a finished run keeps trying to save its result before it gives up.
	migrationSettleGiveUp = 10 * time.Minute
)

type MigrationService struct {
	store         storage.InstanceStore
	vault         vaultclient.VaultClient
	history       *MigrationHistory
	overrides     dsnOverrides
	now           func() time.Time
	queueWait     time.Duration
	recordBackoff time.Duration
	recordTimeout time.Duration
	// transactionSaveLimit is all the time a run has to save its transaction, tries together, before its COMMIT.
	transactionSaveLimit time.Duration
	locks                schema.LockPolicy
	// statementTimeout is how long one statement of a migration, and the whole run, may take.
	statementTimeout time.Duration
	syncWait         time.Duration
	heartbeatEvery   time.Duration
	leaseTTL         time.Duration
	settleGiveUp     time.Duration
	maxRuns          int
	// runGrace is how long past the limit a run's context lives, so the database's own timeout answers first.
	runGrace time.Duration
	// replica names this pod in the records of its runs, so the reaper leaves them alone.
	replica string
	// open takes the lock on a project's database; terminate ends the backends a run left behind. Tests replace both.
	open      func(ctx context.Context, inst *domain.DatabaseInstance) (migrationSession, error)
	terminate func(ctx context.Context, inst *domain.DatabaseInstance, tag string) ([]reapedBackend, error)
	// ask is what a project's database says happened to a transaction. Tests replace it.
	ask func(ctx context.Context, inst *domain.DatabaseInstance, ref schema.TransactionRef) schema.TransactionOutcome
	// announce tells the engine of a schema change; see SetSchemaAnnouncer.
	announce func(ctx context.Context, projectID string)

	runsMu  sync.Mutex
	runs    map[string]*migrationRun
	reserve int
	ending  sync.WaitGroup
}

// dsnOverrides lets local dev point the tenant connection at a port-forward
// (SCHEMA_DB_HOST/PORT/SSLMODE), mirroring the schema handler.
type dsnOverrides struct {
	host    string
	port    string
	sslmode string
	// appName names the database sessions of one run.
	appName string
}

func NewMigrationService(store storage.InstanceStore, vault vaultclient.VaultClient, history *MigrationHistory) *MigrationService {
	host, _ := os.Hostname()
	s := &MigrationService{
		store:                store,
		vault:                vault,
		history:              history,
		now:                  time.Now,
		queueWait:            migrationQueueWait,
		recordBackoff:        recordWait,
		recordTimeout:        recordAttemptTimeout,
		transactionSaveLimit: commitSaveLimit,
		locks:                schema.DefaultLockPolicy(),

		statementTimeout: MigrationBackgroundTimeout,
		syncWait:         MigrationSyncWait,
		heartbeatEvery:   migrationHeartbeatEvery,
		leaseTTL:         migrationLeaseTTL,
		settleGiveUp:     migrationSettleGiveUp,
		maxRuns:          migrationMaxRuns,
		runGrace:         migrationRunGrace,
		replica:          host,
		runs:             map[string]*migrationRun{},
		overrides: dsnOverrides{
			host:    os.Getenv("SCHEMA_DB_HOST"),
			port:    os.Getenv("SCHEMA_DB_PORT"),
			sslmode: os.Getenv("SCHEMA_DB_SSLMODE"),
		},
	}
	s.open = s.openPostgresSession
	s.terminate = s.terminatePostgresBackends
	s.ask = s.askPostgres
	return s
}

// WithBackgroundTimeout sets how long a migration may run in the background (MIGRATION_BACKGROUND_TIMEOUT).
func (s *MigrationService) WithBackgroundTimeout(limit time.Duration) *MigrationService {
	if limit > 0 {
		s.statementTimeout = limit
	}
	return s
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
	return projectdb.DSNFor(creds, projectdb.Overrides{Host: o.host, Port: o.port, SSLMode: o.sslmode, ApplicationName: o.appName})
}

// openTenantDB opens a connection to the project's database as the non-superuser
// excalibase_app role, using credentials from vault. This is the same role the
// schema editor and data plane use — it holds CREATE on the database (so DDL
// migrations work) but is NOT a superuser, so COPY ... TO PROGRAM and other
// OS-level escapes are rejected by Postgres (SEC-C2).
func (s *MigrationService) openTenantDB(inst *domain.DatabaseInstance, appName string) (*sql.DB, error) {
	// The migration sets its own statement timeout (MigrationBackgroundTimeout); the read bound is longer still.
	return s.openTenantDBWithin(inst, appName, s.readBound())
}

// openTenantDBWithin is openTenantDB with its own limit on each read and write.
func (s *MigrationService) openTenantDBWithin(inst *domain.DatabaseInstance, appName string, ioTimeout time.Duration) (*sql.DB, error) {
	projectID := inst.ProjectID
	creds, err := s.vault.Get(fmt.Sprintf("projects/%s/credentials/excalibase_app", projectID))
	if err != nil {
		return nil, fmt.Errorf("read excalibase_app credentials: %w", err)
	}
	overrides := withProjectSSLMode(s.overrides, inst)
	overrides.appName = appName
	dsn, err := buildTenantDSN(creds, overrides)
	if err != nil {
		return nil, err
	}
	db, err := projectdb.OpenPostgres(dsn, ioTimeout)
	if err != nil {
		return nil, fmt.Errorf("open tenant connection: %w", err)
	}
	return db, nil
}

// readBound is the wait on one read or write of a migration's connection: it outlasts the longest run, so the
// database's answer, not a dropped connection, ends it.
func (s *MigrationService) readBound() time.Duration {
	return max(projectdb.MigrationIOTimeout, s.statementTimeout+s.runGrace+migrationReadMargin)
}

// ApplyMigration starts a migration and answers when it is done, or after MigrationSyncWait with the record still
// RUNNING: the run goes on in the background and its record is read with GetMigration. A versioned one is refused,
// running nothing, when its version is already applied (ErrMigrationApplied) or was applied with other SQL
// (ErrMigrationDrift); one that is already RUNNING with the same SQL answers that run's record instead of a second
// run. A failed run is rolled back by the database and kept as a FAILED record, which holds no version.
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
	if err != nil {
		return nil, storage.ReadFailed(theProject, err)
	}
	if inst == nil {
		return nil, fmt.Errorf(errProjectNotFoundFmt, projectID)
	}
	// A retry of a run that is going on is answered before the lock is asked for: the lock is the run's own.
	if held, err := s.attachRunning(ctx, projectID, req); held != nil || err != nil {
		return held, err
	}
	if !s.reserveRun() {
		return nil, ErrMigrationTooManyRuns
	}
	session, err := s.open(ctx, inst)
	if err != nil {
		s.releaseRun()
		return s.afterOpenFailure(ctx, projectID, inst, req, err)
	}
	run, held, err := s.begin(ctx, inst, req, session)
	if err != nil || held != nil {
		session.Close()
		s.releaseRun()
		return held, err
	}
	go run.execute(context.WithoutCancel(ctx))
	return s.await(ctx, run, req.Async)
}

// afterOpenFailure answers a database that could not be locked: busy is 409 unless the run that holds it is this
// very migration; a lock that failed another way is a FAILED attempt, as it always was.
func (s *MigrationService) afterOpenFailure(ctx context.Context, projectID string, inst *domain.DatabaseInstance, req domain.MigrationRequest, err error) (*domain.MigrationRecord, error) {
	if errors.Is(err, ErrMigrationBusy) {
		if held, attachErr := s.attachRunning(ctx, projectID, req); held != nil || attachErr != nil {
			return held, attachErr
		}
		return nil, err
	}
	var failed *lockFailure
	if !errors.As(err, &failed) {
		return nil, err
	}
	now := s.now()
	advice, _ := migrationAdvice(inst.DBType, req.SQL, true)
	record := s.newRecord(projectID, req, now)
	record.Advice = advice
	advice, record.SafeSQL = finalAdvice(ctx, inst.DBType, req.SQL, advice, failed.err)
	record.Advice = advice
	settleRecord(record, lockStepFailure(projectID, failed.err), now)
	if err := s.recordWithRetry(ctx, now, record); err != nil {
		log.Printf("ERROR: migration %q of %s was not recorded: %v", req.Version, projectID, err)
	}
	return record, nil
}

// begin runs, under the database lock, the checks a run needs and saves its RUNNING record. It answers the record of a
// run that is going on instead, when the lock is free but that run's record is still open (its owner died).
func (s *MigrationService) begin(ctx context.Context, inst *domain.DatabaseInstance, req domain.MigrationRequest, session migrationSession) (*migrationRun, *domain.MigrationRecord, error) {
	if held, err := s.attachRunning(ctx, inst.ProjectID, req); held != nil || err != nil {
		return nil, held, err
	}
	if err := s.refuseRepeat(ctx, inst, req); err != nil {
		return nil, nil, err
	}
	now := s.now()
	advice, _ := migrationAdvice(inst.DBType, req.SQL, true)
	record := s.newRecord(inst.ProjectID, req, now)
	record.Advice = advice
	record.Status = migrationStatusRunning
	record.StartedAt = &domain.UTCTime{Time: now}
	record.HeartbeatAt = &domain.UTCTime{Time: now}
	record.Replica = s.replica
	record.Atomic = req.Version != "" && !schema.IsSingleConcurrentStatement(req.SQL)
	record.SavesTransaction = record.Atomic
	if err := s.recordWithRetry(ctx, now, record); err != nil {
		return nil, nil, fmt.Errorf("save the running migration record: %w", err)
	}
	return s.newRun(inst, req, session, *record, advice), nil, nil
}

func (s *MigrationService) newRecord(projectID string, req domain.MigrationRequest, now time.Time) *domain.MigrationRecord {
	return &domain.MigrationRecord{
		ProjectID:      projectID,
		Version:        req.Version,
		Name:           req.Name,
		Description:    req.Description,
		SQL:            req.SQL,
		Checksum:       migrationChecksum(req.SQL),
		AppliedBy:      req.AppliedBy,
		IdempotencyKey: req.IdempotencyKey,
		StartedAt:      &domain.UTCTime{Time: now},
	}
}

// GetMigration is one record of a project: RUNNING while it runs, then the final one. An id that is not the project's
// is ErrMigrationNotFound, the same answer for an id of another project and one that never existed.
func (s *MigrationService) GetMigration(ctx context.Context, projectID, id string) (*domain.MigrationRecord, error) {
	record, err := s.history.Get(ctx, projectID, id)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, ErrMigrationNotFound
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

func (s *MigrationService) refuseRepeat(ctx context.Context, inst *domain.DatabaseInstance, req domain.MigrationRequest) error {
	if req.Version == "" {
		return nil
	}
	history, err := s.explainedHistory(ctx, inst, req.Version)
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
