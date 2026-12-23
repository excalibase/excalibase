// Package projectdb is the one way the control plane opens a tenant's own
// database. The schema browser, the migration service and the restore probe
// all reach a project the same way — the excalibase_app credentials filed in
// vault under the project's id — and this package holds that composition so
// callers that need a project pool (deploy-time schema application, cron
// sync, the function scheduler) do not each grow their own copy.
package projectdb

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tenantcert"
	"github.com/excalibase/provisioning-poc/internal/vaultclient"

	// lib/pq registers the "postgres" driver used by every pool this package
	// opens; nothing here references the package directly.
	_ "github.com/lib/pq"
)

// appRole is the non-superuser role every tenant connection is made as. It
// holds CREATE on the database, so DDL works, without the OS-level escapes
// a superuser would bring.
const appRole = "excalibase_app"

// schedulerRole is the login the scheduler's bookkeeping is written as. Only
// it may write the excalibase schema's tables; customer SQL runs as appRole
// and may not (EXC-623).
const schedulerRole = "excalibase_scheduler"

// ErrNotServable is returned for a project the platform must not serve: a
// teardown or an unconfirmed restore owns it, so its database is either
// going away or has not been proved usable.
var ErrNotServable = errors.New("project is not servable")

// Overrides point the tenant connection somewhere other than the address
// filed in vault — a local port-forward during development.
type Overrides struct {
	Host    string
	Port    string
	SSLMode string
	// ApplicationName names the sessions of the pool in pg_stat_activity, so one run's backends can be found.
	ApplicationName string
	// SingleHost is a process that provisions on a Docker or Podman host. Only
	// such a process may take a project row's word that its database serves no TLS.
	SingleHost bool
}

// OverridesFromEnv reads the SCHEMA_DB_* knobs the schema browser and the
// migration service already honour, so every path reaches a project through
// the same address.
func OverridesFromEnv() Overrides {
	return Overrides{
		Host:       os.Getenv("SCHEMA_DB_HOST"),
		Port:       os.Getenv("SCHEMA_DB_PORT"),
		SSLMode:    os.Getenv("SCHEMA_DB_SSLMODE"),
		SingleHost: os.Getenv("PROVISIONER_MODE") == "docker",
	}
}

// dsnField is one key=value pair of a lib/pq connection string. The value is
// always quoted and escaped, so a credential carrying a space or a quote is
// carried as data rather than ending the field it sits in.
func dsnField(key, value string) string {
	escaped := strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value)
	return key + "='" + escaped + "'"
}

// ErrTransportSecurityUnstated is returned when a host override names no
// transport security mode. An override is a port-forward and usually has no
// TLS, but inferring that would silently downgrade a connection carrying a
// tenant's credentials, so the mode has to be stated.
var ErrTransportSecurityUnstated = errors.New("a host override must state its ssl mode")

// DSNFor composes a lib/pq connection string from vault credentials. A
// platform role logs in with its client certificate (EXC-410) whenever TLS is
// on; a record without one is refused rather than tried with its password.
func DSNFor(creds map[string]string, o Overrides) (string, error) {
	host, port := creds["host"], creds["port"]
	if o.Host != "" {
		host = o.Host
	}
	if o.Port != "" {
		port = o.Port
	}
	sslmode := o.SSLMode
	if sslmode == "" {
		if o.Host != "" {
			return "", ErrTransportSecurityUnstated
		}
		sslmode = "require"
	}
	fields := []string{
		dsnField("host", host),
		dsnField("port", port),
		dsnField("user", creds["username"]),
		dsnField("password", creds["password"]),
		dsnField("dbname", creds["database"]),
		dsnField("connect_timeout", strconv.Itoa(int(ConnectTimeout.Seconds()))),
	}
	if o.ApplicationName != "" {
		fields = append(fields, dsnField("application_name", o.ApplicationName))
	}
	if sslmode == "disable" || !tenantcert.IsPlatformRole(creds["username"]) {
		return strings.Join(append(fields, dsnField("sslmode", sslmode)), " "), nil
	}
	certFields, err := clientCertFields(creds, o.Host != "")
	if err != nil {
		return "", err
	}
	return strings.Join(append(fields, certFields...), " "), nil
}

