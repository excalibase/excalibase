//go:build integration || live

// Package pgtemplate gives each test its own database, copied from a template
// that one Postgres server per test binary prepared once. Starting a server and
// running every migration for each test cost several seconds a test; a copy
// costs well under one.
//
// A test that changes anything the whole server shares (roles, server settings,
// further databases) or that stops or restarts the server needs its own
// container instead; the cleanup fails a test that leaves such a change behind.
package pgtemplate

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
)

const (
	user         = "platform"
	templateName = "platform_test"
	// serverStateQuery lists what the copies share: roles, their settings and
	// the settings ALTER SYSTEM wrote.
	serverStateQuery = `SELECT concat_ws('|',
		(SELECT string_agg(rolname, ',' ORDER BY rolname) FROM pg_roles),
		(SELECT string_agg(setrole::text || setconfig::text, ',' ORDER BY setrole, setdatabase) FROM pg_db_role_setting),
		(SELECT string_agg(name || '=' || setting, ',' ORDER BY name) FROM pg_file_settings WHERE sourcefile LIKE '%postgresql.auto.conf'))`
)

// Template is one server and its prepared database. It starts on first use.
type Template struct {
	prepare   func(url string) error
	once      sync.Once
	err       error
	container *postgres.PostgresContainer
	base      url.URL
	admin     *sql.DB
	state     string
	copies    atomic.Int64
}

// New returns a template that prepare fills; prepare must close what it opens.
func New(prepare func(url string) error) *Template {
	return &Template{prepare: prepare}
}

// Database returns the connection string of a new copy, dropped when t ends
// together with any session still on it.
func (tmpl *Template) Database(t testing.TB) string {
	t.Helper()
	tmpl.once.Do(func() { tmpl.err = tmpl.start() })
	if tmpl.err != nil {
		t.Fatalf("template database: %v", tmpl.err)
	}
	name := fmt.Sprintf("%s_%d", templateName, tmpl.copies.Add(1))
	if _, err := tmpl.admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + templateName); err != nil {
		t.Fatalf("copy the template database: %v", err)
	}
	t.Cleanup(func() { tmpl.drop(t, name) })
	return tmpl.url(name)
}

func (tmpl *Template) drop(t testing.TB, name string) {
	if _, err := tmpl.admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
		t.Errorf("drop the test database: %v", err)
	}
	state, err := tmpl.serverState()
	if err != nil {
		t.Errorf("read the server state: %v", err)
		return
	}
	if state != tmpl.state {
		t.Errorf("this test changed what every test database shares; give it its own server.\nbefore: %s\nafter:  %s", tmpl.state, state)
		tmpl.state = state
	}
}

func (tmpl *Template) serverState() (string, error) {
	var state string
	err := tmpl.admin.QueryRow(serverStateQuery).Scan(&state)
	return state, err
}

func (tmpl *Template) url(database string) string {
	address := tmpl.base
	address.Path = "/" + database
	return address.String()
}

func (tmpl *Template) start() error {
	ctx := context.Background()
	password := testutil.FixturePassword("pg-container")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		return err
	}
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase(templateName),
			postgres.WithUsername(user),
			postgres.WithPassword(password),
			// Tests that start several servers of their own share this one; at 100 a refused connection looks like a fault of theirs.
			testcontainers.WithCmdArgs("-c", "max_connections=500"),
			pgready.Wait(),
		)
	}, containerstart.Terminate)
	if err != nil {
		return fmt.Errorf("start postgres container: %w", err)
	}
	tmpl.container = container
	host, hostErr := container.Host(ctx)
	port, portErr := container.MappedPort(ctx, "5432/tcp")
	if err := errors.Join(hostErr, portErr); err != nil {
		return err
	}
	tmpl.base = url.URL{Scheme: "postgres", User: url.UserPassword(user, password),
		Host: host + ":" + port.Port(), RawQuery: "sslmode=disable"}
	if err := tmpl.prepare(tmpl.url(templateName)); err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	if tmpl.admin, err = pgkeepalive.OpenDB(tmpl.url("postgres")); err != nil {
		return err
	}
	// A copy is refused while the template has a session.
	if _, err := tmpl.admin.Exec("ALTER DATABASE " + templateName + " ALLOW_CONNECTIONS false"); err != nil {
		return fmt.Errorf("close the template: %w", err)
	}
	tmpl.state, err = tmpl.serverState()
	return err
}

// Shutdown removes the server, if one was started. Call it from TestMain: CI
// runs without the testcontainers reaper.
func (tmpl *Template) Shutdown() {
	if tmpl.admin != nil {
		_ = tmpl.admin.Close()
	}
	if tmpl.container != nil {
		_ = tmpl.container.Terminate(context.Background())
	}
}
