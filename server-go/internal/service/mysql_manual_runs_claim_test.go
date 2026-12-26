package service

import (
	"context"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1310: two manual backups asked for seconds apart each keep their own run.

const (
	firstRunID  = "20261011-125958"
	secondRunID = "20261011-130001"
)

var firstRunAt, secondRunAt = "2026-10-11T12:59:58Z", "2026-10-11T13:00:01Z"

func (lab *mysqlAdapterLab) dump(runID string) {
	prefix := k8s.MOCOBackupPrefix(mysqlSourceNS, domain.NewInfraNames(mysqlSourceProject))
	lab.objects.keys = append(lab.objects.keys, prefix+runID+"/dump.tar")
}

// askTwice is two requests four seconds apart and the two runs they made.
func askTwice(t *testing.T) (*mysqlAdapterLab, string, string) {
	t.Helper()
	lab := newMySQLAdapterLab(t)
	lab.cronJob()
	var ids []string
	for _, asked := range []time.Time{at(12, 59).Add(52 * time.Second), at(12, 59).Add(56 * time.Second)} {
		lab.now = asked
		ref, err := lab.adapter.TriggerManual(context.Background(), lab.source)
		if err != nil {
			t.Fatalf("TriggerManual: %v", err)
		}
		ids = append(ids, ref.ID)
	}
	lab.dump(firstRunID)
	lab.dump(secondRunID)
	return lab, ids[0], ids[1]
}

func (lab *mysqlAdapterLab) succeed(id string) {
	_ = unstructured.SetNestedField(lab.mock.CRDs[mysqlSourceNS+"/"+id].Object, map[string]interface{}{
		"succeeded": int64(1), "completionTime": "2026-10-11T13:00:30Z"}, "status")
}

func (lab *mysqlAdapterLab) pinned(id, when string) {
	_ = lab.records.Save(context.Background(), &domain.BackupRecord{ID: id, ProjectID: mysqlSourceProject,
		Timestamp: when, Type: backupTypeManual, Status: backupStatusCompleted})
}

func assertListed(t *testing.T, lab *mysqlAdapterLab, want map[string]string) {
	t.Helper()
	refs := mustList(t, lab)
	byID := refsByID(refs)
	if len(refs) != len(want) {
		t.Fatalf("listed %+v, want %v", refs, want)
	}
	for id, when := range want {
		if got := byID[id]; got.StartedAt != when || got.Type != backupTypeManual || got.Status != backupStatusCompleted {
			t.Errorf("%s: listed %+v, want the manual run of %s", id, got, when)
		}
	}
}

func assertRestores(t *testing.T, lab *mysqlAdapterLab, id, when string) {
	t.Helper()
	target, err := lab.adapter.InPlaceRecoveryTarget(context.Background(), lab.source, domain.RestoreRequest{BackupID: id})
	if err != nil || target[mysqlRestorePointKey] != when {
		t.Errorf("restore by %s: %v %v, want %s", id, target, err, when)
	}
	if status, err := lab.adapter.BackupStatusOf(context.Background(), lab.source, id); err != nil || status != backupStatusCompleted {
		t.Errorf("status of %s: %q %v", id, status, err)
	}
}

func TestMySQLTwoManualRequestsEachKeepTheirRun(t *testing.T) {
	for name, jobsGone := range map[string]bool{"jobs seen finished": false, "jobs never seen": true} {
		t.Run(name, func(t *testing.T) {
			lab, first, second := askTwice(t)
			for _, id := range []string{first, second} {
				lab.succeed(id)
				if jobsGone {
					delete(lab.mock.CRDs, mysqlSourceNS+"/"+id)
				}
			}
			// Before any list, as a restore by the second id may come first.
			assertRestores(t, lab, second, secondRunAt)
			assertRestores(t, lab, first, firstRunAt)
			assertListed(t, lab, map[string]string{first: firstRunAt, second: secondRunAt})
		})
	}
}

func TestMySQLRecordsPinnedToOneRunAreSettled(t *testing.T) {
	lab, first, second := askTwice(t)
	delete(lab.mock.CRDs, mysqlSourceNS+"/"+first)
	delete(lab.mock.CRDs, mysqlSourceNS+"/"+second)
	lab.pinned(second, firstRunAt)
	lab.pinned(first, firstRunAt)
	assertRestores(t, lab, second, secondRunAt)
	assertListed(t, lab, map[string]string{first: firstRunAt, second: secondRunAt})
	assertRestores(t, lab, first, firstRunAt)
}

// With no run of its own, the other id still restores the run both named.
func TestMySQLRecordPinnedToATakenRunStillRestores(t *testing.T) {
	lab := newMySQLAdapterLab(t)
	lab.dump(firstRunID)
	lab.pinned("job-2", firstRunAt)
	lab.pinned("job-1", firstRunAt)
	assertListed(t, lab, map[string]string{"job-1": firstRunAt})
	assertRestores(t, lab, "job-2", firstRunAt)
}

// Retention removes the first run; the second request's run keeps its id.
func TestMySQLRetentionKeepsTheSecondRequestsRun(t *testing.T) {
	lab, first, second := askTwice(t)
	delete(lab.mock.CRDs, mysqlSourceNS+"/"+first)
	delete(lab.mock.CRDs, mysqlSourceNS+"/"+second)
	days := 1
	lab.source.BackupRetentionDays = &days
	lab.now = at(13, 0).Add(24*time.Hour + time.Second)
	if _, err := lab.adapter.PurgeExpired(context.Background(), lab.source); err != nil {
		t.Fatalf("PurgeExpired: %v", err)
	}
	byID := refsByID(mustList(t, lab))
	if got := byID[second]; got.StartedAt != secondRunAt || got.Type != backupTypeManual {
		t.Errorf("the second request's run after retention: %+v (all %+v)", got, byID)
	}
}

// A copy taken before a restore keeps its own run, whatever records without one are around: it is the way back.
func TestMySQLASeenJobKeepsItsRunBeforeRecordsWithoutOne(t *testing.T) {
	for name, stray := range map[string]func(*mysqlAdapterLab){
		"a second record of an older run": func(lab *mysqlAdapterLab) {
			lab.dump("20261011-125000")
			lab.pinned("job-1", "2026-10-11T12:50:00Z")
			lab.pinned("job-2", "2026-10-11T12:50:00Z")
		},
		"an older record whose job was never seen": func(lab *mysqlAdapterLab) {
			_ = lab.records.Save(context.Background(), &domain.BackupRecord{ID: "job-1", ProjectID: mysqlSourceProject,
				Timestamp: "2026-10-11T12:50:00Z", Type: backupTypeManual, Status: backupStatusInProgress})
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newMySQLAdapterLab(t)
			lab.cronJob()
			stray(lab)
			lab.now = at(12, 59).Add(52 * time.Second)
			ref, err := lab.adapter.TriggerManual(context.Background(), lab.source)
			if err != nil {
				t.Fatalf("TriggerManual: %v", err)
			}
			lab.dump(firstRunID)
			lab.succeed(ref.ID)
			assertRestores(t, lab, ref.ID, firstRunAt)
			// The restore replaced the database: the job is gone and the new database has a backup of its own.
			delete(lab.mock.CRDs, mysqlSourceNS+"/"+ref.ID)
			lab.dump("20261011-131000")
			assertRestores(t, lab, ref.ID, firstRunAt)
		})
	}
}