// clientCertFields passes the certificate inline. A host override is a
// port-forward whose name the server certificate does not carry, so it
// verifies the CA only.
func clientCertFields(creds map[string]string, hostOverridden bool) ([]string, error) {
	material, err := tenantcert.FromRecord(creds)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", creds["username"], err)
	}
	sslmode := "verify-full"
	if hostOverridden {
		sslmode = "verify-ca"
	}
	return []string{
		dsnField("sslmode", sslmode),
		dsnField("sslinline", "true"),
		dsnField("sslcert", material.Cert),
		dsnField("sslkey", material.Key),
		dsnField("sslrootcert", material.RootCert),
	}, nil
}

// PoolLimits bound what the cache costs. A pool holds connections on the
// tenant's database (whose own max_connections the platform does not own)
// and file descriptors here, so both the size of a pool and the number of
// cached pools are capped.
type PoolLimits struct {
	// MaxOpenConns is the per-project pool size. Default 2: the sweep's
	// claim transaction plus one concurrent statement.
	MaxOpenConns int
	// MaxPools caps how many project pools are cached at once; the least
	// recently used one is closed when a new project needs a slot.
	MaxPools int
	// ConnMaxIdleTime and ConnMaxLifetime recycle connections so a pool for
	// a project nobody touches stops holding a server-side session.
	ConnMaxIdleTime time.Duration
	ConnMaxLifetime time.Duration
	// StatementTimeout and LockTimeout bound every statement this pool runs,
	// server-side. A client-side deadline only abandons the statement — the
	// tenant's server keeps running it and keeps the connection — so the
	// bound the tenant cannot outlast has to be set on the session.
	StatementTimeout time.Duration
	LockTimeout      time.Duration
	// MaxPoolAge bounds how long a pool keeps the credential it was opened
	// with; a renewed client certificate is picked up on the next reopen.
	MaxPoolAge time.Duration
}

// Defaults chosen so one replica's worst case stays small: 64 pools x 2
// connections = 128 connections and file descriptors, against a tenant
// database whose max_connections is 100, or 60 on a smallest-plan database made
// after bug 56, and which sees at most MaxOpenConns from this replica.
const (
	defaultMaxOpenConns    = 2
	defaultMaxPools        = 64
	defaultConnMaxIdleTime = 5 * time.Minute
	defaultConnMaxLifetime = 30 * time.Minute
	// A sweep statement that has not answered in 30s is a tenant holding the
	// platform, not a query; a lock not granted in 5s is one being held.
	defaultStatementTimeout = 30 * time.Second
	defaultLockTimeout      = 5 * time.Second
	defaultMaxPoolAge       = time.Hour
	// retireGrace lets a statement already handed the old pool finish.
	retireGrace = time.Minute
)

func (l PoolLimits) withDefaults() PoolLimits {
	if l.MaxPoolAge <= 0 {
		l.MaxPoolAge = defaultMaxPoolAge
	}
	if l.MaxOpenConns <= 0 {
		l.MaxOpenConns = defaultMaxOpenConns
	}
	if l.MaxPools <= 0 {
		l.MaxPools = defaultMaxPools
	}
	if l.ConnMaxIdleTime <= 0 {
		l.ConnMaxIdleTime = defaultConnMaxIdleTime
	}
	if l.ConnMaxLifetime <= 0 {
		l.ConnMaxLifetime = defaultConnMaxLifetime
	}
	if l.StatementTimeout <= 0 {
		l.StatementTimeout = defaultStatementTimeout
	}
	if l.LockTimeout <= 0 {
		l.LockTimeout = defaultLockTimeout
	}
	return l
}

