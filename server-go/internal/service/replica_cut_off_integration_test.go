//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tcexec "github.com/testcontainers/testcontainers-go/exec"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

const (
	pairSourcePort  = "5501"
	pairReplicaPort = "5502"
	pairDir         = "/var/lib/postgresql/pair/"
)

// replicaPair is a real source and a real streaming replica, both servers in one container, behind the service under
// test. The source keeps no WAL it does not need itself.
type replicaPair struct {
	*receivingLab
	t  *testing.T
	pg *rolePostgres
}

func newReplicaPair(t *testing.T, image string) *replicaPair {
	t.Helper()
	p := &replicaPair{receivingLab: newReceivingLab(t), t: t, pg: startRolePostgresImage(t, image)}
	name := p.replica.Infra.PostgresCluster()
	p.svc.k8sClient = pairClient{MockClient: p.kube, pair: p, replicaPod: name + "-1"}
	p.shell(`mkdir -p ` + pairDir + ` && initdb -D ` + pairDir + pairSourcePort + ` -U postgres -A trust >/dev/null && cat >> ` + pairDir + pairSourcePort + `/postgresql.conf <<'CONF'
wal_keep_size = 0
min_wal_size = 32MB
max_wal_size = 32MB
wal_retrieve_retry_interval = 200ms
autovacuum = off
CONF`)
	p.start(pairSourcePort)
	p.sql(pairSourcePort, "CREATE TABLE notes (id bigint)")
	p.shell(`pg_basebackup -h 127.0.0.1 -p ` + pairSourcePort + ` -U postgres -D ` + pairDir + pairReplicaPort + ` -R -c fast`)
	p.start(pairReplicaPort)
	p.write(1)
	p.waitFor(pairReplicaPort, "SELECT count(*) = 1 FROM notes")
	p.wantState(domain.ReplicaReceiving)
	return p
}

// pairClient runs the cluster's argv on the server the pod stands for.
type pairClient struct {
	*k8s.MockClient
	pair       *replicaPair
	replicaPod string
}

func (c pairClient) ExecInPod(ctx context.Context, _, pod, _ string, cmd []string) (string, error) {
	port := pairSourcePort
	if pod == c.replicaPod {
		port = pairReplicaPort
	}
	return c.pair.run(ctx, port, cmd)
}

func (p *replicaPair) run(ctx context.Context, port string, argv []string) (string, error) {
	code, out, err := containerexec.Run(ctx, p.pg.container, argv, tcexec.WithUser("postgres"), tcexec.WithEnv([]string{"PGPORT=" + port, "PGHOST=127.0.0.1"}))
	if err == nil && code != 0 {
		err = errors.New(out)
	}
	return strings.TrimSpace(out), err
}

func (p *replicaPair) shell(script string) {
	p.t.Helper()
	if _, err := p.run(context.Background(), pairSourcePort, []string{"bash", "-ec", script}); err != nil {
		p.t.Fatalf("%s: %v", script, err)
	}
}

func (p *replicaPair) sql(port, statement string) string {
	p.t.Helper()
	out, err := p.run(context.Background(), port, []string{"psql", "-U", "postgres", "-d", "postgres", "-X", "-t", "-A", "-v", "ON_ERROR_STOP=1", "-c", statement})
	if err != nil {
		p.t.Fatalf("%s: %v", statement, err)
	}
	return out
}

func (p *replicaPair) start(port string) {
	p.t.Helper()
	p.shell(`pg_ctl -D ` + pairDir + port + ` -o "-p ` + port + `" -l ` + pairDir + port + `.log -w start >/dev/null`)
}

func (p *replicaPair) stop(port string) {
	p.t.Helper()
	p.shell(`pg_ctl -D ` + pairDir + port + ` -m fast -w stop >/dev/null`)
}

func (p *replicaPair) waitFor(port, question string) {
	p.t.Helper()
	for deadline := time.Now().Add(60 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if p.sql(port, question) == "t" {
			return
		}
	}
	p.t.Fatalf("never became true on %s: %s", port, question)
}

// write adds one row.
func (p *replicaPair) write(id int) {
	p.t.Helper()
	p.sql(pairSourcePort, fmt.Sprintf("INSERT INTO notes VALUES (%d)", id))
}

// passFiles fills WAL files with a row each and lets the source drop those it no longer needs.
func (p *replicaPair) passFiles(first, files int) {
	p.t.Helper()
	for id := first; id < first+files; id++ {
		p.write(id)
		p.sql(pairSourcePort, "SELECT pg_switch_wal()")
		p.sql(pairSourcePort, "CHECKPOINT")
	}
}

// connect points the replica at its source or at a port nobody listens on.
func (p *replicaPair) connect(port string) {
	p.t.Helper()
	p.sql(pairReplicaPort, fmt.Sprintf("ALTER SYSTEM SET primary_conninfo = 'host=127.0.0.1 port=%s user=postgres'", port))
	p.sql(pairReplicaPort, "SELECT pg_reload_conf()")
}

func (p *replicaPair) cut() {
	p.t.Helper()
	p.waitFor(pairReplicaPort, fmt.Sprintf("SELECT pg_last_wal_replay_lsn() >= '%s'", p.sql(pairSourcePort, "SELECT pg_current_wal_lsn()")))
	p.connect("1")
	p.waitFor(pairReplicaPort, "SELECT count(*) = 0 FROM pg_stat_wal_receiver")
}

