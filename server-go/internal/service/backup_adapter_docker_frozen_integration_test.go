//go:build integration

package service

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1284: a frozen database takes a connection and never answers it. Nothing that asks it may wait without
// end, and no other project may wait for it.

// freeze stops the server's first process: the engine goes on running commands beside it.
func (s *shippingPostgres) freeze(t *testing.T) {
	t.Helper()
	if out, err := exec.Command("docker", "kill", "--signal", "STOP", s.id).CombinedOutput(); err != nil {
		t.Fatalf("freeze: %v: %s", err, out)
	}
}

// endsWithin fails the test when call has not returned in limit; it is then left running.
func endsWithin(t *testing.T, limit time.Duration, call func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("still waiting after %s", limit)
		return nil
	}
}

func frozenProject(t *testing.T) (*shippingPostgres, *fakeBackupRecordStore) {
	t.Helper()
	s := newShippingPostgres(t, goodArchive)
	on := true
	s.inst.BackupEnabled, s.inst.Status, s.inst.DBType = &on, string(domain.StatusActive), domain.PostgreSQL
	s.inst.OrgID, s.inst.Tier = "org", domain.Standard
	return s, s.adapter.records.(*fakeBackupRecordStore)
}

func TestAFrozenDatabaseDoesNotHoldUpTheSweepOfTheOthers(t *testing.T) {
	frozen, _ := frozenProject(t)
	healthy := newShippingPostgres(t, goodArchive)
	segment := healthy.write(t)
	healthy.sql(t, "SELECT pg_switch_wal()")
	_, store, _, _, _ := setupDockerAdapter(t)
	on := true
	// The frozen one is listed first.
	for id, container := range map[string]string{"a-frozen": frozen.id, "b-healthy": healthy.id} {
		if err := store.Create(&domain.DatabaseInstance{ProjectID: id, OrgID: "org", Namespace: container, Status: "ACTIVE",
			DBType: domain.PostgreSQL, DeploymentMode: domain.ModeDocker, BackupEnabled: &on}); err != nil {
			t.Fatal(err)
		}
	}
	frozen.freeze(t)
	sweep := NewHostPostgresWALSweep(frozen.adapter, store, leadsAlways{})
	_ = endsWithin(t, time.Minute, func() error { sweep.Sweep(context.Background()); return nil })
	healthy.adapter.uploader = frozen.uploader
	objects, err := frozen.uploader.List(t.Context(), "it", "backups/b-healthy/")
	if err != nil || !strings.Contains(objectKeys(objects), segment) {
		t.Errorf("the other project's segment %s was not shipped: %v %v", segment, objects, err)
	}
	// The question it could not answer does not stay running in it.
	time.Sleep(12 * time.Second)
	out, _ := exec.Command("docker", "exec", frozen.id, "sh", "-c", "cat /proc/[0-9]*/comm").CombinedOutput()
	if strings.Contains(string(out), "psql") {
		t.Errorf("psql left running in the frozen database: %s", out)
	}
}

func objectKeys(objects []S3Object) string {
	var keys []string
	for _, object := range objects {
		keys = append(keys, object.Key)
	}
	return strings.Join(keys, " ")
}

func TestAFrozenDatabaseDoesNotHoldUpItsOwnWALLock(t *testing.T) {
	s, _ := frozenProject(t)
	s.adapter.walArchived = provisioner.NewPoller(200*time.Millisecond, 3*time.Second)
	s.freeze(t)
	err := endsWithin(t, time.Minute, func() error { return s.adapter.RefreshWALArchive(context.Background(), s.inst) })
	if !errors.Is(err, ErrWALNotArchived) {
		t.Errorf("RefreshWALArchive = %v", err)
	}
	_ = endsWithin(t, time.Minute, func() error { return s.adapter.ShipWAL(context.Background(), s.inst) })
}

func TestABackupOfAFrozenDatabaseFails(t *testing.T) {
	s, _ := frozenProject(t)
	s.freeze(t)
	err := endsWithin(t, time.Minute, func() error {
		_, err := s.adapter.TriggerManual(context.Background(), s.inst)
		return err
	})
	if err == nil {
		t.Error("a frozen database was backed up")
	}
}