// poolDSN composes the connection string a cached pool is opened with: the
// vault address plus the session bounds every statement on it runs under.
func poolDSN(creds map[string]string, o Overrides, l PoolLimits) (string, error) {
	base, err := DSNFor(creds, o)
	if err != nil {
		return "", err
	}
	options := fmt.Sprintf("-c statement_timeout=%d -c lock_timeout=%d",
		l.StatementTimeout.Milliseconds(), l.LockTimeout.Milliseconds())
	return base + " " + dsnField("options", options), nil
}

// Opener hands out a pool per managed project, keeping one pool per project
// for the life of the process. Opening is gated on the project's row: an
// unknown project has no database to open and a project that may not be
// served must not be reached at all.
type Opener struct {
	instances storage.InstanceStore
	vault     vaultclient.VaultClient
	overrides Overrides
	limits    PoolLimits
	now       func() time.Time

	mu    sync.Mutex
	pools map[string]*pool
	// connectors are the MySQL pools' own, for a KILL outside the pool.
	connectors map[*sql.DB]driver.Connector
}

// pool is one project's cached handle plus when it was last handed out, so
// the cache can evict the least recently used one.
type pool struct {
	db       *sql.DB
	opened   time.Time
	lastUsed time.Time
}

func NewOpener(
	instances storage.InstanceStore,
	vault vaultclient.VaultClient,
	overrides Overrides,
	limits PoolLimits,
) *Opener {
	return &Opener{
		instances:  instances,
		vault:      vault,
		overrides:  overrides,
		limits:     limits.withDefaults(),
		now:        time.Now,
		pools:      make(map[string]*pool),
		connectors: make(map[*sql.DB]driver.Connector),
	}
}

// Open returns the project's pool, opening it on first use.
func (o *Opener) Open(_ context.Context, projectID string) (*sql.DB, error) {
	inst, err := o.postgresInstance(projectID)
	if err != nil {
		return nil, err
	}
	return o.cached(projectID, projectID, appRole, o.openPostgresFor(inst, projectID, appRole))
}

// OpenScheduler returns the project's pool for the scheduler's bookkeeping in
// the excalibase schema, logged in as excalibase_scheduler. It is never handed
// to a path that runs customer SQL.
func (o *Opener) OpenScheduler(_ context.Context, projectID string) (*sql.DB, error) {
	inst, err := o.postgresInstance(projectID)
	if err != nil {
		return nil, err
	}
	return o.cached(projectID, schedulerKey(projectID), schedulerRole, o.openPostgresFor(inst, projectID, schedulerRole))
}

// OpenOwner returns the project's pool logged in as its owner. Only role
// management uses it, because the role functions run for the owner alone;
// customer SQL runs as excalibase_app and is never handed this pool (EXC-761).
func (o *Opener) OpenOwner(_ context.Context, projectID string) (*sql.DB, error) {
	inst, err := o.postgresInstance(projectID)
	if err != nil {
		return nil, err
	}
	return o.cached(projectID, ownerKey(projectID), ownerRole, o.openPostgresFor(inst, projectID, ownerRole))
}

// ownerRole is the vault record name of the project's owner login.
const ownerRole = "admin"

func ownerKey(projectID string) string { return projectID + "#owner" }

// schedulerKey caches the scheduler's pool apart from the app role's.
func schedulerKey(projectID string) string { return projectID + "#scheduler" }

// cached hands out the pool under key, opening it with open on first use or
// once it is older than MaxPoolAge.
func (o *Opener) cached(projectID, key, role string, open func(creds map[string]string) (*sql.DB, error)) (*sql.DB, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if p, ok := o.pools[key]; ok {
		if o.now().Sub(p.opened) < o.limits.MaxPoolAge {
			p.lastUsed = o.now()
			return p.db, nil
		}
		delete(o.pools, key)
		time.AfterFunc(retireGrace, func() { o.closePool(p.db) })
	}
	creds, err := o.vault.Get(credentialsPath(projectID, role))
	if err != nil {
		return nil, fmt.Errorf(readCredentialsFailed, role, projectID, err)
	}
	db, err := open(creds)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(o.limits.MaxOpenConns)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(o.limits.ConnMaxIdleTime)
	db.SetConnMaxLifetime(o.limits.ConnMaxLifetime)
	o.evictOldestLocked()
	o.pools[key] = &pool{db: db, opened: o.now(), lastUsed: o.now()}
	return db, nil
}

