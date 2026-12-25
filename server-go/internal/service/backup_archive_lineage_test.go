package service

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// fakeArchive is one project's Barman archive in memory.
type fakeArchive struct {
	objects map[string]fakeArchiveObject
	listErr error
	readErr error
}

type fakeArchiveObject struct {
	body     []byte
	modified time.Time
}

func (f *fakeArchive) List(_ context.Context, _, prefix string) ([]S3Object, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []S3Object
	for key, object := range f.objects {
		if strings.HasPrefix(key, prefix) {
			out = append(out, S3Object{Key: key, SizeBytes: int64(len(object.body)), LastModified: object.modified})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Key < out[j].Key })
	return out, nil
}

func (f *fakeArchive) Download(_ context.Context, _, key string) (io.ReadCloser, error) {
	if f.readErr != nil {
		return nil, f.readErr
	}
	object, ok := f.objects[key]
	if !ok {
		return nil, fmt.Errorf("no such key %s", key)
	}
	return io.NopCloser(bytes.NewReader(object.body)), nil
}

const srcArchive = "src/cloud/"

func decDay(hour, minute int) time.Time { return time.Date(2026, 12, 17, hour, minute, 0, 0, time.UTC) }

func (f *fakeArchive) backup(prefix, id string, timeline int, endLSN string, end time.Time) {
	info := fmt.Sprintf("backup_name=b\nend_time=%s\nend_xlog=%s\nstatus=DONE\ntimeline=%d\n",
		end.Format("2006-01-02 15:04:05.000000-07:00"), endLSN, timeline)
	f.objects[prefix+"base/"+id+"/backup.info"] = fakeArchiveObject{body: []byte(info), modified: end}
}

// fork records timeline tl, forked off parents at the LSNs given, written at.
func (f *fakeArchive) fork(prefix string, tl int, at time.Time, history string) {
	var packed bytes.Buffer
	w := gzip.NewWriter(&packed)
	_, _ = w.Write([]byte(history))
	_ = w.Close()
	f.objects[fmt.Sprintf("%swals/%08X.history.gz", prefix, tl)] = fakeArchiveObject{body: packed.Bytes(), modified: at}
}

// restoredTwice is an archive whose database was restored in place twice from
// its 16:39 backup: timelines 2 and 3 both fork off timeline 1 at
// 0/79001390, so the 18:30 backup taken on timeline 1 afterwards is on a
// branch no later timeline descends from.
func restoredTwice() *fakeArchive {
	f := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	f.backup(srcArchive, "20261217T104836", 1, "0/5000120", decDay(10, 49))
	f.backup(srcArchive, "20261217T163907", 1, "0/79001390", decDay(16, 40))
	f.backup(srcArchive, "20261217T183057", 1, "0/7C000100", decDay(18, 31))
	f.fork(srcArchive, 2, decDay(18, 35), "1\t0/79001390\tbefore 2026-12-17 16:39:00+00\n")
	f.backup(srcArchive, "20261217T183642", 2, "0/7A000100", decDay(18, 37))
	f.fork(srcArchive, 3, decDay(18, 40), "1\t0/79001390\tbefore 2026-12-17 16:39:00+00\n")
	f.backup(srcArchive, "20261217T184227", 3, "0/7C001628", decDay(18, 44))
	f.fork(srcArchive, 5, decDay(21, 0), "# comment\n1\t0/79001390\tbefore 2026-12-17 16:39:00+00\n")
	f.backup(srcArchive, "20261218T020003", 5, "0/80000100", decDay(26, 1))
	return f
}

func reading(archive *fakeArchive) ArchiveReaderFactory {
	return func(context.Context, *domain.S3Credentials) (ArchiveReader, error) { return archive, nil }
}

func zonedAt(t time.Time) *domain.ZonedTime { return &domain.ZonedTime{Time: t} }

func pinnedInPlace(t *testing.T, archive *fakeArchive, req domain.RestoreRequest) (map[string]interface{}, error) {
	t.Helper()
	adapter, mock := inPlaceAdapter(t, "completed")
	adapter.SetRestoreTargetGuard(refusingGuard{})
	adapter.SetArchiveReader(reading(archive))
	withSourceBackup(mock, cnpgBackup("by-id", "src-postgres", "completed", "20261217T183642"))
	withSourceBackup(mock, cnpgBackup("old", "src-postgres", "completed", "20261217T163907"))
	withSourceBackup(mock, cnpgBackup("gone", "src-postgres", "completed", "20261201T000000"))
	return adapter.InPlaceRecoveryTarget(context.Background(), backedUpSource(), req)
}

