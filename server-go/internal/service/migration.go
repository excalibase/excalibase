package service

import (
	"context"
	"crypto/sha256"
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

type MigrationService struct {
	store     storage.InstanceStore
	vault     vaultclient.VaultClient
	history   *MigrationHistory
	overrides dsnOverrides
	now       func() time.Time
	locks     schema.LockPolicy
	// offersBackfill says whether the batched backfill is on, so advice only offers what can be used (EXC-973); optional.
	offersBackfill func() bool
}

// WithBackfillOffer sets how the service learns that the batched backfill is on. Left unset, advice never offers it.
func (s *MigrationService) WithBackfillOffer(on func() bool) *MigrationService {
	s.offersBackfill = on
	return s
}

func (s *MigrationService) backfillOffered() bool {
	return s.offersBackfill != nil && s.offersBackfill()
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
		store:   store,
		vault:   vault,
		history: history,
		now:     time.Now,
		locks:   schema.DefaultLockPolicy(),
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
	// No statement timeout bounds a migration, so its read bound is long.
	db, err := projectdb.OpenPostgres(dsn, projectdb.MigrationIOTimeout)
	if err != nil {
		return nil, fmt.Errorf("open tenant connection: %w", err)
	}
	return db, nil
}

func (s *MigrationService) ApplyMigration(ctx context.Context, projectID string, req domain.MigrationRequest) (*domain.MigrationRecord, error) {
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf("project not found: %s", projectID)
	}

	db, err := s.openTenantDB(inst)
	if err != nil {
		return nil, err
	}
	defer db.Close()

	now := s.now()
	advice, safeSQL := migrationAdvice(inst.DBType, req.SQL, s.backfillOffered())

	start := time.Now()
	// Runs as excalibase_app (non-superuser). lib/pq sends the whole SQL as a
	// simple query, so multi-statement migrations execute together, and wait
	// for locks as SQL run from Studio does (EXC-934).
	_, execErr := s.locks.ExecPostgres(ctx, db, req.SQL)
	elapsed := time.Since(start).Milliseconds()
	advice, safeSQL = finalAdvice(ctx, inst.DBType, req.SQL, advice, execErr)

	// Display-only fingerprint (truncated SHA-256), not a security control.
	checksum := fmt.Sprintf("%x", sha256.Sum256([]byte(req.SQL)))[:8]

	record := &domain.MigrationRecord{
		ProjectID:       projectID,
		Version:         req.Version,
		Name:            req.Name,
		Description:     req.Description,
		SQL:             req.SQL,
		ExecutionTimeMs: elapsed,
		Checksum:        checksum,
		Advice:          advice,
		SafeSQL:         safeSQL,
	}

	ft := &domain.UTCTime{Time: now}
	if execErr != nil {
		record.Status = "FAILED"
		record.ErrorMessage = execErr.Error()
		record.Output = execErr.Error()
		var busy *schema.LockBusyError
		if errors.As(execErr, &busy) {
			record.Guide = busy.Guide
		}
	} else {
		record.Status = "APPLIED"
		record.Output = "ok"
		record.AppliedAt = ft
	}

	if err := s.history.Record(ctx, now, record); err != nil {
		log.Printf("WARN: migration record for %s not saved: %v", projectID, err)
	}

	return record, nil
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
