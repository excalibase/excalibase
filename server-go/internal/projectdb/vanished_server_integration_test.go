//go:build integration && linux

package projectdb

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"testing"
	"time"

	dockerclient "github.com/docker/docker/client"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	tcnetwork "github.com/testcontainers/testcontainers-go/network"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgready"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// vanishedBound is how long a client may take to give up on a vanished
// server: the 25 s limit plus the kernel's timer granularity.
const vanishedBound = 45 * time.Second

// cuttablePostgres is a Postgres reached by its own address on a network it
// can be taken off, which drops packets and closes nothing (EXC-1043).
type cuttablePostgres struct {
	dsn     string
	id      string
	network string
	docker  *dockerclient.Client
}

func startCuttablePostgres(t *testing.T) *cuttablePostgres {
	t.Helper()
	ctx := context.Background()
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	nw, err := tcnetwork.New(ctx)
	if err != nil {
		t.Fatalf("network: %v", err)
	}
	t.Cleanup(func() { _ = nw.Remove(context.Background()) })
	container, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("app"), postgres.WithUsername("excalibase_app"), postgres.WithPassword("app-pw"),
			tcnetwork.WithNetwork(nil, nw), pgready.Wait())
	}, containerstart.Terminate)
	if err != nil {
		t.Fatalf("start postgres: %v", err)
	}
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	ip, err := container.ContainerIP(ctx)
	if err != nil {
		t.Fatalf("container address: %v", err)
	}
	docker, err := dockerclient.NewClientWithOpts(dockerclient.FromEnv, dockerclient.WithAPIVersionNegotiation())
	if err != nil {
		t.Fatalf("docker client: %v", err)
	}
	t.Cleanup(func() { _ = docker.Close() })
	u := url.URL{Scheme: "postgres", User: url.UserPassword("excalibase_app", "app-pw"),
		Host: net.JoinHostPort(ip, "5432"), Path: "/app", RawQuery: "sslmode=disable"}
	return &cuttablePostgres{dsn: u.String(), id: container.GetContainerID(), network: nw.Name, docker: docker}
}

func (c *cuttablePostgres) cut(t *testing.T) {
	t.Helper()
	if err := c.docker.NetworkDisconnect(context.Background(), c.network, c.id, true); err != nil {
		t.Fatalf("cutting the network: %v", err)
	}
}

// requireGivesUp runs call in the background and fails unless it returns an
// error within vanishedBound. lib/pq does not unblock a read when its
// context ends, so the limit is a timer here, not a context.
func requireGivesUp(t *testing.T, call func() error) {
	t.Helper()
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a call to a vanished server succeeded")
		}
		t.Logf("gave up after %s: %v", time.Since(started).Round(time.Second), err)
	case <-time.After(vanishedBound):
		t.Fatalf("still waiting on the vanished server after %s", vanishedBound)
	}
}

func openMigrationPool(t *testing.T, db *cuttablePostgres) *sql.DB {
	t.Helper()
	pool, err := OpenPostgres(db.dsn, MigrationIOTimeout)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(1)
	if _, err := pool.ExecContext(context.Background(), "select 1"); err != nil {
		t.Fatalf("warm the pool: %v", err)
	}
	return pool
}

// EXC-1043, bytes sent to a server that vanished: the migration pool's
// socket must give up in about 25 s, not the kernel's 16 minutes.
func TestIntegration_AMigrationPoolGivesUpOnAServerThatVanishedUnderASend(t *testing.T) {
	db := startCuttablePostgres(t)
	pool := openMigrationPool(t, db)
	db.cut(t)
	requireGivesUp(t, func() error {
		_, err := pool.ExecContext(context.Background(), "select 1")
		return err
	})
}

// EXC-1043, a long statement already running when the server vanishes: only
// the probes watch that socket, and they must be the platform's 10/5/3.
func TestIntegration_AMigrationPoolGivesUpOnAServerThatVanishedDuringAStatement(t *testing.T) {
	db := startCuttablePostgres(t)
	pool := openMigrationPool(t, db)
	running := make(chan error, 1)
	go func() {
		_, err := pool.ExecContext(context.Background(), "select pg_sleep(600)")
		running <- err
	}()
	time.Sleep(3 * time.Second)
	db.cut(t)
	requireGivesUp(t, func() error { return <-running })
}
