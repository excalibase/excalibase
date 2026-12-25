//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// vanishedServerBound is how long a wait on a server that vanished may last:
// the sockets give up after 25s, and the rest is margin.
const vanishedServerBound = 35 * time.Second

type ownNetworkPostgres struct {
	net *testcontainers.DockerNetwork
	pg  *postgres.PostgresContainer
	dsn string
}

// startOnOwnNetwork runs Postgres on a network of its own and dials the
// container itself, not a published port: a proxy in between would keep
// acknowledging packets after the network is cut.
func startOnOwnNetwork(t *testing.T) ownNetworkPostgres {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("dials a container address, which only a Linux host routes to")
	}
	ctx := context.Background()
	docknet, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = docknet.Remove(ctx) })
	pwd := testutil.FixturePassword("pg-vanished-server")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"), postgres.WithUsername("platform"), postgres.WithPassword(pwd),
			network.WithNetwork([]string{"pg"}, docknet),
			testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(ctx) })
	ip, err := pg.ContainerIP(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ownNetworkPostgres{net: docknet, pg: pg, dsn: fmt.Sprintf("postgres://platform:%s@%s:5432/platform_test?sslmode=disable", pwd, ip)}
}

func (p ownNetworkPostgres) psql(t *testing.T, query string) string {
	t.Helper()
	return containerexec.Must(context.Background(), t, p.pg, []string{"psql", "-U", "platform", "-d", "platform_test", "-Atc", query})
}

type waiter struct {
	name string
	done chan error
}

func startWaiter(name string, run func() error) waiter {
	w := waiter{name: name, done: make(chan error, 1)}
	go func() { w.done <- run() }()
	return w
}

func execOn(db *sql.DB, query string) func() error {
	return func() error {
		_, err := db.Exec(query)
		return err
	}
}

// EXC-1039: the server holding the primary vanished without closing a socket,
// and whatever had sent something to it waited about 16 minutes for TCP to give
// up. Every pool must give up within the bound, and a statement already sent
// must not be sent again: the server may commit it.
func TestPlatformPools_AVanishedServerEndsEveryWait(t *testing.T) {
	ownServer(t)
	rig := startOnOwnNetwork(t)
	ctx := context.Background()
	store, err := New(rig.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	migration, err := openPlatformDB(rig.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = migration.Close() })
	rig.psql(t, "CREATE TABLE cut_writes (n int)")

	leader, got, err := store.LeaderLock(1039).Acquire(ctx)
	if err != nil || !got {
		t.Fatalf("leader lock: got=%v err=%v", got, err)
	}
	lifecycle, got, err := store.LifecycleLock(1040).Acquire(ctx)
	if err != nil || !got {
		t.Fatalf("lifecycle lock: got=%v err=%v", got, err)
	}
	pools := map[string]*sql.DB{"main": store.DB(), "lifecycle lock": store.lockDB, "inner lock": store.innerLockDB, "probe": store.ProbeDB(), "migration": migration}
	// Idle connections for the statements sent after the cut to go out on: the
	// main pool also lends one to each statement below and to the leader.
	warmIdle(t, store.DB(), 5)
	for name, db := range pools {
		if name != "main" {
			warmIdle(t, db, 1)
		}
	}
	running := startWaiter("a query already running", execOn(store.DB(), "SELECT pg_sleep(600)"))
	sent := make(chan error, 1)
	write := startWaiter("a write already sent", func() error {
		err := execOn(store.DB(), "INSERT INTO cut_writes SELECT 1 FROM pg_sleep(40)")()
		sent <- err
		return err
	})
	waitForCondition(t, 20*time.Second, "both statements to run", func() bool {
		return strings.TrimSpace(rig.psql(t, "SELECT count(*) FROM pg_stat_activity WHERE state = 'active' AND query LIKE '%pg_sleep%' AND pid <> pg_backend_pid()")) == "2"
	})

	dockerNetwork(t, "disconnect", "-f", rig.net.Name, rig.pg.GetContainerID())
	cut := time.Now()

	waiters := []waiter{running, write,
		startWaiter("the leader lease check", func() error { return heldOrLost(leader.Valid(ctx)) }),
		startWaiter("the lifecycle lease check", func() error { return heldOrLost(lifecycle.Valid(ctx)) }),
	}
	for name, db := range pools {
		waiters = append(waiters, startWaiter("a statement sent after the cut on the "+name+" pool", execOn(db, "SELECT 1")))
	}
	requireAllEnd(t, waiters, cut)

	// Sent again, it would have ended dialing the vanished server instead.
	var lost *net.OpError
	if err := <-sent; !errors.As(err, &lost) || lost.Op != "read" {
		t.Errorf("the write ended with %v, want the read on the connection it went out on", err)
	}
	time.Sleep(time.Until(cut.Add(45 * time.Second)))
	if n := strings.TrimSpace(rig.psql(t, "SELECT count(*) FROM cut_writes")); n != "1" {
		t.Errorf("rows written by the one INSERT = %s, want 1: the server commits it and no one sends it again", n)
	}
}

