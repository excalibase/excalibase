//go:build integration

package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284 on a real engine: a position no backup of this database can serve is refused before anything is
// touched where that can be known, and where it cannot the database is put back and the answer says why.
func TestARestoreByPositionThatCannotBeMet_Postgres(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		t.Run(fmt.Sprintf("documentdb=%v", documentDB), func(t *testing.T) { positionThatCannotBeMet(t, documentDB) })
	}
}

// positionWorld is a real single-host project that a restore can be asked of.
type positionWorld struct {
	ctx      func() context.Context
	docker   *provisioner.RealDockerClient
	project  string
	psql     func(statement string) string
	world    *inPlaceWorld
	restorer *InPlaceRestore
	adapter  *DockerBackupAdapter
}

func newPositionWorld(t *testing.T, documentDB bool) *positionWorld {
	t.Helper()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Skipf("no docker daemon available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	t.Cleanup(cancel)
	project := fmt.Sprintf("it-rp-%d", time.Now().UnixNano()%1_000_000)
	prov := provisioner.NewDockerPostgreSQLProvisioner(docker)
	plan := config.TierConfig{Memory: "1Gi", CPU: "1", Instances: 1}
	t.Cleanup(func() {
		_ = docker.RemoveContainer(context.Background(), provisioner.DocumentDBGatewayName(project))
		_ = prov.Deprovision(context.Background(), provisioner.DatabaseContainerName(project), project)
	})
	result, err := prov.Provision(ctx, domain.ProvisioningRequest{ProjectName: project, DBType: domain.PostgreSQL, PostgresVersion: "17",
		DocumentDB: documentDB, Backup: &domain.BackupSettings{Enabled: true}}, plan, func(domain.ProvisioningStage) {})
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	database := result.DatabaseName
	if documentDB {
		database = config.DocumentDBDatabase
	}
	psql := func(statement string) string {
		out, err := docker.ExecInContainerStdin(ctx, provisioner.DatabaseContainerName(project),
			[]string{"psql", "-U", "postgres", "-d", database, "-tAqX", "-v", "ON_ERROR_STOP=1", "-f", "-"}, statement)
		if err != nil {
			t.Fatalf("%s: %v: %s", statement, err, out)
		}
		return strings.TrimSpace(out)
	}
	world, restorer := newInPlaceWorld(t, &domain.DatabaseInstance{ProjectID: project, OrgID: "org", DBType: domain.PostgreSQL,
		DeploymentMode: domain.ModeDocker, Tier: domain.Standard, Status: string(domain.StatusActive), Namespace: result.Namespace,
		DatabaseName: result.DatabaseName, Username: result.Username, PostgresVersion: "17", DocumentDB: documentDB,
		StorageSize: "50Gi", BackupEnabled: boolPtr(true)})
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Runner: newRealDockerRunnerForTest(t), Uploader: newFakeS3Uploader(),
		Records: &fakeBackupRecordStore{}, Bucket: "it", Instances: world.instances})
	adapter.SetDockerClient(docker)
	adapter.SetStreamer(NewDockerStreamer(docker.RawClient()))
	adapter.SetRestorePlanSource(&fakeRestorePlans{plan: RestorePlan{Tier: domain.Standard, Config: plan}})
	adapter.SetDatabaseProbe(alwaysAnswers{})
	adapter.SetRestoreReadyTimeout(5 * time.Minute)
	return &positionWorld{ctx: func() context.Context { return ctx }, docker: docker, project: project, psql: psql, world: world, restorer: restorer, adapter: adapter}
}

func (p *positionWorld) source(t *testing.T) *domain.DatabaseInstance {
	t.Helper()
	inst, err := p.world.instances.FindByProjectID(p.project)
	if err != nil || inst == nil {
		t.Fatalf("project row: %v", err)
	}
	return inst
}

func (p *positionWorld) runMajor(t *testing.T, major string) {
	t.Helper()
	row := p.source(t)
	row.PostgresVersion = major
	if err := p.world.instances.Update(row); err != nil {
		t.Fatal(err)
	}
}

func (p *positionWorld) restore(req domain.RestoreRequest) error {
	req.Mode, req.ConfirmReplace = domain.RestoreModeInPlace, true
	return p.restorer.Restore(p.ctx(), p.adapter, p.project, req)
}

func (p *positionWorld) requireUntouched(t *testing.T, what string, req domain.RestoreRequest, says string) {
	t.Helper()
	name := provisioner.DatabaseContainerName(p.project)
	before, err := p.docker.ContainerState(p.ctx(), name)
	if err != nil {
		t.Fatal(err)
	}
	err = p.restore(req)
	t.Logf("%s: %v", what, err)
	if err == nil || !strings.Contains(err.Error(), says) {
		t.Errorf("%s: got %v, want a refusal saying %q", what, err, says)
	}
	after, err := p.docker.ContainerState(p.ctx(), name)
	if err != nil || after.ID != before.ID || !after.StartedAt.Equal(before.StartedAt) {
		t.Errorf("%s: the database was touched: %v", what, err)
	}
	if row := p.source(t); row.Status != string(domain.StatusActive) {
		t.Errorf("%s: the project is %s", what, row.Status)
	}
	p.psql("SELECT 1 FROM written;")
}

// requirePutBack is a transaction the backup does not replay: nothing says so before the recovery runs.
func (p *positionWorld) requirePutBack(t *testing.T, xid string) {
	t.Helper()
	var outcome *InPlaceRestoreError
	if err := p.restore(domain.RestoreRequest{TargetXID: xid}); !errors.As(err, &outcome) {
		t.Fatalf("a transaction the backup does not replay: %v", err)
	}
	t.Logf("the customer reads: %s", outcome.Public)
	if !strings.Contains(outcome.Public, "The database is back as it was") ||
		!strings.Contains(outcome.Public, "The point you asked for was not found in the backup that was used") {
		t.Errorf("says %q", outcome.Public)
	}
	if got := p.psql("SELECT id FROM written;"); got != "1" {
		t.Errorf("the database holds %q after going back", got)
	}
	p.psql("INSERT INTO written VALUES (2);")
	if row := p.source(t); row.Status != string(domain.StatusActive) {
		t.Errorf("the project is %s", row.Status)
	}
}

func positionThatCannotBeMet(t *testing.T, documentDB bool) {
	p := newPositionWorld(t, documentDB)
	p.psql("CREATE TABLE written (id int PRIMARY KEY);")
	// A transaction and a position from before the only backup, segments earlier.
	xid := p.psql("SELECT pg_current_xact_id();")
	lsn := p.psql("SELECT pg_current_wal_lsn();")
	for i := range 3 {
		p.psql(fmt.Sprintf("CREATE TABLE filler_%d (); SELECT pg_switch_wal();", i))
	}
	p.psql("CHECKPOINT;")
	if _, err := p.adapter.TakeSafetyBackup(p.ctx(), p.source(t)); err != nil {
		t.Fatalf("the only backup: %v", err)
	}
	p.psql("INSERT INTO written VALUES (1);")

	const earlier = "choose a time, or an earlier backup"
	p.requireUntouched(t, "an LSN only a newer backup could serve", domain.RestoreRequest{TargetLSN: lsn}, earlier)
	p.runMajor(t, "18")
	for kind, req := range positions() {
		p.requireUntouched(t, "old major, "+kind, req, earlier)
	}
	p.requireUntouched(t, "old major, time", domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: time.Now()}}, "backup")
	p.runMajor(t, "17")

	p.requirePutBack(t, xid)
}