func TestPointInTimeStartsFromABackupOnTheTimelineThatWasLiveThen(t *testing.T) {
	cases := map[string]struct {
		target             time.Time
		backupID, timeline string
	}{
		"before any restore": {decDay(17, 0), "20261217T163907", "1"},
		// Timeline 5 forked after the backup that ended after this time, so it holds the same history.
		"on timeline 1 before the fork":      {decDay(12, 0), "20261217T104836", "5"},
		"just after a restore":               {decDay(18, 36), "20261217T163907", "2"},
		"a backup of the live timeline":      {decDay(18, 39), "20261217T183642", "2"},
		"the dead branch backup is skipped":  {decDay(19, 30), "20261217T184227", "3"},
		"the newest timeline":                {decDay(27, 0), "20261218T020003", "5"},
		"newest timeline, before its backup": {decDay(22, 0), "20261217T163907", "5"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			target, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{TargetTime: zonedAt(c.target)})
			if err != nil {
				t.Fatalf("InPlaceRecoveryTarget: %v", err)
			}
			if target["backupID"] != c.backupID || target["targetTLI"] != c.timeline {
				t.Errorf("got %v, want backup %s on timeline %s", target, c.backupID, c.timeline)
			}
			if target["targetTime"] != zonedAt(c.target).RecoveryTime() {
				t.Errorf("the requested time is kept: %v", target)
			}
		})
	}
}

func TestPointInTimeOnAnArchiveWithOneTimelineIsLeftToTheOperator(t *testing.T) {
	archive := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	archive.backup(srcArchive, "20261217T104836", 1, "0/5000120", decDay(10, 49))

	target, err := pinnedInPlace(t, archive, domain.RestoreRequest{TargetTime: zonedAt(decDay(12, 0))})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	if len(target) != 1 {
		t.Errorf("got %v", target)
	}
}

func TestPointInTimeWithNoBackupOnThatHistoryIsRefused(t *testing.T) {
	_, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{TargetTime: zonedAt(decDay(9, 0))})
	if !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Fatalf("got %v", err)
	}
	if publicRestoreFailure(err) != ErrRestoreTargetNoBackup.Error() {
		t.Errorf("the user reads the refusal: %q", publicRestoreFailure(err))
	}
}

// A backup that never completed, or whose end is unreadable, proves nothing.
func TestPointInTimeSkipsAnUnfinishedBackup(t *testing.T) {
	archive := restoredTwice()
	archive.objects[srcArchive+"base/20261217T190000/backup.info"] = fakeArchiveObject{
		body: []byte("status=STARTED\ntimeline=3\nend_time=None\nend_xlog=None\n")}

	target, err := pinnedInPlace(t, archive, domain.RestoreRequest{TargetTime: zonedAt(decDay(19, 30))})
	if err != nil || target["backupID"] != "20261217T184227" {
		t.Fatalf("got %v, %v", target, err)
	}
}

// Recovery follows the newest timeline unless told otherwise, which a backup
// on a discarded branch cannot reach.
func TestRestoreByBackupIDFollowsThatBackupsTimeline(t *testing.T) {
	target, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{BackupID: "by-id"})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	if target["backupID"] != "20261217T183642" || target["targetTLI"] != "2" || target["targetImmediate"] != true {
		t.Errorf("got %v", target)
	}
}

func TestRestoreByBackupIDToATimeFollowsTheTimelineLiveThen(t *testing.T) {
	target, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{BackupID: "old", TargetTime: zonedAt(decDay(19, 30))})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	if target["backupID"] != "20261217T163907" || target["targetTLI"] != "3" {
		t.Errorf("got %v", target)
	}
}

func TestRestoreByBackupIDRefusesABackupOffThatHistory(t *testing.T) {
	_, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{BackupID: "by-id", TargetTime: zonedAt(decDay(19, 30))})
	if !errors.Is(err, ErrRestoreBackupOffHistory) || publicRestoreFailure(err) != ErrRestoreBackupOffHistory.Error() {
		t.Fatalf("got %v", err)
	}
}

func TestRestoreByBackupIDRefusesABackupTheStoreNoLongerHolds(t *testing.T) {
	_, err := pinnedInPlace(t, restoredTwice(), domain.RestoreRequest{BackupID: "gone"})
	if !errors.Is(err, ErrRestoreBackupUnusable) {
		t.Fatalf("got %v", err)
	}
}

