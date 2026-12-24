package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1284: right after a major upgrade the database has no backup of its own major yet.

func TestASingleHostWithOnlyAnOldMajorsBackupsRefusesUpFront(t *testing.T) {
	adapter, _, project := rebuiltProject(t, []int{0, 12}, nil)
	project.PostgresVersion = "18"
	ctx := context.Background()
	for kind, req := range positions() {
		requireRefusedPosition(t, kind, adapter.CheckRestoreTarget(ctx, project, req), "no completed backup")
	}
	// A moment was refused this way already.
	requireRefusedPosition(t, "time", adapter.CheckRestoreTarget(ctx, project, timeRequest(30)), "no backup was taken before")
}

func TestAClusterJustUpgradedRefusesAMomentBeforeItsFirstNewBackup(t *testing.T) {
	ctx := context.Background()
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := instances.Create(backedUpSource()); err != nil {
		t.Fatal(err)
	}
	runs := newMemMajorUpgrades(instances)
	converted := decDay(10, 0)
	runs.runs["up"] = &domain.MajorUpgrade{ID: "up", ProjectID: "src", FromVersion: "16", ToVersion: "17", Converted: true,
		Status: domain.MajorUpgradeCompleted, WritesStoppedAt: &converted, ConvertedAt: &converted}
	archive := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	archive.backup(srcArchive, "20261217T080000", 1, "0/5000120", decDay(8, 0))
	upgraded := archivePrefix(r2Storage().Bucket, "src", "pg17")

	target := func(hour int) (map[string]interface{}, error) {
		adapter, _ := inPlaceAdapter(t, "completed")
		adapter.SetRestoreTargetGuard(refusingGuard{})
		adapter.SetArchiveReader(reading(archive))
		adapter.SetMajorUpgradeArchives(NewMajorUpgradeArchives(runs))
		return adapter.InPlaceRecoveryTarget(ctx, backedUpSource(), domain.RestoreRequest{TargetTime: zonedAt(decDay(hour, 0))})
	}
	if _, err := target(11); !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Errorf("before the first backup of the new major: %v", err)
	}
	archive.backup(upgraded, "20261217T115000", 1, "0/9000120", decDay(12, 0))
	if _, err := target(11); !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Errorf("still before it: %v", err)
	}
	got, err := target(13)
	if err != nil || got["backupID"] != nil {
		t.Errorf("after it: %v %v, want the target as asked", got, err)
	}
}