func TestAPauseOfAFrozenDatabaseIsRefused(t *testing.T) {
	s, _ := frozenProject(t)
	_, store, _, _, _ := setupDockerAdapter(t)
	s.inst.DeploymentMode = domain.ModeDocker
	if err := store.Create(s.inst); err != nil {
		t.Fatal(err)
	}
	pauser := &fakePauser{}
	backups := NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]BackupAdapter{domain.ModeDocker: s.adapter}, "")
	pause := NewPauseService(PauseServiceConfig{Instances: store, Backups: backups,
		Pausers: map[domain.DeploymentMode]provisioner.Pauser{domain.ModeDocker: pauser}})
	s.freeze(t)
	err := endsWithin(t, time.Minute, func() error {
		return pause.Pause(context.Background(), s.inst.ProjectID, domain.PauseReasonManual)
	})
	row, _ := store.FindByProjectID(s.inst.ProjectID)
	if err == nil || pauser.pauseCalls != 0 || row.Status != string(domain.StatusActive) {
		t.Errorf("Pause = %v, stopped %d times, status %s", err, pauser.pauseCalls, row.Status)
	}
}

func TestARestoreInPlaceOfAFrozenDatabaseIsRefused(t *testing.T) {
	s, _ := frozenProject(t)
	world, restorer := newInPlaceWorld(t, s.inst)
	s.adapter.SetInstanceStore(world.instances)
	docker, err := s.adapter.dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.adapter.TriggerManual(t.Context(), s.inst); err != nil {
		t.Fatalf("a backup to restore from: %v", err)
	}
	s.freeze(t)
	err = endsWithin(t, 3*time.Minute, func() error {
		return restorer.Restore(context.Background(), s.adapter, s.inst.ProjectID,
			domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: s.inst.ProjectID})
	})
	state, serr := docker.ContainerState(t.Context(), s.id)
	if err == nil || serr != nil || !state.Found {
		t.Errorf("Restore = %v, container there: %v %v", err, state.Found, serr)
	}
	t.Logf("the customer reads: %v", err)
}

func (s *shippingPostgres) asRoot(t *testing.T, script string) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", "-u", "0", s.id, "sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("%s: %v: %s", script, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *shippingPostgres) engine(t *testing.T, args ...string) {
	t.Helper()
	if out, err := exec.Command("docker", append(args, s.id)...).CombinedOutput(); err != nil {
		t.Fatalf("docker %v: %v: %s", args, err, out)
	}
}

// stallClosingEdits makes the edit that shuts the network out stand still, as on a disk that does not answer.
func (s *shippingPostgres) stallClosingEdits(t *testing.T) {
	t.Helper()
	s.asRoot(t, `printf '#!/bin/sh\ncase "$*" in *1i*) while [ -e /tmp/stall ]; do sleep 0.05; done;; esac\nexec /bin/sed "$@"\n' > /usr/local/bin/sed
chmod 755 /usr/local/bin/sed && touch /tmp/stall`)
}

// networkLogin is what a customer gets: "" when the login works.
func (s *shippingPostgres) networkLogin(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("docker", "exec", "-e", "PGPASSWORD="+s.password, s.id,
		"psql", "-h", "127.0.0.1", "-U", "postgres", "-tAc", "SELECT 1").CombinedOutput()
	if err != nil {
		return string(out)
	}
	return ""
}

// stoppedHalfwayFor is a project whose write stop was given up with its closing edit still standing still.
func stoppedHalfwayFor(t *testing.T, project string) *shippingPostgres {
	t.Helper()
	s := newShippingPostgres(t, goodArchive)
	s.inst.ProjectID = project
	// Reopening finds the database by its project's name.
	if out, err := exec.Command("docker", "rename", s.id, provisioner.DatabaseContainerName(project)).CombinedOutput(); err != nil {
		t.Fatalf("rename: %v: %s", err, out)
	}
	s.stallClosingEdits(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := s.adapter.StopWrites(ctx, s.inst); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("StopWrites = %v", err)
	}
	return s
}