// Guessing would recreate the failure, so an unreadable archive stops the
// restore.
func TestPointInTimeStopsWhenTheArchiveCannotBeRead(t *testing.T) {
	boom := errors.New("boom")
	garbled := restoredTwice()
	garbled.fork(srcArchive, 3, decDay(18, 40), "one\tnowhere\n")
	cases := map[string]*fakeArchive{
		"listing fails":                           {listErr: boom},
		"downloading fails":                       {objects: restoredTwice().objects, readErr: boom},
		"a history file that says nothing usable": garbled,
	}
	for name, archive := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := pinnedInPlace(t, archive, domain.RestoreRequest{TargetTime: zonedAt(decDay(19, 30))}); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestRestoreToANewProjectPinsTheLiveTimeline(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	adapter.SetRestoreTargetGuard(refusingGuard{})
	adapter.SetArchiveReader(reading(restoredTwice()))

	_, err := adapter.Restore(context.Background(), sourceInstance(),
		domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst", TargetTime: zonedAt(decDay(19, 30))})
	if err != nil {
		t.Fatalf("Restore: %v", err)
	}
	target := recoveryTargetOf(t, mock)
	if target["backupID"] != "20261217T184227" || target["targetTLI"] != "3" {
		t.Errorf("got %v", target)
	}
}

func TestRestoreRefusedForWantOfABackupCreatesNothing(t *testing.T) {
	mock := k8s.NewMockClient()
	adapter := newRestoreReadyAdapter(t, mock, &fakeRegistrar{})
	adapter.SetRestoreTargetGuard(refusingGuard{})
	adapter.SetArchiveReader(reading(restoredTwice()))

	_, err := adapter.Restore(context.Background(), sourceInstance(),
		domain.RestoreRequest{NewProjectName: "dst", TargetProjectID: "dst", TargetTime: zonedAt(decDay(9, 0))})
	if !errors.Is(err, ErrRestoreTargetNoBackup) {
		t.Fatalf("got %v", err)
	}
	if len(mock.Namespaces) != 0 || len(mock.Secrets) != 0 {
		t.Errorf("nothing may be created: ns=%v secrets=%v", mock.Namespaces, mock.Secrets)
	}
}

func TestArchivePrefixFollowsAMajorUpgradesArchive(t *testing.T) {
	cases := map[string]string{"": "src/cloud/", "pg17": "src/cloud/pg17/"}
	for archive, want := range cases {
		if got := archivePrefix("bucket", "src", archive); got != want {
			t.Errorf("archive %q: got %q, want %q", archive, got, want)
		}
	}
}

func TestUnreadableArchiveMetadataIsAnError(t *testing.T) {
	done := "status=DONE\ntimeline=%s\nend_xlog=%s\nend_time=%s\n"
	for name, info := range map[string]string{
		"timeline": fmt.Sprintf(done, "x", "0/1", "2026-12-17 10:00:00+00:00"),
		"end_xlog": fmt.Sprintf(done, "1", "1", "2026-12-17 10:00:00+00:00"),
		"end_time": fmt.Sprintf(done, "1", "0/1", "yesterday"),
	} {
		if _, _, err := parseBackupInfo([]byte(info)); err == nil {
			t.Errorf("bad %s was accepted", name)
		}
	}
	for _, history := range []string{"1", "x\t0/1", "1\tz/1", "1\t0/z"} {
		if _, err := parseTimelineHistory([]byte(history)); err == nil {
			t.Errorf("history %q was accepted", history)
		}
	}
	if _, err := readArchiveFile(strings.NewReader("not gzip"), "00000002.history.gz"); err == nil {
		t.Error("a corrupt gzip file was accepted")
	}
}

// EXC-1265: a copy taken before the first restore has no .history beside it.
// Put back without its timeline, recovery follows "latest", which by then is
// the failed attempt's branch and is not a child of the copy's history.
func TestRestoreByBackupIDPinsItsTimelineBeforeTheArchiveHasBranches(t *testing.T) {
	archive := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	archive.backup(srcArchive, "20261217T183642", 1, "0/5000120", decDay(18, 37))

	target, err := pinnedInPlace(t, archive, domain.RestoreRequest{BackupID: "by-id"})
	if err != nil {
		t.Fatalf("InPlaceRecoveryTarget: %v", err)
	}
	if target["targetTLI"] != "1" || target["backupID"] != "20261217T183642" {
		t.Errorf("got %v", target)
	}
}

// EXC-1268: a failed restore puts the database back from a copy taken when its writes were stopped, on a new
// timeline. A time after the last write has no later commit on the old timeline, so recovery along it ends
// short of the time asked; the current timeline holds the same history and has one.
func TestATimeAPutBackDatabaseHoldsIsRecoveredAlongTheCurrentTimeline(t *testing.T) {
	f := &fakeArchive{objects: map[string]fakeArchiveObject{}}
	f.backup(srcArchive, "20261217T104836", 1, "0/5000120", decDay(10, 49))
	f.backup(srcArchive, "20261217T120000", 1, "0/9000100", decDay(12, 1))
	f.fork(srcArchive, 2, decDay(12, 5), "1\t0/5000120\tbefore\n")
	f.fork(srcArchive, 3, decDay(12, 10), "1\t0/9000100\tbefore\n")
	target, err := pinnedInPlace(t, f, domain.RestoreRequest{TargetTime: zonedAt(decDay(11, 59))})
	if err != nil {
		t.Fatal(err)
	}
	if target["backupID"] != "20261217T104836" || target["targetTLI"] != "3" {
		t.Fatalf("got %v, want the backup before the time, recovered along timeline 3", target)
	}
}
