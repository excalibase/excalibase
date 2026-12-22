package service

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/schema"
	"github.com/lib/pq"
)

var (
	ErrMigrationApplied     = errors.New("migration version already applied")
	ErrMigrationDrift       = errors.New("migration version was applied with different SQL")
	ErrMigrationBusy        = errors.New("another migration is running on this database")
	ErrMigrationInvalid     = errors.New("invalid migration")
	ErrMigrationNotRecorded = errors.New("migration applied but was not recorded")
)

const (
	maxVersionLength       = 100
	migrationQueueWait     = 30 * time.Second
	migrationStatusFailed  = "FAILED"
	migrationStatusApplied = "APPLIED"
	// migrationLockKey is the advisory lock every migration on one tenant database takes: "exc-mig" as a number.
	migrationLockKey  = int64(0x6578632d6d6967)
	lockNotAvailable  = "55P03"
	releaseLockBudget = 5 * time.Second
	recordAttempts    = 4
	recordWait        = 200 * time.Millisecond
	// recordAttemptTimeout bounds one save of the record while the migration lock is held.
	recordAttemptTimeout = 10 * time.Second
)

// migrationChecksum is the SHA-256 of the script. Records kept before EXC-266 hold its first 8 hex digits.
func migrationChecksum(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

func checksumMatches(stored, current string) bool {
	return stored != "" && strings.HasPrefix(current, stored)
}

// appliedVersion is the APPLIED record of a version; a failed attempt holds no version.
func appliedVersion(history []domain.MigrationRecord, version string) *domain.MigrationRecord {
	for i := range history {
		if history[i].Status == migrationStatusApplied && history[i].Version == version {
			return &history[i]
		}
	}
	return nil
}

// refuseRepeat is why a versioned migration may not run again, or nil when it may.
func refuseRepeat(history []domain.MigrationRecord, req domain.MigrationRequest) error {
	held := appliedVersion(history, req.Version)
	switch {
	case held == nil:
		return nil
	case checksumMatches(held.Checksum, migrationChecksum(req.SQL)):
		return fmt.Errorf(namedFormat, ErrMigrationApplied, req.Version)
	default:
		return fmt.Errorf(namedFormat, ErrMigrationDrift, req.Version)
	}
}

// lockMigrations holds the database's migration lock until release, so two applies, on any replica, run one after
// the other and the second reads the history the first wrote. It waits at most queueWait.
func (s *MigrationService) lockMigrations(ctx context.Context, db *sql.DB) (release func(), err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, fmt.Errorf("open migration lock connection: %w", err)
	}
	wait := max(1, s.queueWait.Milliseconds())
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET lock_timeout = %d", wait)); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("set migration lock wait: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT /* excalibase:platform */ pg_advisory_lock($1)", migrationLockKey); err != nil {
		_ = conn.Close()
		var pgErr *pq.Error
		if errors.As(err, &pgErr) && pgErr.Code == lockNotAvailable {
			return nil, ErrMigrationBusy
		}
		return nil, fmt.Errorf("take migration lock: %w", err)
	}
	return func() { releaseMigrationLock(ctx, conn) }, nil
}

// releaseMigrationLock unlocks, and when it cannot, drops the connection so the session lock dies with it.
func releaseMigrationLock(ctx context.Context, conn *sql.Conn) {
	unlockCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseLockBudget)
	defer cancel()
	if _, err := conn.ExecContext(unlockCtx, "SELECT /* excalibase:platform */ pg_advisory_unlock($1)", migrationLockKey); err != nil {
		_ = conn.Raw(func(any) error { return driver.ErrBadConn })
	}
	_ = conn.Close()
}

// PlanMigrations reads candidate migrations against the history and runs nothing: each is pending, applied, or
// drifted (its version was applied with other SQL). A pending one carries the checker's advice.
func (s *MigrationService) PlanMigrations(ctx context.Context, projectID string, items []domain.MigrationRequest) ([]domain.MigrationPlanItem, error) {
	if err := validatePlan(items); err != nil {
		return nil, err
	}
	inst, err := s.store.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return nil, fmt.Errorf(errProjectNotFoundFmt, projectID)
	}
	history, err := s.history.List(ctx, projectID)
	if err != nil {
		return nil, err
	}
	plan := make([]domain.MigrationPlanItem, 0, len(items))
	for _, item := range items {
		item.Version = strings.TrimSpace(item.Version)
		entry := domain.MigrationPlanItem{Version: item.Version, Name: item.Name, Checksum: migrationChecksum(item.SQL), State: domain.MigrationPending}
		if held := appliedVersion(history, item.Version); held != nil {
			entry.AppliedAt = held.AppliedAt
			entry.State = domain.MigrationApplied
			if !checksumMatches(held.Checksum, entry.Checksum) {
				entry.State, entry.AppliedChecksum = domain.MigrationDrifted, held.Checksum
			}
		} else {
			entry.Advice, entry.SafeSQL = migrationAdvice(inst.DBType, item.SQL, true)
		}
		plan = append(plan, entry)
	}
	return plan, nil
}

// refuseUnsafeScript is why a versioned script may not run, or nil. The script runs as one transaction, so one that
// commits or rolls back by itself could keep part of its work when it fails and leave its version free to run again,
// and one Postgres will not run in a transaction block (CONCURRENTLY, VACUUM, ...) could not run at all.
func refuseUnsafeScript(version, script string) error {
	if version == "" {
		return nil
	}
	if schema.HasTransactionControl(script) {
		return fmt.Errorf("%w: version %s has its own BEGIN, COMMIT, ROLLBACK, SAVEPOINT or PREPARE TRANSACTION; a versioned migration runs as one transaction", ErrMigrationInvalid, version)
	}
	if schema.IsSingleConcurrentStatement(script) {
		if schema.ConcurrentBuildIfNotExists(script) {
			return fmt.Errorf("%w: version %s builds an index CONCURRENTLY with IF NOT EXISTS; a failed build leaves an invalid index that a rerun would skip, so leave IF NOT EXISTS out and drop an invalid index before running again", ErrMigrationInvalid, version)
		}
		// Our own advice suggests it; alone it runs outside a transaction.
		return nil
	}
	if what := schema.OutsideTransaction(script); what != "" {
		return fmt.Errorf("%w: version %s uses %s, which cannot run inside a transaction; a versioned migration runs as one transaction", ErrMigrationInvalid, version, what)
	}
	return nil
}

// normalizeVersion trims a version, so "V1" and "V1 " are one; a version of only spaces, or a long one, is refused.
func normalizeVersion(raw string) (string, error) {
	version := strings.TrimSpace(raw)
	switch {
	case raw != "" && version == "":
		return "", fmt.Errorf("%w: a version cannot be blank", ErrMigrationInvalid)
	case len(version) > maxVersionLength:
		return "", fmt.Errorf("%w: a version is at most %d characters", ErrMigrationInvalid, maxVersionLength)
	}
	return version, nil
}

func validatePlan(items []domain.MigrationRequest) error {
	seen := map[string]bool{}
	for _, item := range items {
		version := strings.TrimSpace(item.Version)
		if err := refuseUnsafeScript(version, item.SQL); err != nil {
			return err
		}
		switch {
		case version == "" || strings.TrimSpace(item.SQL) == "":
			return fmt.Errorf("%w: every migration needs a version and sql", ErrMigrationInvalid)
		case seen[version]:
			return fmt.Errorf("%w: version %s is listed twice", ErrMigrationInvalid, version)
		}
		seen[version] = true
	}
	return nil
}