// warmIdle leaves n connections idle in db.
func warmIdle(t *testing.T, db *sql.DB, n int) {
	t.Helper()
	conns := make([]*sql.Conn, n)
	for i := range conns {
		conn, err := db.Conn(context.Background())
		if err != nil {
			t.Fatalf("warm: %v", err)
		}
		conns[i] = conn
	}
	for _, conn := range conns {
		if err := conn.Close(); err != nil {
			t.Fatalf("warm: %v", err)
		}
	}
}

// requireAllEnd fails unless every waiter ends with an error within the bound.
func requireAllEnd(t *testing.T, waiters []waiter, cut time.Time) {
	t.Helper()
	deadline := time.After(time.Until(cut.Add(vanishedServerBound)))
	for _, w := range waiters {
		select {
		case err := <-w.done:
			if err == nil {
				t.Errorf("%s succeeded against a vanished server", w.name)
			}
			t.Logf("%s ended within %v: %v", w.name, time.Since(cut).Round(time.Second), err)
		case <-deadline:
			t.Fatalf("%s was still waiting %v after the server vanished", w.name, vanishedServerBound)
		}
	}
}

func heldOrLost(valid bool) error {
	if valid {
		return nil
	}
	return fmt.Errorf("lease lost")
}

// The bound counts bytes the server has not acknowledged, not how long a
// statement takes: everything here outlasts it on a healthy network.
func TestPlatformPools_SlowWorkOnAHealthyServerIsNotEnded(t *testing.T) {
	rig := startOnOwnNetwork(t)
	ctx := context.Background()
	store, err := New(rig.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	migration, err := openPlatformDB(rig.dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = migration.Close() })
	rig.psql(t, "CREATE TABLE slow (n int)")
	leader, got, err := store.LeaderLock(1039).Acquire(ctx)
	if err != nil || !got {
		t.Fatalf("leader lock: got=%v err=%v", got, err)
	}
	holding, err := store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holding.Exec("LOCK TABLE slow"); err != nil {
		t.Fatal(err)
	}

	const slow = vanishedServerBound + 5*time.Second
	seconds := int(slow / time.Second)
	work := []waiter{
		startWaiter("a long query", execOn(store.DB(), fmt.Sprintf("SELECT pg_sleep(%d)", seconds))),
		startWaiter("a long migration statement", execOn(migration, fmt.Sprintf("SELECT pg_sleep(%d)", seconds))),
		startWaiter("a lock wait", execOn(store.lockDB, "INSERT INTO slow VALUES (1)")),
	}
	time.Sleep(slow)
	if !leader.Valid(ctx) {
		t.Error("the leader session, idle all along, was ended")
	}
	if err := holding.Commit(); err != nil {
		t.Errorf("the transaction, idle all along, was ended: %v", err)
	}
	for _, w := range work {
		if err := <-w.done; err != nil {
			t.Errorf("%s on a healthy server: %v", w.name, err)
		}
	}
}

func dockerNetwork(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("docker", append([]string{"network"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("docker network %v: %v: %s", args, err, out)
	}
}
