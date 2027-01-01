package service

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

type recordingScheduleMover struct {
	moved  []string
	failOn string
	// already holds the projects whose policy is on the schedule.
	already map[string]bool
}

func (m *recordingScheduleMover) EnsureBackupSchedule(_ context.Context, namespace, projectID, schedule string) (bool, error) {
	m.moved = append(m.moved, namespace+"/"+projectID+"="+schedule)
	if projectID == m.failOn {
		return false, errors.New("api server down")
	}
	return !m.already[projectID], nil
}

func scheduleSweepProject(projectID string, tier domain.TierType, schedule string) *domain.DatabaseInstance {
	inst := waitSweepProject(projectID, domain.MySQL, domain.ModeK8s, true, string(domain.StatusActive))
	inst.Tier, inst.BackupSchedule = tier, schedule
	return inst
}

// EXC-1084: a MySQL project made when backups ran hourly or every 6 hours is
// moved to the daily schedule, and its row says so, on every tier.
func TestMySQLBackupScheduleSweep_MovesOldProjectsToTheDailySchedule(t *testing.T) {
	store := emptyInstanceStore(t)
	projects := []*domain.DatabaseInstance{
		scheduleSweepProject("free", domain.Free, "0 */6 * * *"),
		scheduleSweepProject("std", domain.Standard, "0 * * * *"),
		scheduleSweepProject("ent", domain.Enterprise, "0 * * * *"),
		scheduleSweepProject("broken", domain.Free, "0 */6 * * *"),
		scheduleSweepProject("done", domain.Standard, config.DefaultBackupSchedule),
		waitSweepProject("nobackups", domain.MySQL, domain.ModeK8s, false, string(domain.StatusActive)),
		waitSweepProject("paused", domain.MySQL, domain.ModeK8s, true, "PAUSED"),
		waitSweepProject("pg", domain.PostgreSQL, domain.ModeK8s, true, string(domain.StatusActive)),
		scheduleSweepProject("host", domain.Free, "0 */6 * * *"),
	}
	projects[len(projects)-1].DeploymentMode = domain.ModeDocker
	for _, inst := range projects {
		if inst.Tier == "" {
			inst.Tier = domain.Free
		}
		if err := store.Create(inst); err != nil {
			t.Fatal(err)
		}
	}
	mover := &recordingScheduleMover{failOn: "broken", already: map[string]bool{"done": true}}
	NewMySQLBackupScheduleSweep(mover, store, NewLeadership(AlwaysLeader{}), nil).Sweep(context.Background())

	slices.Sort(mover.moved)
	daily := "=" + config.DefaultBackupSchedule
	want := []string{"org1-broken/broken" + daily, "org1-done/done" + daily, "org1-ent/ent" + daily, "org1-free/free" + daily, "org1-std/std" + daily}
	if !slices.Equal(mover.moved, want) {
		t.Errorf("moved %v, want %v (a failing project must not stop the rest; paused, Postgres, single-host and no-backup projects get no policy write)", mover.moved, want)
	}
	for id, wantRow := range map[string]string{"free": config.DefaultBackupSchedule, "host": config.DefaultBackupSchedule, "paused": "", "std": config.DefaultBackupSchedule, "ent": config.DefaultBackupSchedule, "broken": "0 */6 * * *"} {
		row, err := store.FindByProjectID(id)
		if err != nil || row == nil || row.BackupSchedule != wantRow {
			t.Errorf("%s: row schedule %v, want %q (%v)", id, row, wantRow, err)
		}
	}
}

func TestMySQLBackupScheduleSweep_OnlyTheLeader(t *testing.T) {
	store := emptyInstanceStore(t)
	if err := store.Create(scheduleSweepProject("my1", domain.Free, "0 */6 * * *")); err != nil {
		t.Fatal(err)
	}
	mover := &recordingScheduleMover{}
	NewMySQLBackupScheduleSweep(mover, store, NewLeadership(neverLeader{}), nil).Sweep(context.Background())
	NewMySQLBackupScheduleSweep(mover, store, NewLeadership(erroringLock{err: errors.New("down")}), nil).Sweep(context.Background())
	if len(mover.moved) != 0 {
		t.Errorf("a follower moved schedules: %v", mover.moved)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewMySQLBackupScheduleSweep(mover, store, NewLeadership(AlwaysLeader{}), nil).Run(ctx, time.Hour)
	if len(mover.moved) != 1 {
		t.Errorf("Run did not sweep once before it stopped: %v", mover.moved)
	}
}