// keepsFile says whether the source still has the file, of any timeline, that holds a position.
func (p *replicaPair) keepsFile(position string) bool {
	p.t.Helper()
	return p.sql(pairSourcePort, fmt.Sprintf("SELECT count(*) > 0 FROM pg_ls_waldir() WHERE right(name, 16) = right(pg_walfile_name('%s'), 16)", position)) == "t"
}

func (p *replicaPair) wantState(want domain.ReplicaState) *domain.ReplicaLag {
	p.t.Helper()
	lag, err := p.svc.ReplicaLag(context.Background(), p.replica)
	if err != nil || lag.State != want {
		p.t.Fatalf("lag %s, %v, want %s", asJSON(p.t, lag), err, want)
	}
	return lag
}

// onCatalogueEnds runs a test on the oldest and the newest Postgres of our catalogue.
func onCatalogueEnds(t *testing.T, test func(*testing.T, *replicaPair)) {
	for name, image := range map[string]string{"14": testimages.Postgres14, "17": testimages.Postgres17} {
		t.Run(name, func(t *testing.T) { test(t, newReplicaPair(t, image)) })
	}
}

func TestReplicaLag_LostIsNotSaidAfterAFailoverOrAtAFileEdge(t *testing.T) {
	onCatalogueEnds(t, func(t *testing.T, p *replicaPair) {
		p.sql(pairSourcePort, "ALTER SYSTEM SET wal_keep_size = '256MB'")
		p.sql(pairSourcePort, "SELECT pg_reload_conf()")
		p.sql(pairSourcePort, "SELECT pg_switch_wal()")
		p.cut()
		p.wantState(domain.ReplicaNotReceiving)

		// What the replica needs next lies in a file of the old timeline only.
		p.write(2)
		p.sql(pairSourcePort, "SELECT pg_switch_wal()")
		p.stop(pairSourcePort)
		p.shell("touch " + pairDir + pairSourcePort + "/standby.signal")
		p.start(pairSourcePort)
		p.sql(pairSourcePort, "SELECT pg_promote()")
		p.write(3)
		p.sql(pairSourcePort, "CHECKPOINT")
		if timeline := p.sql(pairSourcePort, "SELECT timeline_id FROM pg_control_checkpoint()"); timeline != "2" {
			t.Fatalf("the source writes timeline %s: it did not fail over", timeline)
		}
		if lag := p.wantState(domain.ReplicaNotReceiving); *lag.Bytes == 0 || lag.DataUntil == nil {
			t.Errorf("lag %s, want missing bytes and a time", asJSON(t, lag))
		}

		p.connect(pairSourcePort)
		p.waitFor(pairReplicaPort, "SELECT count(*) = 3 FROM notes")
		p.wantState(domain.ReplicaReceiving)
	})
}

func TestReplicaLag_LostIsSaidOnceTheSourceDroppedWhatIsMissing(t *testing.T) {
	onCatalogueEnds(t, func(t *testing.T, p *replicaPair) {
		p.cut()
		p.passFiles(2, 6)
		if lag := p.wantState(domain.ReplicaLost); *lag.Bytes < 5*16<<20 {
			t.Errorf("lag %s, want the bytes of the files written since", asJSON(t, lag))
		}
		p.stop(pairReplicaPort)
		p.start(pairReplicaPort)
		p.waitFor(pairReplicaPort, "SELECT pg_last_wal_receive_lsn() IS NOT NULL")
		p.wantState(domain.ReplicaLost)
	})
}

func TestReplicaLag_ARealReplicaReadingItsOwnFilesIsNotLost(t *testing.T) {
	onCatalogueEnds(t, func(t *testing.T, p *replicaPair) {
		// The replica receives everything but applies nothing, so after a restart it has its own files to read.
		p.sql(pairReplicaPort, "ALTER SYSTEM SET recovery_min_apply_delay = '1h'")
		p.sql(pairReplicaPort, "SELECT pg_reload_conf()")
		p.passFiles(2, 6)
		p.waitFor(pairReplicaPort, fmt.Sprintf("SELECT pg_last_wal_receive_lsn() >= '%s'", p.sql(pairSourcePort, "SELECT pg_current_wal_lsn()")))
		p.passFiles(8, 2)
		p.stop(pairReplicaPort)
		p.start(pairReplicaPort)
		if p.keepsFile(p.sql(pairReplicaPort, "SELECT pg_last_wal_replay_lsn()")) {
			t.Fatal("the source still has the file the replica applies from, so this shows nothing")
		}
		p.wantState(domain.ReplicaUnknown)

		p.sql(pairReplicaPort, "ALTER SYSTEM RESET recovery_min_apply_delay")
		p.sql(pairReplicaPort, "SELECT pg_reload_conf()")
		p.waitFor(pairReplicaPort, "SELECT count(*) = 9 FROM notes")
		p.waitFor(pairReplicaPort, "SELECT count(*) = 1 FROM pg_stat_wal_receiver")
		p.wantState(domain.ReplicaReceiving)
	})
}
