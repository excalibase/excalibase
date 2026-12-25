package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

type prefixDocker struct {
	provisioner.DockerClient
	asked []string
	err   error
}

// ExecInContainerStdin answers, and a script that ran prints its end marker.
func (d *prefixDocker) ExecInContainerStdin(ctx context.Context, id string, cmd []string, stdin string) (string, error) {
	out, err := d.answer(ctx, id, cmd, stdin)
	return ranToTheEnd(stdin, out, err)
}

func (d *prefixDocker) answer(_ context.Context, id string, _ []string, _ string) (string, error) {
	d.asked = append(d.asked, id)
	return "%m [%p] \n", d.err
}

// EXC-1207: the pass reaches every running single-host Postgres made before, and no other project.
func TestReconcileHostLogLoginsReachesRunningHostPostgres(t *testing.T) {
	store := emptyInstanceStore(t)
	for id, change := range map[string]func(*domain.DatabaseInstance){
		"pg":     func(*domain.DatabaseInstance) {},
		"mysql":  func(i *domain.DatabaseInstance) { i.DBType = domain.MySQL },
		"paused": func(i *domain.DatabaseInstance) { i.Status = string(domain.StatusPaused) },
		"k8s":    func(i *domain.DatabaseInstance) { i.DeploymentMode = domain.ModeK8s },
	} {
		inst := &domain.DatabaseInstance{ProjectID: id, OrgID: "org", DBType: domain.PostgreSQL,
			DeploymentMode: domain.ModeDocker, Status: string(domain.StatusActive), Namespace: "ctr-" + id}
		change(inst)
		if err := store.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	docker := &prefixDocker{}
	svc := &ProvisioningService{store: store, dockerClient: docker}

	report := svc.ReconcileHostLogLogins(context.Background())
	if len(report.Failed) != 0 || report.Updated != 1 || docker.asked[0] != "ctr-pg" || docker.asked[len(docker.asked)-1] != "ctr-pg" {
		t.Fatalf("report=%+v asked=%v", report, docker.asked)
	}

	docker.err = errors.New("no answer")
	if report = svc.ReconcileHostLogLogins(context.Background()); len(report.Failed) != 1 || report.Updated != 0 {
		t.Fatalf("report=%+v", report)
	}
	logHostLogLogins(report)

	if report = (&ProvisioningService{store: store}).ReconcileHostLogLogins(context.Background()); report.Updated != 0 {
		t.Fatalf("with no engine: %+v", report)
	}
}
