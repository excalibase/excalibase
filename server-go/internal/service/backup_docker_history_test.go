package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

var historyStart = time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Minute)

func atMinute(m int) time.Time { return historyStart.Add(time.Duration(m) * time.Minute) }

// rebuiltProject has a backup at each of backups and a rebuild at each of rebuilds, in minutes.
func rebuiltProject(t *testing.T, backups, rebuilds []int) (*DockerBackupAdapter, *fakeS3Uploader, *domain.DatabaseInstance) {
	t.Helper()
	uploader, records := newFakeS3Uploader(), &fakeBackupRecordStore{}
	for _, m := range backups {
		record := &domain.BackupRecord{ID: fmt.Sprintf("b%d", m), ProjectID: "proj-h", Status: "COMPLETED",
			Timestamp: atMinute(m).Format(time.RFC3339), PostgresVersion: "17"}
		if err := records.Save(context.Background(), record); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range rebuilds {
		key := fmt.Sprintf("backups/proj-h/replaced/%d", atMinute(m).UnixNano())
		if _, err := uploader.Upload(context.Background(), "it", key, strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	adapter := NewDockerBackupAdapter(DockerBackupAdapterConfig{Uploader: uploader, Records: records, Bucket: "it"})
	return adapter, uploader, &domain.DatabaseInstance{ProjectID: "proj-h", PostgresVersion: "17"}
}

func timeRequest(m int) domain.RestoreRequest {
	return domain.RestoreRequest{TargetTime: &domain.ZonedTime{Time: atMinute(m)}}
}

func TestAMomentIsRestoredFromABackupOfTheDatabaseLiveThen(t *testing.T) {
	// Backups at 0, 9 (the safety copy), 12 (after the first rebuild); rebuilds at 10 and 20.
	adapter, _, project := rebuiltProject(t, []int{0, 9, 12, 19}, []int{10, 20})
	for _, c := range []struct {
		moment int
		want   string
	}{{5, "b0"}, {10, "b9"}, {15, "b12"}, {20, "b19"}} {
		got, err := adapter.resolveSourceBackup(context.Background(), project, timeRequest(c.moment))
		if err != nil || got.ID != c.want {
			t.Errorf("minute %d: got %v %v, want %s", c.moment, got, err, c.want)
		}
	}
}

func TestAMomentNoBackupReachesSaysWhatCanBeRestored(t *testing.T) {
	for name, c := range map[string]struct {
		backups []int
		want    []string
	}{
		"a backup follows": {[]int{0, 9, 18}, []string{"rebuilt by a restore at " + atMinute(10).Format(time.RFC3339) + "", "first backup started at " + atMinute(18).Format(time.RFC3339) + ""}},
		"none follows yet": {[]int{0, 9}, []string{"rebuilt by a restore at " + atMinute(10).Format(time.RFC3339) + "", "take one"}},
	} {
		adapter, _, project := rebuiltProject(t, c.backups, []int{10})
		err := adapter.CheckRestoreTarget(context.Background(), project, timeRequest(15))
		if !errors.Is(err, ErrRestoreTargetInvalid) {
			t.Fatalf("%s: got %v, want a refused target", name, err)
		}
		for _, part := range c.want {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s: %q does not say %q", name, err, part)
			}
		}
	}
}

func TestANamedBackupAndAMomentOfAnotherDatabaseAreRefused(t *testing.T) {
	adapter, _, project := rebuiltProject(t, []int{0, 12}, []int{10})
	req := timeRequest(15)
	req.BackupID = "b0"
	if _, err := adapter.resolveSourceBackup(context.Background(), project, req); !errors.Is(err, ErrRestoreTargetInvalid) {
		t.Errorf("got %v, want a refused target", err)
	}
	// Named alone it is restored as it was, whatever came after.
	if got, err := adapter.resolveSourceBackup(context.Background(), project, domain.RestoreRequest{BackupID: "b0"}); err != nil || got.ID != "b0" {
		t.Errorf("got %v %v, want b0", got, err)
	}
}

func TestARebuiltDatabaseHasItsOwnWAL(t *testing.T) {
	adapter, _, project := rebuiltProject(t, nil, []int{10})
	first, err := adapter.walsPrefix(context.Background(), project, time.Time{})
	if err != nil || first != "backups/proj-h/wals/" {
		t.Errorf("first database: %q %v", first, err)
	}
	rebuilt, err := adapter.walsPrefix(context.Background(), project, atMinute(10))
	if err != nil || rebuilt != fmt.Sprintf("backups/proj-h/rebuilt-%d/wals/", atMinute(10).UnixNano()) {
		t.Errorf("rebuilt database: %q %v", rebuilt, err)
	}
}

func TestRetentionRemovesAnEarlierDatabasesWALOnceItsBackupsExpired(t *testing.T) {
	adapter, uploader, project := rebuiltProject(t, []int{0, 12}, []int{10})
	ctx := context.Background()
	old := "backups/proj-h/wals/000000010000000000000009.gz"
	current := fmt.Sprintf("backups/proj-h/rebuilt-%d/wals/", atMinute(10).UnixNano())
	for key, body := range map[string]string{old: "w", current + "000000020000000000000002.gz": "w",
		current + "000000020000000000000005.gz": "w", "backups/proj-h/manual/b12.wal": "000000020000000000000004"} {
		if _, err := uploader.Upload(ctx, "it", key, strings.NewReader(body)); err != nil {
			t.Fatal(err)
		}
	}
	days := 1
	project.BackupRetentionDays = &days
	if _, err := adapter.PurgeExpired(ctx, project); err != nil {
		t.Fatal(err)
	}
	left, _ := uploader.List(ctx, "it", "backups/proj-h/")
	keys := fmt.Sprint(left)
	for key, kept := range map[string]bool{old: false, current + "000000020000000000000002.gz": false,
		current + "000000020000000000000005.gz": true} {
		if strings.Contains(keys, key) != kept {
			t.Errorf("%s kept=%v, want %v", key, !kept, kept)
		}
	}
}

func TestARebuiltDatabaseWithABackupIsNotBackedUpAgain(t *testing.T) {
	// No container client: a backup that was taken would fail.
	adapter, _, project := rebuiltProject(t, []int{12}, []int{10})
	if err := adapter.BackupReplaced(context.Background(), project); err != nil {
		t.Errorf("got %v", err)
	}
	never, _, untouched := rebuiltProject(t, []int{0}, nil)
	if err := never.BackupReplaced(context.Background(), untouched); err != nil {
		t.Errorf("never rebuilt: got %v", err)
	}
}

type statesDocker struct {
	provisioner.DockerClient
	states []provisioner.ContainerState
}

func (d *statesDocker) ContainerState(context.Context, string) (provisioner.ContainerState, error) {
	state := d.states[0]
	d.states = d.states[1:]
	return state, nil
}

func TestARecoveryThatKeepsStoppingIsGivenUp(t *testing.T) {
	up := func(m int) provisioner.ContainerState {
		return provisioner.ContainerState{Found: true, Running: true, StartedAt: atMinute(m)}
	}
	down := provisioner.ContainerState{Found: true, StartedAt: atMinute(1)}
	for name, states := range map[string][]provisioner.ContainerState{
		"restarted again and again": {up(1), up(1), up(2), up(3), up(4)},
		"stays down":                {up(1), down, up(1), down, down, down},
	} {
		docker := &statesDocker{states: states}
		var stops recoveryStops
		for i := range states {
			if got, want := stops.givenUp(context.Background(), docker, "c"), i == len(states)-1; got != want {
				t.Errorf("%s: after look %d gave up=%v", name, i, got)
			}
		}
	}
}

func TestARebuildThatDidNotHappenIsNotKeptOnRecord(t *testing.T) {
	f := newInPlaceFixture(t)
	ctx := context.Background()
	target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	f.dc.failOn = "remove"
	if err := f.adapter.ReplaceDatabase(ctx, f.inst, target); !errors.Is(err, ErrDatabaseNotReplaced) {
		t.Fatalf("replace = %v", err)
	}
	if noted, err := f.adapter.replacements(ctx, f.inst.ProjectID); err != nil || len(noted) != 0 {
		t.Errorf("noted %v %v", noted, err)
	}
	f.dc.failOn = ""
	if err := f.adapter.ReplaceDatabase(ctx, f.inst, target); err != nil {
		t.Fatalf("replace = %v", err)
	}
	if noted, err := f.adapter.replacements(ctx, f.inst.ProjectID); err != nil || len(noted) != 1 {
		t.Errorf("noted %v %v, want the one rebuild", noted, err)
	}
}

// No pass ships a project's WAL between the record of its rebuild and the removal of its old database, and
// no other project waits for it.
func TestNoWALShipsWhileARebuiltDatabaseIsRemoved(t *testing.T) {
	f := newInPlaceFixture(t)
	ctx := context.Background()
	target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{})
	if err != nil {
		t.Fatal(err)
	}
	other := *f.inst
	other.ProjectID = "other"
	looks := 0
	f.dc.onRemove = func() {
		looks++
		if noted, err := f.adapter.replacements(ctx, f.inst.ProjectID); err != nil || len(noted) != 1 {
			t.Errorf("removing before the rebuild is on record: %v %v", noted, err)
		}
		if err := f.adapter.ShipWAL(ctx, f.inst); !errors.Is(err, errShippingBusy) {
			t.Errorf("a sweep shipped during the removal: %v", err)
		}
		if err := f.adapter.ShipWAL(ctx, &other); errors.Is(err, errShippingBusy) {
			t.Error("another project's WAL waits for this removal")
		}
	}
	if err := f.adapter.ReplaceDatabase(ctx, f.inst, target); err != nil {
		t.Fatalf("replace = %v", err)
	}
	if looks == 0 {
		t.Fatal("nothing was removed")
	}
	if err := f.adapter.ShipWAL(ctx, f.inst); errors.Is(err, errShippingBusy) {
		t.Error("the lock was not let go")
	}
}