func TestAStalledStopNeverClosesADatabaseThatWasReopened(t *testing.T) {
	s := stoppedHalfwayFor(t, "wal-late-stop")
	lifted := time.AfterFunc(3*time.Second, func() { _ = exec.Command("docker", "exec", "-u", "0", s.id, "rm", "-f", "/tmp/stall").Run() })
	defer lifted.Stop()
	if err := endsWithin(t, time.Minute, func() error { return s.adapter.ResumeWrites(context.Background(), s.inst) }); err != nil {
		t.Fatalf("ResumeWrites = %v", err)
	}
	time.Sleep(3 * time.Second)
	// Any later reload loads what is on disk.
	s.sql(t, "SELECT pg_reload_conf()")
	time.Sleep(time.Second)
	if refused := s.networkLogin(t); refused != "" {
		t.Errorf("shut after it was said to be open: %s", refused)
	}
}

func TestAReopeningOfAFrozenDatabaseGivesUpAndOpensItLater(t *testing.T) {
	s := stoppedHalfwayFor(t, "wal-late-frozen")
	// Frozen whole, the edit with it: nothing of it ends until it thaws.
	s.engine(t, "pause")
	thawed := false
	defer func() {
		if !thawed {
			s.engine(t, "unpause")
		}
	}()
	err := endsWithin(t, time.Minute, func() error {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return s.adapter.ResumeWrites(ctx, s.inst)
	})
	if err == nil {
		t.Fatal("a frozen database was said to be open")
	}
	s.engine(t, "unpause")
	thawed = true
	s.asRoot(t, "rm -f /tmp/stall")
	if err := endsWithin(t, time.Minute, func() error { return s.adapter.ResumeWrites(context.Background(), s.inst) }); err != nil {
		t.Fatalf("ResumeWrites after the thaw = %v", err)
	}
	if refused := s.networkLogin(t); refused != "" {
		t.Errorf("still shut: %s", refused)
	}
}

func TestABackupOfADatabaseThatFreezesMidwayEnds(t *testing.T) {
	s, records := frozenProject(t)
	docker, err := s.adapter.dockerClient()
	if err != nil {
		t.Fatal(err)
	}
	runner := newRealDockerRunnerForTest(t)
	runner.silence = 10 * time.Second
	s.adapter.runner = runner
	// Large enough to be caught while it streams.
	s.sql(t, "INSERT INTO written SELECT generate_series(1, 6000000)")
	done := make(chan error, 1)
	go func() {
		_, err := s.adapter.TriggerManual(context.Background(), s.inst)
		done <- err
	}()
	sender := ""
	for attempt := 0; attempt < 2000 && sender == ""; attempt++ {
		sender = s.sql(t, "SELECT pid FROM pg_stat_progress_basebackup WHERE phase = 'streaming database files' LIMIT 1")
	}
	if sender == "" {
		t.Fatal("the backup was never seen streaming")
	}
	s.asRoot(t, "kill -STOP "+sender)
	s.freeze(t)
	select {
	case err = <-done:
	case <-time.After(time.Minute):
		t.Fatal("still waiting a minute after the database froze")
	}
	saved, _ := records.ListByProject(t.Context(), s.inst.ProjectID)
	objects, _ := s.uploader.List(t.Context(), "it", "backups/")
	if !errors.Is(err, errBackupSilent) || len(saved) != 1 || saved[0].Status != "FAILED" || strings.Contains(objectKeys(objects), ".tar.gz") {
		t.Errorf("backup = %v, records %+v, objects %s", err, saved, objectKeys(objects))
	}
	// Thawed, what was left of it goes on its own.
	s.asRoot(t, "kill -CONT "+sender)
	s.engine(t, "kill", "--signal", "CONT")
	left := ""
	for attempt := 0; attempt < 60; attempt++ {
		time.Sleep(time.Second)
		out, _ := docker.ExecInContainerStdin(t.Context(), s.id, []string{"sh", "-s"}, "cat /proc/[0-9]*/comm\n")
		if left = out; !strings.Contains(left, "pg_basebackup") {
			return
		}
	}
	t.Errorf("pg_basebackup still runs a minute after the thaw: %s", left)
}
