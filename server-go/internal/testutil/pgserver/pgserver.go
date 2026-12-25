//go:build integration || live

// Package pgserver gives each integration test a database of its own on one Postgres server per test
// process, copied from a template that is prepared once. What a copy cannot keep apart (roles, server
// settings, other databases, replication slots) is checked after every test: a test that changes one of
// them, or leaves a session open, fails.
package pgserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	_ "github.com/lib/pq" // the admin connection
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	user = "platform"
	// How long a closed pool's sessions get to leave the server.
	sessionGrace = 5 * time.Second
	adminTimeout = time.Minute
)

// sharedState is everything of the server that two databases on it have in common and a test could change.
const sharedState = `SELECT coalesce(string_agg(x, E'\n' ORDER BY x), '') FROM (
	SELECT format('role %s %s %s %s %s %s %s %s %s', rolname, rolsuper, rolcreaterole, rolcreatedb, rolreplication, rolbypassrls, rolcanlogin, rolconnlimit, rolpassword) FROM pg_authid
	UNION ALL SELECT format('member %s %s', roleid::regrole, member::regrole) FROM pg_auth_members
	UNION ALL SELECT format('setting %s %s %s', d.datname, s.setrole, s.setconfig) FROM pg_db_role_setting s LEFT JOIN pg_database d ON d.oid = s.setdatabase WHERE d.datname IS NULL OR d.datname NOT LIKE 'test\_%'
	UNION ALL SELECT format('database %s', datname) FROM pg_database WHERE datname NOT LIKE 'test\_%'
	UNION ALL SELECT format('altered %s=%s', name, setting) FROM pg_file_settings WHERE sourcefile LIKE '%postgresql.auto.conf'
	UNION ALL SELECT format('slot %s', slot_name) FROM pg_replication_slots
	UNION ALL SELECT format('prepared %s', gid) FROM pg_prepared_xacts
) AS state(x)`

const openSessions = `SELECT coalesce(string_agg(format('%s %s: %s', application_name, state, left(query, 120)), '; '), '')
	FROM pg_stat_activity WHERE datname = $1 AND backend_type = 'client backend'`

type server struct {
	container *postgres.PostgresContainer
	admin     *sql.DB
	address   string
	password  string
	// templates holds what preparing each template returned: a broken one is not prepared again.
	templates map[string]error
}

var (
	mu      sync.Mutex
	current *server
	made    int
)

func (s *server) dsn(database string) string {
	return fmt.Sprintf("postgres://%s:%s@%s/%s?sslmode=disable", user, s.password, s.address, database)
}

// Database returns the connection string of a new database copied from the named template, which prepare
// fills the first time it is asked for. The database is dropped when the test ends, so whatever the test
// opens on it has to be closed in a cleanup registered after this call.
func Database(t testing.TB, template string, prepare func(dsn string) error) string {
	t.Helper()
	return database(t, template, prepare, true)
}

// LooseDatabase is Database for a test of a whole server, whose loops may still hold a session when the test
// ends: the sessions are ended with the database.
func LooseDatabase(t testing.TB, template string, prepare func(dsn string) error) string {
	t.Helper()
	return database(t, template, prepare, false)
}

func database(t testing.TB, template string, prepare func(dsn string) error, strict bool) string {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	s, err := running()
	if err != nil {
		t.Fatalf("shared postgres server: %v", err)
	}
	if err := s.template(template, prepare); err != nil {
		t.Fatalf("prepare the %s template: %v", template, err)
	}
	made++
	name := fmt.Sprintf("test_%d", made)
	if err := s.exec(fmt.Sprintf(`CREATE DATABASE %s TEMPLATE template_%s`, name, template)); err != nil {
		t.Fatalf("create the test database: %v", err)
	}
	before, err := s.state()
	if err != nil {
		t.Fatalf("read the shared server's state: %v", err)
	}
	t.Cleanup(func() {
		t.Helper()
		s.drop(t, name, before, strict)
	})
	return s.dsn(name)
}

// Shutdown removes the server, for a TestMain. A process that ends without it leaves the container to
// testcontainers' reaper.
func Shutdown() {
	mu.Lock()
	defer mu.Unlock()
	discard()
}

func discard() {
	if current == nil {
		return
	}
	_ = current.admin.Close()
	_ = current.container.Terminate(context.Background())
	current = nil
}

// running is the server of this process, replaced when it no longer answers.
func running() (*server, error) {
	if current != nil {
		ctx, cancel := context.WithTimeout(context.Background(), adminTimeout)
		defer cancel()
		if current.admin.PingContext(ctx) == nil {
			return current, nil
		}
		discard()
	}
	started, err := start()
	if err != nil {
		return nil, err
	}
	current = started
	return current, nil
}

func start() (*server, error) {
	ctx := context.Background()
	password := testutil.FixturePassword("pg-container")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		return nil, err
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("postgres"),
			postgres.WithUsername(user),
			postgres.WithPassword(password),
			testcontainers.WithTmpfs(map[string]string{"/var/lib/postgresql/data": ""}),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		return nil, fmt.Errorf("start the container: %w", err)
	}
	host, hostErr := container.Host(ctx)
	port, portErr := container.MappedPort(ctx, "5432/tcp")
	s := &server{container: container, password: password, templates: map[string]error{}}
	s.address = fmt.Sprintf("%s:%s", host, port.Port())
	admin, openErr := pgkeepalive.OpenDB(s.dsn("postgres"))
	if err := errors.Join(hostErr, portErr, openErr); err != nil {
		_ = container.Terminate(ctx)
		return nil, err
	}
	// One connection, and none kept: the admin session must not look like a test's.
	admin.SetMaxOpenConns(1)
	s.admin = admin
	return s, nil
}

func (s *server) template(name string, prepare func(dsn string) error) error {
	if err, done := s.templates[name]; done {
		return err
	}
	database := "template_" + name
	err := s.exec("CREATE DATABASE " + database)
	if err == nil {
		err = prepare(s.dsn(database))
	}
	s.templates[name] = err
	return err
}

func (s *server) exec(statement string) error {
	ctx, cancel := context.WithTimeout(context.Background(), adminTimeout)
	defer cancel()
	_, err := s.admin.ExecContext(ctx, statement)
	return err
}

func (s *server) text(query string, args ...any) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), adminTimeout)
	defer cancel()
	var out string
	err := s.admin.QueryRowContext(ctx, query, args...).Scan(&out)
	return out, err
}

func (s *server) state() (string, error) { return s.text(sharedState) }

// drop fails the test that left a session open (when strict) or changed the server, and leaves the next one a clean one.
func (s *server) drop(t testing.TB, name, before string, strict bool) {
	t.Helper()
	mu.Lock()
	defer mu.Unlock()
	if s != current {
		return
	}
	var left string
	var err error
	if strict {
		left, err = s.text(openSessions, name)
	}
	for deadline := time.Now().Add(sessionGrace); err == nil && left != "" && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		left, err = s.text(openSessions, name)
	}
	if err != nil {
		t.Errorf("the shared postgres server stopped answering during this test: %v", err)
		discard()
		return
	}
	if left != "" {
		t.Errorf("the test left a session open on its database: %s", left)
	}
	if err := s.exec(fmt.Sprintf(`DROP DATABASE %s WITH (FORCE)`, name)); err != nil {
		t.Errorf("drop the test database: %v", err)
		discard()
		return
	}
	after, err := s.state()
	if err != nil || after != before {
		t.Errorf("the test changed the shared server (%v); it needs a server of its own.\nbefore:\n%s\nafter:\n%s", err, before, after)
		discard()
	}
}
