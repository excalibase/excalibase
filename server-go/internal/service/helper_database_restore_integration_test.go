//go:build integration

package service

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371: the step a restore in place runs, through the platform's own way into a single host's container.
func TestARestoreInPlaceBringsTheHelperBackOnARealServer(t *testing.T) {
	c := newHelperCase(t, testimages.Postgres16Alpine)
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	svc := &ProvisioningService{dockerClient: docker}
	// The row of a project an earlier restore left stopped reads RESTORING.
	inst := &domain.DatabaseInstance{ProjectID: "p-restore", Namespace: c.pg.container.GetContainerID(), DatabaseName: "app",
		Username: customerOwner, DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, Status: string(domain.StatusRestoring)}

	svc.restoreHelperDatabase(context.Background(), inst)

	if got := scanString(t, c.admin, "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname = 'app_shadow'"); got != customerOwner {
		t.Fatalf("owner %q", got)
	}
}
