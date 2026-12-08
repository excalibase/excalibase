package postgres

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/creditmeter"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/golang-migrate/migrate/v4"
	migpg "github.com/golang-migrate/migrate/v4/database/postgres"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	_ "github.com/lib/pq"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store is the PostgreSQL-backed storage for all domain entities.
type Store struct {
	db *sql.DB
	// infraNames hears of each database read with or without its stored infra names.
	infraNames storage.InfraNamesWatch
	// aliasChanged hears of each database created or deleted (SetAliasListener).
	aliasChanged atomic.Pointer[func(databaseKey string)]
	// schemaVersion is what the migrator left the schema at; the migrator
	// itself is closed once it has run (see migrate).
	schemaVersion    uint
	schemaVersionSet bool
	databaseURL      string
	leaders          *LeaderSession
	// lockDB is a small pool kept for project lifecycle locks only; see LifecycleLock.
	lockDB *sql.DB
	// innerLockDB is the pool for locks taken while a lifecycle lock is held (EXC-914); see InnerLock.
	innerLockDB *sql.DB
	// probeDB is one connection kept for readiness probes, so a probe never queues behind
	// the requests it is judging; see ProbeDB.
	probeDB *sql.DB
	// budget admits the steps that grow an org's services (EXC-901); nil checks nothing.
	budget *planbudget.Gate
	// allowanceFor looks up a plan's free allowance for credit metering (EXC-866); nil means none.
	allowanceFor func(tier string) (creditmeter.Allowance, bool)
	// postStep bounds the samples that wait for a step to commit; made on first use from the pool size.
	postStepOnce sync.Once
	postStep     chan struct{}
}

// lifecycleLockShare is the share of the main pool's size given to the lock
// pool: it bounds how many project operations can hold a lock at once. The
// locks never use the main pool itself.
const lifecycleLockShare = 0.5

// LifecycleLockConns is the size of the lifecycle lock pool for a main pool of
// mainPool connections. Everything that holds a lock for a whole operation
// shares it: a project's lease, a snapshot export, the function-secrets lock
// and the storage budget's (EXC-914).
func LifecycleLockConns(mainPool int) int {
	return max(2, int(float64(mainPool)*lifecycleLockShare))
}

// InnerLockConns is the size of the pool for locks taken inside an operation.
// It matches the lifecycle pool: an operation holds one lifecycle connection
// for its lease and then needs one inner connection, so as many operations as
// the lifecycle pool allows can each get theirs. A MySQL dump holds an inner
// connection for its whole run, and a snapshot export holds a lifecycle one and
// no inner one, so the exports' share of the lifecycle pool is the room left
// for dumps.
func InnerLockConns(mainPool int) int {
	return LifecycleLockConns(mainPool)
}

// deployLockShare is the share of the inner lock pool that function deploys may hold at once.
const deployLockShare = 0.2

// DeployLockHolders is how many function deploys may hold an inner-pool connection at once on one replica, for a
// main pool of mainPool connections: a fifth of the inner pool and at least one (2 of 10, 1 of 5). A deploy holds its
// connection for the whole check, which runs the customer's code, so it must never be able to fill the pool the
// secrets and backups lock through.
func DeployLockHolders(mainPool int) int {
	return max(1, int(float64(InnerLockConns(mainPool))*deployLockShare))
}

// ConnectionsPerReplica is the most platform-database connections one replica
// opens: the main pool, the lifecycle lock pool, the inner lock pool and the
// readiness connection (EXC-914).
func ConnectionsPerReplica(mainPool int) int {
	return mainPool + LifecycleLockConns(mainPool) + InnerLockConns(mainPool) + 1
}

// scanner is satisfied by both *sql.Row and *sql.Rows.
type scanner interface {
	Scan(dest ...interface{}) error
}

// New opens the platform store with the default pool size. Callers that read
// configuration use NewWithMaxConns.
func New(databaseURL string) (*Store, error) {
	return NewWithMaxConns(databaseURL, config.DefaultPlatformDBMaxConns)
}

// NewWithMaxConns opens the platform store with an explicit pool size. The
// value is validated where it is read (internal/config), so an unusable one
// never reaches here.
func NewWithMaxConns(databaseURL string, maxOpen int) (*Store, error) {
	return Open(databaseURL, maxOpen, true)
}

// Open opens the platform store. With migrateAtBoot false it does not touch
// the schema: it checks that the schema a pre-upgrade `migrate` Job left is one
// this release can run on, and refuses otherwise.
func Open(databaseURL string, maxOpen int, migrateAtBoot bool) (*Store, error) {
	store, err := openStore(databaseURL, maxOpen, migrateAtBoot)
	return store, scrubError(databaseURL, err)
}

