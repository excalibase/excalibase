package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type recordingEgressWaiter struct {
	ensured  []string
	released []string
	failOn   string

	namespaceExists bool
}

func (w *recordingEgressWaiter) NamespaceExists(context.Context, string) (bool, error) {
	return w.namespaceExists, nil
}

func (w *recordingEgressWaiter) ReleaseFinishedJobDisks(_ context.Context, inst *domain.DatabaseInstance) error {
	w.released = append(w.released, inst.Namespace+"/"+inst.ProjectID)
	if inst.ProjectID == w.failOn {
		return errors.New("api server down")
	}
	return nil
}

func (w *recordingEgressWaiter) EnsureBackupEgressWait(_ context.Context, namespace, projectID string) (bool, error) {
	w.ensured = append(w.ensured, namespace+"/"+projectID)
	if projectID == w.failOn {
		return false, errors.New("api server down")
	}
	return true, nil
}

func waitSweepProject(projectID string, dbType domain.DatabaseType, mode domain.DeploymentMode, backups bool, status string) *domain.DatabaseInstance {
	return &domain.DatabaseInstance{
		ProjectID: projectID, Namespace: "org1-" + projectID, DBType: dbType, DeploymentMode: mode,
		BackupEnabled: &backups, Status: status,
	}
}

// EXC-586: every running Kubernetes MySQL project with backups gets the wait
// on MOCO's CronJob, so one made before the fix, or remade by MOCO, heals.
func TestMySQLBackupWaitSweep(t *testing.T) {
	store := emptyInstanceStore(t)
	active := string(domain.StatusActive)
	projects := []*domain.DatabaseInstance{
		waitSweepProject("my1", domain.MySQL, domain.ModeK8s, true, active),
		waitSweepProject("broken", domain.MySQL, domain.ModeK8s, true, active),
		waitSweepProject("my2", domain.MySQL, domain.ModeK8s, true, active),
		waitSweepProject("nobackups", domain.MySQL, domain.ModeK8s, false, active),
		waitSweepProject("paused", domain.MySQL, domain.ModeK8s, true, "PAUSED"),
		waitSweepProject("pg", domain.PostgreSQL, domain.ModeK8s, true, active),
		waitSweepProject("host", domain.MySQL, domain.ModeDocker, true, active),
	}
	empty := waitSweepProject("empty", domain.MySQL, domain.ModeK8s, true, active)
	empty.NoDatabase = true
	for _, inst := range append(projects, empty) {
		if err := store.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	waiter := &recordingEgressWaiter{failOn: "broken"}
	NewMySQLBackupWaitSweep(waiter, store, NewLeadership(AlwaysLeader{})).Sweep(context.Background())
	slices.Sort(waiter.ensured)
	want := []string{"org1-broken/broken", "org1-my1/my1", "org1-my2/my2"}
	if !slices.Equal(waiter.ensured, want) {
		t.Errorf("ensured %v, want %v (a failing project must not stop the rest)", waiter.ensured, want)
	}
	// EXC-1176: finished runs give their disks back also while the project is
	// paused or has backups turned off.
	slices.Sort(waiter.released)
	wantReleased := []string{"org1-broken/broken", "org1-my1/my1", "org1-my2/my2", "org1-nobackups/nobackups", "org1-paused/paused"}
	if !slices.Equal(waiter.released, wantReleased) {
		t.Errorf("released %v, want %v", waiter.released, wantReleased)
	}
}

func TestMySQLBackupWaitSweep_OnlyTheLeader(t *testing.T) {
	store := emptyInstanceStore(t)
	if err := store.Create(waitSweepProject("my1", domain.MySQL, domain.ModeK8s, true, string(domain.StatusActive))); err != nil {
		t.Fatal(err)
	}
	waiter := &recordingEgressWaiter{}
	NewMySQLBackupWaitSweep(waiter, store, NewLeadership(neverLeader{})).Sweep(context.Background())
	NewMySQLBackupWaitSweep(waiter, store, NewLeadership(erroringLock{err: errors.New("down")})).Sweep(context.Background())
	if len(waiter.ensured) != 0 {
		t.Errorf("a follower swept: %v", waiter.ensured)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewMySQLBackupWaitSweep(waiter, store, NewLeadership(AlwaysLeader{})).Run(ctx, time.Hour)
	if len(waiter.ensured) != 1 {
		t.Errorf("Run did not sweep once before it stopped: %v", waiter.ensured)
	}
}

// A removed or never-built project has no namespace left to call into, so the
// pass says nothing about it; anywhere else a failure to release stays visible.
func TestMySQLBackupWaitSweep_QuietWhenADeadProjectsNamespaceIsGone(t *testing.T) {
	deleting, failed, active := string(domain.StatusDeleting), string(domain.StageFailed), string(domain.StatusActive)
	for name, tc := range map[string]struct {
		status string
		exists bool
		logs   bool
	}{
		"being deleted, namespace gone":   {status: deleting},
		"failed, namespace gone":          {status: failed},
		"failed, namespace still there":   {status: failed, exists: true, logs: true},
		"live project lost its namespace": {status: active, logs: true},
	} {
		t.Run(name, func(t *testing.T) {
			store := emptyInstanceStore(t)
			if err := store.Create(waitSweepProject("my1", domain.MySQL, domain.ModeK8s, false, tc.status)); err != nil {
				t.Fatal(err)
			}
			logged := captureLog(t)
			waiter := &recordingEgressWaiter{failOn: "my1", namespaceExists: tc.exists}
			NewMySQLBackupWaitSweep(waiter, store, NewLeadership(AlwaysLeader{})).Sweep(context.Background())
			if got := strings.Contains(logged(), "release job disks"); got != tc.logs {
				t.Errorf("logged = %v, want %v: %q", got, tc.logs, logged())
			}
		})
	}
}