// openPostgresFor opens a pool the way the project's own row says it is reached.
// The pool rereads the role's credential from the vault when a login is refused:
// another replica may have rotated it since this one read it.
func (o *Opener) openPostgresFor(inst *domain.DatabaseInstance, projectID, role string) func(creds map[string]string) (*sql.DB, error) {
	overrides := OverridesFor(o.overrides, inst)
	dsnFrom := func(creds map[string]string) (string, error) { return poolDSN(creds, overrides, o.limits) }
	reread := func(ctx context.Context) (string, error) {
		creds, err := vaultGetWithin(ctx, o.vault, credentialsPath(projectID, role))
		if err != nil {
			return "", fmt.Errorf(readCredentialsFailed, role, projectID, err)
		}
		return dsnFrom(creds)
	}
	label := fmt.Sprintf("project %s role %s", projectID, role)
	return func(creds map[string]string) (*sql.DB, error) {
		dsn, err := dsnFrom(creds)
		if err != nil {
			return nil, err
		}
		db, err := OpenPostgresRefreshing(dsn, o.limits.ioTimeout(), label, reread)
		if err != nil {
			return nil, fmt.Errorf("open database: %w", err)
		}
		return db, nil
	}
}

// vaultGetWithin reads a secret but gives up when ctx ends: the vault client
// takes no context, and a slow vault must not hold a connect past its caller's deadline.
func vaultGetWithin(ctx context.Context, v vaultclient.VaultClient, path string) (map[string]string, error) {
	type result struct {
		creds map[string]string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		creds, err := v.Get(path)
		done <- result{creds, err}
	}()
	select {
	case got := <-done:
		return got.creds, got.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// readCredentialsFailed wraps a vault read of a role's record.
const readCredentialsFailed = "read %s credentials for %s: %w"

func credentialsPath(projectID, role string) string {
	return fmt.Sprintf("projects/%s/credentials/%s", projectID, role)
}

// OverridesFor adds what a single host's row states to the process-wide
// overrides: its database serves no TLS and has no client CA, so its platform
// roles log in with their passwords. Only a row that says so itself turns TLS
// off, never in a process that is not itself a single host, never one on
// Kubernetes (whose platform roles log in by certificate), and never over an
// override that names a mode.
func OverridesFor(base Overrides, inst *domain.DatabaseInstance) Overrides {
	if base.SSLMode == "" && base.SingleHost && inst != nil && inst.DeploymentMode == domain.ModeDocker && inst.SSLMode == domain.SSLModeDisable {
		base.SSLMode = domain.SSLModeDisable
	}
	return base
}

// evictOldestLocked closes the least recently used pool when the cache is
// full. Caller holds the lock.
func (o *Opener) evictOldestLocked() {
	for len(o.pools) >= o.limits.MaxPools {
		oldestID := ""
		var oldest time.Time
		for id, p := range o.pools {
			if oldestID == "" || p.lastUsed.Before(oldest) {
				oldestID, oldest = id, p.lastUsed
			}
		}
		if oldestID == "" {
			return
		}
		o.closePoolLocked(o.pools[oldestID].db)
		delete(o.pools, oldestID)
	}
}

// CachedPools reports how many project pools are held. Tests and operators
// use it to see the cache stays bounded.
func (o *Opener) CachedPools() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.pools)
}

// HeldProjects lists the projects this process holds a pool for.
func (o *Opener) HeldProjects() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	held := map[string]bool{}
	for key := range o.pools {
		projectID, _, _ := strings.Cut(key, "#")
		held[projectID] = true
	}
	return slices.Sorted(maps.Keys(held))
}