func openStore(databaseURL string, maxOpen int, migrateAtBoot bool) (*Store, error) {
	db, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}

	// Pool arithmetic. All standing leadership claims share one pinned
	// session (LeaderSession); project lifecycle locks live on a pool of their
	// own (LifecycleLock), so a pause that runs for minutes pins nothing here. Sized by PLATFORM_DB_MAX_CONNS; see
	// config.MinPlatformDBMaxConns and OPERATOR.md.
	db.SetMaxOpenConns(maxOpen)
	db.SetMaxIdleConns(maxOpen / 2)
	db.SetConnMaxLifetime(5 * time.Minute)

	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("ping postgres: %w", err)
	}

	lockDB, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open lock pool: %w", err)
	}
	lockDB.SetMaxOpenConns(LifecycleLockConns(maxOpen))
	lockDB.SetMaxIdleConns(2)
	lockDB.SetConnMaxLifetime(5 * time.Minute)
	innerLockDB, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open inner lock pool: %w", err)
	}
	innerLockDB.SetMaxOpenConns(InnerLockConns(maxOpen))
	innerLockDB.SetMaxIdleConns(2)
	innerLockDB.SetConnMaxLifetime(5 * time.Minute)
	probeDB, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open probe connection: %w", err)
	}
	probeDB.SetMaxOpenConns(1)
	probeDB.SetMaxIdleConns(1)
	probeDB.SetConnMaxLifetime(5 * time.Minute)
	store := &Store{db: db, databaseURL: databaseURL, leaders: NewLeaderSession(db), lockDB: lockDB, innerLockDB: innerLockDB, probeDB: probeDB}
	if err := store.prepareSchema(databaseURL, migrateAtBoot); err != nil {
		return nil, err
	}

	return store, nil
}

// LeaderLock is the standing leadership claim for key. All such claims in the
// process share one database session, so their number never competes with
// requests for pool connections.
func (s *Store) LeaderLock(key int64) storage.LeaderLock {
	return s.leaders.Lock(key)
}

// LifecycleLock is the lock one project operation holds for its whole run.
// Each lock owns a connection from a pool of its own, never the main pool: an
// operation that holds a lock and then reads the project needs a main-pool
// connection, and locks taking those same connections made enough concurrent
// operations wait on each other forever. It is not on the schedulers' shared
// session either: a failure there would silently release a lock whose
// operation is still running.
func (s *Store) LifecycleLock(key int64) storage.LeaderLock {
	return NewAdvisoryLock(s.lockDB, key)
}

// InnerLock is a lock taken while a lifecycle lock is held: the function
// secrets, the storage budget, a backup's name and a MySQL run. It has a pool
// of its own so an operation that holds its lease is never left waiting for a
// second connection from the pool its lease came from.
func (s *Store) InnerLock(key int64) storage.LeaderLock {
	return NewAdvisoryLock(s.innerLockDB, key)
}

// ProbeDB is a pool of one connection for readiness. A probe that borrowed from
// the main pool would fail whenever requests held it all: the Service would
// then drop every pod under load, which is when they are needed.
func (s *Store) ProbeDB() *sql.DB {
	return s.probeDB
}

func (s *Store) Close() error {
	_ = s.probeDB.Close()
	_ = s.lockDB.Close()
	_ = s.innerLockDB.Close()
	return s.db.Close()
}

// DB returns the underlying *sql.DB for shared use (e.g., vault store).
func (s *Store) DB() *sql.DB {
	return s.db
}

// newMigrator builds the embedded-migrations runner on a pool of its own.
// golang-migrate pins one connection for as long as its driver lives, so
// running it on the shared pool left that pool one connection short for the
// life of the process; a throwaway pool is closed with the migrator
// (migrate.Close) and takes the pin with it.
func newMigrator(databaseURL string) (*migrate.Migrate, error) {
	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		return nil, fmt.Errorf("migration source: %w", err)
	}
	migrationDB, err := sql.Open("postgres", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("migration pool: %w", err)
	}
	driver, err := migpg.WithInstance(migrationDB, &migpg.Config{})
	if err != nil {
		_ = migrationDB.Close()
		return nil, fmt.Errorf("migration driver: %w", err)
	}
	m, err := migrate.NewWithInstance("iofs", source, "postgres", driver)
	if err != nil {
		_ = driver.Close()
		return nil, fmt.Errorf("migration init: %w", err)
	}
	return m, nil
}

func (s *Store) prepareSchema(databaseURL string, migrateAtBoot bool) error {
	if !migrateAtBoot {
		version, err := verifySchema(context.Background(), s.db)
		if err != nil {
			return fmt.Errorf("verify schema: %w", err)
		}
		s.schemaVersion, s.schemaVersionSet = version, true
		return nil
	}
	version, err := migrateDatabase(databaseURL, s.db)
	if err != nil {
		return fmt.Errorf("migrate: %w", err)
	}
	s.schemaVersion, s.schemaVersionSet = version, version != 0
	return nil
}

func (s *Store) MigrationVersion() (uint, bool, error) {
	if !s.schemaVersionSet {
		return 0, false, fmt.Errorf("migrations not initialized")
	}
	return s.schemaVersion, false, nil
}

// --- Shared helpers ---

func boolPtr(b bool) *bool {
	return &b
}

func derefBool(b *bool) bool {
	if b != nil {
		return *b
	}
	return false
}

func flexTimePtr(ft *domain.FlexTime) *time.Time {
	if ft == nil {
		return nil
	}
	return &ft.Time
}

// toFlexTime is the inverse of flexTimePtr. Used by integration tests —
// `go vet` without `-tags=integration` won't see those callers and may
// flag this as unused.
func toFlexTime(t *time.Time) *domain.FlexTime {
	if t == nil {
		return nil
	}
	return &domain.FlexTime{Time: *t}
}

func ptrStr(s *string) *string {
	return s
}

// derefBoolOr reads b, or def when it is unset.
func derefBoolOr(b *bool, def bool) bool {
	if b != nil {
		return *b
	}
	return def
}
