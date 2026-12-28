package provisioner

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// silentPods is a cluster whose execs never answer: they end only when the caller gives them up.
type silentPods struct{ *k8s.MockClient }

func (silentPods) ExecInPod(ctx context.Context, _, _, _ string, _ []string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

func (s silentPods) ExecInPodStdin(ctx context.Context, namespace, pod, container string, cmd []string, _ string) (string, error) {
	return s.ExecInPod(ctx, namespace, pod, container, cmd)
}

// EXC-1260: a restore waits for the primary to answer; an exec that never returns must not hold it, or the
// poller's budget is never looked at again.
func TestMySQLWaitsAreNotHeldByAnExecThatNeverReturns(t *testing.T) {
	for name, call := range map[string]func(context.Context, *MySQLProvisioner, Poller) error{
		"a restore being loaded": func(ctx context.Context, p *MySQLProvisioner, poller Poller) error {
			inst := &domain.DatabaseInstance{ProjectID: mysqlTestProject, Namespace: mysqlTestNS, Infra: domain.NewInfraNames(mysqlTestProject)}
			return p.AwaitLoaded(ctx, poller, inst)
		},
		"a restored cluster not yet serving": func(ctx context.Context, p *MySQLProvisioner, poller Poller) error {
			return p.AwaitRestored(ctx, poller, mysqlTestNS, mysqlTestProject, 1)
		},
		"creating the database": func(ctx context.Context, p *MySQLProvisioner, _ Poller) error {
			_, err := p.createDatabase(ctx, mysqlTestNS, mysqlTestProject, "app", NewProvisionContext(nil, nil))
			return err
		},
		"the statements after a restore": func(ctx context.Context, p *MySQLProvisioner, _ Poller) error {
			return p.ForgetEndUserSessions(ctx, mysqlTestNS, mysqlTestProject)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mock, ready := newMySQLTest(t)
			opts := k8s.MySQLClusterOpts{ProjectID: mysqlTestProject, Namespace: mysqlTestNS, Tier: mysqlFree, Image: mysqlTestImage(t)}
			source := k8s.MySQLRestoreSource{Namespace: "org1-proj-src", ProjectID: "proj-src", Point: time.Now(), CredentialsSecret: k8s.MySQLRestoreSourceAccessName}
			if err := ready.ApplyRestoredCluster(context.Background(), opts, source, restoreJobOpts()); err != nil {
				t.Fatalf("ApplyRestoredCluster: %v", err)
			}
			prov := NewMySQLProvisioner(silentPods{mock})
			prov.probeTimeout, prov.statementTimeout = 20*time.Millisecond, 20*time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			err := call(ctx, prov, NewPoller(time.Millisecond, 100*time.Millisecond))

			if ctx.Err() != nil {
				t.Fatalf("still waited for after 5s: %v", err)
			}
			if err == nil {
				t.Fatal("a primary that never answered was taken as answering")
			}
			if errors.Is(err, context.Canceled) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