// Evict closes and drops a project's pool. Called when the project stops
// being one the platform may reach.
func (o *Opener) Evict(projectID string) {
	o.mu.Lock()
	var closing []*pool
	for _, key := range []string{projectID, mysqlScriptKey(projectID), mysqlStatsKey(projectID), schedulerKey(projectID), ownerKey(projectID)} {
		if p, ok := o.pools[key]; ok {
			closing = append(closing, p)
			delete(o.pools, key)
		}
	}
	o.mu.Unlock()
	for _, p := range closing {
		o.closePool(p.db)
	}
}

// ProjectDeleting is the deletion-observer hook: a project claimed for
// teardown must not keep an open pool against a database that is going away.
func (o *Opener) ProjectDeleting(projectID string) {
	o.Evict(projectID)
}

// CredentialsRotated is the rotation hook: the pool holds the old password,
// and a rotation may have ended its sessions (EXC-675).
func (o *Opener) CredentialsRotated(projectID string) {
	o.Evict(projectID)
}

// ProjectStatusChanged is the lifecycle-observer hook. Teardown is not the
// only way a database stops being reachable: a pause takes it down for as
// long as the project stays paused, and holding the pool across that pins
// connections on a database that is not running.
func (o *Opener) ProjectStatusChanged(projectID, status string) {
	if domain.IsNotServable(status) ||
		status == string(domain.StatusPausing) ||
		status == string(domain.StatusPaused) {
		o.Evict(projectID)
	}
}

// postgresInstance refuses a project that has no row, that the platform must
// not serve, or that is not Postgres, and otherwise returns its row.
func (o *Opener) postgresInstance(projectID string) (*domain.DatabaseInstance, error) {
	inst, err := o.servableInstance(projectID)
	if err != nil {
		return nil, err
	}
	if inst.DBType == domain.MySQL {
		return nil, fmt.Errorf("%w: %s", domain.ErrPostgresOnly, projectID)
	}
	return inst, nil
}

// servableInstance is the project's row when its database may be reached.
func (o *Opener) servableInstance(projectID string) (*domain.DatabaseInstance, error) {
	if o.instances == nil {
		return nil, errors.New("no instance store configured")
	}
	inst, err := o.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, fmt.Errorf("read project %s: %w", projectID, err)
	}
	if inst == nil {
		return nil, fmt.Errorf("unknown project %s", projectID)
	}
	// Allow-list, not deny-list: a paused or still-provisioning project has
	// no database to reach, and a deny-list would let every future status
	// through by default.
	if !domain.IsActive(inst.Status) {
		return nil, fmt.Errorf("%w: %s is %s", ErrNotServable, projectID, inst.Status)
	}
	if inst.NoDatabase {
		return nil, fmt.Errorf("%w: %s", domain.ErrNoDatabase, projectID)
	}
	return inst, nil
}

// ServableProjectIDs lists the projects the function scheduler sweeps, so a
// project under teardown is never touched. An unpromoted read replica is left
// out: it has no scheduler login and takes no writes.
func (o *Opener) ServableProjectIDs(_ context.Context) ([]string, error) {
	if o.instances == nil {
		return nil, errors.New("no instance store configured")
	}
	insts, err := o.instances.FindAll()
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	ids := make([]string, 0, len(insts))
	for _, inst := range insts {
		if inst == nil || !domain.IsActive(inst.Status) || inst.NoDatabase || inst.DBType == domain.MySQL ||
			inst.IsReadReplica() {
			continue
		}
		ids = append(ids, inst.ProjectID)
	}
	return ids, nil
}

// Close releases every pool the opener holds. Called at shutdown.
func (o *Opener) Close() {
	o.mu.Lock()
	defer o.mu.Unlock()
	for id, p := range o.pools {
		o.closePoolLocked(p.db)
		delete(o.pools, id)
	}
}

// closePool closes a pool and forgets its connector.
func (o *Opener) closePool(db *sql.DB) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.closePoolLocked(db)
}

// closePoolLocked is closePool with the lock held.
func (o *Opener) closePoolLocked(db *sql.DB) {
	delete(o.connectors, db)
	_ = db.Close()
}
