//go:build integration

package sshtunnel

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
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

// deadPeerBound is how long a vanished peer may go unnoticed. The pools notice
// within 25s (10s idle, then 3 probes 5s apart); the rest is margin.
const deadPeerBound = 45 * time.Second

type deadPeerRig struct {
	net    *testcontainers.DockerNetwork
	pg     *postgres.PostgresContainer
	holder testcontainers.Container
	admin  *sql.DB
}

// newDeadPeerRig starts a real Postgres and, on the same network, the real
// listener in a container of its own ("the pod").
func newDeadPeerRig(t *testing.T) *deadPeerRig {
	t.Helper()
	ctx := context.Background()
	net, err := network.New(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = net.Remove(ctx) })
	pwd := testutil.FixturePassword("ssh-listener-dead-peer")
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
	host, _ := pg.Host(ctx)
	port, _ := pg.MappedPort(ctx, "5432/tcp")
	admin, err := sql.Open("postgres", fmt.Sprintf("postgres://platform:%s@%s:%s/platform_test?sslmode=disable", pwd, host, port.Port()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	holder, err := containerstart.Start(ctx, func() (testcontainers.Container, error) {
		return testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
			Started: true,
			ContainerRequest: testcontainers.ContainerRequest{
				Image:      testimages.Postgres16Alpine,
				Entrypoint: []string{"/listenerholder", fmt.Sprintf("postgres://platform:%s@pg:5432/platform_test?sslmode=disable", pwd)},
				Files:      []testcontainers.ContainerFile{{HostFilePath: buildListenerHolder(t), ContainerFilePath: "/listenerholder", FileMode: 0o755}},
				Networks:   []string{net.Name},
				WaitingFor: wait.ForLog("listening").WithStartupTimeout(60 * time.Second),
			},
		})
	}, containerstart.Terminate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Terminate(ctx) })
	return &deadPeerRig{net: net, pg: pg, holder: holder, admin: admin}
}

func buildListenerHolder(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "listenerholder")
	cmd := exec.Command("go", "build", "-o", out, "./testdata/listenerholder")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build listenerholder: %v: %s", err, msg)
	}
	return out
}

// listenSessions counts the platform-database sessions that issued the LISTEN.
func (r *deadPeerRig) listenSessions(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.admin.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE query ILIKE 'listen%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *deadPeerRig) holderLog(t *testing.T) string {
	t.Helper()
	rc, err := r.holder.Logs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func dockerNet(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("docker", append([]string{"network"}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("docker network %v: %v: %s", args, err, out)
	}
}

func waitUntil(t *testing.T, limit time.Duration, what string, ok func() bool) time.Duration {
	t.Helper()
	start := time.Now()
	for time.Since(start) < limit {
		if ok() {
			return time.Since(start).Round(time.Second)
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("timed out after %v waiting for %s", limit, what)
	return 0
}

// Bug 49, the database side: a pod that dies without closing its socket left its
// LISTEN session on the platform database for the OS default of two hours.
func TestListener_DatabaseEndsTheSessionOfAPodThatVanished(t *testing.T) {
	t.Parallel() // Waits out a real timeout on a network and servers of its own.
	rig := newDeadPeerRig(t)
	if got := rig.listenSessions(t); got != 1 {
		t.Fatalf("before the cut: %d LISTEN sessions, want 1", got)
	}
	dockerNet(t, "disconnect", "-f", rig.net.Name, rig.holder.GetContainerID())
	took := waitUntil(t, deadPeerBound, "the database to end the dead pod's LISTEN session", func() bool { return rig.listenSessions(t) == 0 })
	t.Logf("the database ended the session %v after the pod's network was cut", took)
}

// Bug 49, the pod side: a database that vanished without closing its socket was
// not noticed, so the listener waited on it. Once noticed it must reconnect,
// report that notifications may have been missed (nil, which the pusher turns
// into a resync) and deliver the ones that follow.
func TestListener_PodNoticesADatabaseThatVanishedThenReconnectsAndTellsItMissedSome(t *testing.T) {
	t.Parallel() // Waits out a real timeout on a network and servers of its own.
	rig := newDeadPeerRig(t)
	dockerNet(t, "disconnect", "-f", rig.net.Name, rig.pg.GetContainerID())
	took := waitUntil(t, deadPeerBound, "the listener to notice its database is gone", func() bool {
		return strings.Contains(rig.holderLog(t), "listener event 1")
	})
	t.Logf("the listener noticed %v after the database's network was cut", took)

	dockerNet(t, "connect", "--alias", "pg", rig.net.Name, rig.pg.GetContainerID())
	waitUntil(t, 60*time.Second, "the listener to reconnect and report a possible miss", func() bool {
		return strings.Contains(rig.holderLog(t), "missed")
	})
	// The published host port does not survive leaving the network, so notify from inside.
	containerexec.Must(context.Background(), t, rig.pg, []string{"psql", "-U", "platform", "-d", "platform_test", "-c", "SELECT pg_notify('" + NotifyChannel + "', 'after-reconnect')"})
	waitUntil(t, 10*time.Second, "a notification sent after the reconnect", func() bool {
		return strings.Contains(rig.holderLog(t), "note after-reconnect")
	})
}
