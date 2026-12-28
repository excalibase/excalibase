//go:build integration

package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/testutil/containerexec"
	"github.com/excalibase/provisioning-poc/internal/testutil/testimages"
)

// EXC-1371 on a real single host: a restore stops writes, gives up while its
// edit of pg_hba is slow, and opens the database again.

type slowDisk struct {
	pg      *rolePostgres
	docker  *provisioner.RealDockerClient
	adapter *DockerBackupAdapter
	inst    *domain.DatabaseInstance
}

// newSlowDisk is a server on which every edit of pg_hba takes seconds.
func newSlowDisk(t *testing.T, seconds int) *slowDisk {
	t.Helper()
	docker, err := provisioner.NewRealDockerClient(provisioner.DockerClientOptions{})
	if err != nil {
		t.Fatal(err)
	}
	pg := startRolePostgresImage(t, testimages.Postgres16)
	project := fmt.Sprintf("given-up-%d", time.Now().UnixNano()%1_000_000)
	id := pg.container.GetContainerID()
	if err := docker.RenameContainer(context.Background(), id, provisioner.DatabaseContainerName(project)); err != nil {
		t.Fatal(err)
	}
	pg.shell(t, fmt.Sprintf(`real=$(command -v sed); mv $real /usr/bin/sed.real; `+
		`printf '#!/bin/sh\nsleep %d\nexec /usr/bin/sed.real "$@"\n' > $real; chmod 755 $real`, seconds))
	a := NewDockerBackupAdapter(DockerBackupAdapterConfig{})
	a.SetDockerClient(docker)
	return &slowDisk{pg, docker, a, &domain.DatabaseInstance{ProjectID: project, Namespace: id,
		DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker}}
}

func TestAStopOfWritesGivenUpOnDoesNotShutTheCustomerOutLater(t *testing.T) {
	d := newSlowDisk(t, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := d.adapter.StopWrites(ctx, d.inst); err == nil {
		t.Fatal("stopped writes within a limit shorter than the edit")
	}
	if err := d.adapter.ResumeWrites(context.Background(), d.inst); err != nil {
		t.Fatal(err)
	}
	// Long enough for an edit still running to land.
	time.Sleep(8 * time.Second)

	_, lines, err := containerexec.Run(context.Background(), d.pg.container,
		[]string{"sh", "-c", "grep -c excalibase-restore /var/lib/postgresql/data/pg_hba.conf"})
	if err != nil || strings.TrimSpace(lines) != "0" {
		t.Errorf("reject lines in pg_hba: %q %v", lines, err)
	}
	d.pg.psql(t, "SELECT pg_reload_conf()")
	time.Sleep(time.Second)
	db := d.pg.connectDirect(t, "postgres", "p", "app")
	defer db.Close()
	if err := db.Ping(); err != nil {
		t.Errorf("the customer cannot sign in: %v", err)
	}
}

// An edit that never ends is not given up on; stopping the container ends it.
func TestStoppingTheContainerEndsAHungStopOfWrites(t *testing.T) {
	d := newSlowDisk(t, 3600)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- d.adapter.StopWrites(ctx, d.inst) }()
	select {
	case err := <-done:
		t.Fatalf("returned while the edit still ran: %v", err)
	case <-time.After(10 * time.Second):
	}
	if err := d.docker.StopContainer(context.Background(), d.inst.Namespace); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a stop whose edit was killed succeeded")
		}
	case <-time.After(time.Minute):
		t.Fatal("still waiting after the container stopped")
	}
}
