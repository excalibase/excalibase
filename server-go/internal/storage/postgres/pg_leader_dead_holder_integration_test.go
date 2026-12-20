//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/imagepull"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerstart"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
)

// deadHolderBound is how long a vanished holder may keep its leader locks:
// keepaliveOptions end its session in 25s, and the rest is margin.
const deadHolderBound = 45 * time.Second

// BUG-20: a provisioning pod whose node died kept every advisory leader lock
// for the OS default of two hours, so metering, the deletion sweep and the
// backup schedule stayed silent. The holder here is the real store, built into its own container
// on the database's network; the network is cut under it without closing its
// socket, as a crashed node does. Another instance must then take the lock.
func TestLeaderLock_DeadHolderFreesWithinTheBound(t *testing.T) {
	ctx := context.Background()
	net, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = net.Remove(ctx) })
	pwd := testutil.FixturePassword("pg-dead-holder")
	if err := imagepull.EnsureLocal(ctx, testimages.Postgres16Alpine); err != nil {
		t.Fatal(err)
	}
	pg, err := containerstart.Start(ctx, func() (*postgres.PostgresContainer, error) {
		return postgres.Run(ctx, testimages.Postgres16Alpine,
			postgres.WithDatabase("platform_test"), postgres.WithUsername("platform"), postgres.WithPassword(pwd),
			network.WithNetwork([]string{"pg"}, net),
			testcontainers.WithWaitStrategy(wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)),
		)
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pg.Terminate(ctx) })
	const key = 4242
	host, _ := pg.Host(ctx)
	port, _ := pg.MappedPort(ctx, "5432/tcp")
	store, err := New(fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", pwd, host, port.Port()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	holder, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			Started: true,
			ContainerRequest: testcontainers.ContainerRequest{
				Image:      testimages.Postgres16Alpine,
				Entrypoint: []string{"/leaderholder", fmt.Sprint(key), fmt.Sprintf("postgres://platform:%s@pg:5432/platform_test?sslmode=disable", pwd)},
				Files:      []testcontainers.ContainerFile{{HostFilePath: buildLeaderHolder(t), ContainerFilePath: "/leaderholder", FileMode: 0o755}},
				Networks:   []string{net.Name},
				WaitingFor: wait.ForLog("holding").WithStartupTimeout(60 * time.Second),
			},
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Terminate(ctx) })

	waitForCondition(t, 20*time.Second, "the holder to take the lock", func() bool {
		_, got, err := store.LeaderLock(key).Acquire(ctx)
		return err == nil && !got && lockHeldBySomeone(t, store, key)
	})
	if out, err := exec.Command("docker", "network", "disconnect", "-f", net.Name, holder.GetContainerID()).CombinedOutput(); err != nil {
		t.Fatalf("cut the holder's network: %v: %s", err, out)
	}
	cut := time.Now()
	waitForCondition(t, deadHolderBound, "another instance to take a dead holder's lock", func() bool {
		lease, got, err := store.LeaderLock(key).Acquire(ctx)
		if err == nil && got {
			_ = lease.Release(ctx)
		}
		return err == nil && got
	})
	t.Logf("lock taken %v after the holder's network was cut", time.Since(cut).Round(time.Second))
}

func lockHeldBySomeone(t *testing.T, store *Store, key int64) bool {
	t.Helper()
	var n int
	if err := store.DB().QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND objid = $1 AND granted`, key).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n > 0
}

func waitForCondition(t *testing.T, limit time.Duration, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out after %v waiting for %s", limit, what)
}

// The pools themselves must ask for the keepalives, not only the test holder.
func TestStore_SessionsCarryTheKeepaliveSettings(t *testing.T) {
	store := testStore(t)
	var idle, interval, count string
	if err := store.DB().QueryRow(`SELECT current_setting('tcp_keepalives_idle'), current_setting('tcp_keepalives_interval'), current_setting('tcp_keepalives_count')`).Scan(&idle, &interval, &count); err != nil {
		t.Fatal(err)
	}
	if idle != "10" || interval != "5" || count != "3" {
		t.Errorf("keepalives idle/interval/count = %s/%s/%s, want 10/5/3", idle, interval, count)
	}
}

// The pools opened to migrate (the turn lock and golang-migrate's own lock live
// on them) must carry the settings too: a pod that dies mid-migration would
// otherwise keep every other pod waiting for two hours.
func TestOpenMigrationDB_SessionsCarryTheKeepaliveSettings(t *testing.T) {
	store := testStore(t)
	db, err := openPlatformDB(store.databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	var idle, interval, count string
	if err := db.QueryRow(`SELECT current_setting('tcp_keepalives_idle'), current_setting('tcp_keepalives_interval'), current_setting('tcp_keepalives_count')`).Scan(&idle, &interval, &count); err != nil {
		t.Fatal(err)
	}
	if idle != "10" || interval != "5" || count != "3" {
		t.Errorf("keepalives idle/interval/count = %s/%s/%s, want 10/5/3", idle, interval, count)
	}
}

// buildLeaderHolder compiles testdata/leaderholder for the container (static, linux).
func buildLeaderHolder(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "leaderholder")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/leaderholder")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build leaderholder: %v: %s", err, msg)
	}
	return out
}
