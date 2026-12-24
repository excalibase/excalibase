package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// timedBackup is an operator Backup with the times the operator wrote on it.
func timedBackup(name, phase, started, stopped string) *unstructured.Unstructured {
	obj := cnpgBackup(name, "src-postgres", phase, "barman-"+name)
	status, _, _ := unstructured.NestedMap(obj.Object, "status")
	status["startedAt"], status["stoppedAt"] = started, stopped
	_ = unstructured.SetNestedMap(obj.Object, status, "status")
	return obj
}

func TestNewestCompletedBackup(t *testing.T) {
	refs := []BackupRef{
		{ID: "old", Status: "COMPLETED", StartedAt: "2026-12-20T07:00:00Z", FinishedAt: "2026-12-20T07:01:00Z"},
		{ID: "newest", Status: "COMPLETED", StartedAt: "2026-12-20T07:39:53Z", FinishedAt: "2026-12-20T07:40:30Z"},
		{ID: "running", Status: "IN_PROGRESS", StartedAt: "2026-12-20T07:44:29Z"},
		{ID: "failed", Status: "FAILED", StartedAt: "2026-12-20T07:45:00Z"},
	}
	got, ok := newestCompletedBackup(refs)
	if !ok || got.ID != "newest" {
		t.Fatalf("got %+v %v; an unfinished or failed backup is no restore point", got, ok)
	}
	if _, ok := newestCompletedBackup(refs[2:]); ok {
		t.Error("with nothing completed there is no restore point")
	}
	if _, ok := newestCompletedBackup(nil); ok {
		t.Error("no backups, no restore point")
	}
}

// A backup without a finish time (a Docker or MySQL record) is ordered by its start.
func TestNewestCompletedBackupFallsBackToTheStartTime(t *testing.T) {
	got, ok := newestCompletedBackup([]BackupRef{
		{ID: "a", Status: "COMPLETED", StartedAt: "2026-12-20T07:00:00Z"},
		{ID: "b", Status: "COMPLETED", StartedAt: "2026-12-20T08:00:00Z"},
	})
	if !ok || got.ID != "b" {
		t.Fatalf("got %+v", got)
	}
}

func TestAsksForTheLatestBackup(t *testing.T) {
	at := &domain.ZonedTime{}
	for name, tc := range map[string]struct {
		req  domain.RestoreRequest
		want bool
	}{
		"nothing chosen": {domain.RestoreRequest{Mode: domain.RestoreModeInPlace}, true},
		"a backup":       {domain.RestoreRequest{BackupID: "b"}, false},
		"a time":         {domain.RestoreRequest{TargetTime: at}, false},
		"an xid":         {domain.RestoreRequest{TargetXID: "1"}, false},
		"an lsn":         {domain.RestoreRequest{TargetLSN: "0/1"}, false},
		"a name":         {domain.RestoreRequest{TargetName: "n"}, false},
		"a copy of now":  {domain.RestoreRequest{CopyNow: true}, false},
	} {
		if got := tc.req.AsksForLatestBackup(); got != tc.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

// inPlaceWatch is the Kubernetes adapter with the two steps that change the
// cluster replaced by a record of when they ran and what they were given.
type inPlaceWatch struct {
	*K8sBackupAdapter
	mock    *k8s.MockClient
	calls   []string
	targets []map[string]interface{}
}

// What is pinned is under test here; the stop of writes has its own tests.
func (w *inPlaceWatch) StopWrites(context.Context, *domain.DatabaseInstance) error { return nil }

func (w *inPlaceWatch) ResumeWrites(context.Context, *domain.DatabaseInstance) error { return nil }

func (w *inPlaceWatch) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	w.calls = append(w.calls, "safety-backup")
	// The state just before the restore, flushed to the archive, and newer than every other backup.
	withSourceBackup(w.mock, timedBackup("safety", "completed", "2026-12-20T07:44:29Z", "2026-12-20T07:44:50Z"))
	return "safety", nil
}

func (w *inPlaceWatch) ReplaceDatabase(_ context.Context, _ *domain.DatabaseInstance, target map[string]interface{}) error {
	w.calls = append(w.calls, "replace")
	w.targets = append(w.targets, target)
	return nil
}

// restoreWatch is a project with a backup taken at 07:39, a row written
// after it, and a restore asked for at 07:44.
func restoreWatch(t *testing.T, backups ...*unstructured.Unstructured) (*BackupService, *inPlaceWatch) {
	t.Helper()
	adapter, mock := inPlaceAdapter(t, "completed")
	for _, backup := range backups {
		withSourceBackup(mock, backup)
	}
	watch := &inPlaceWatch{K8sBackupAdapter: adapter, mock: mock}
	instances, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	project := backedUpSource()
	project.DeploymentMode = domain.ModeK8s
	project.DeletionProtection = boolPtr(true)
	if err := instances.Create(project); err != nil {
		t.Fatal(err)
	}
	world := &inPlaceWorld{instances: instances}
	svc := NewBackupServiceWithAdapters(instances, map[domain.DeploymentMode]BackupAdapter{domain.ModeK8s: watch}, "")
	svc.SetInPlaceRestore(NewInPlaceRestore(InPlaceRestoreConfig{Projects: world, Instances: instances, Probe: world}))
	return svc, watch
}

func nothingChosen() domain.RestoreRequest {
	return domain.RestoreRequest{Mode: domain.RestoreModeInPlace, ConfirmReplace: true, TargetProjectID: "src"}
}

// Bug 64: with nothing chosen the restore went to the end of the archive,
// which holds the safety backup and every row written since the real backup.
func TestRestoreInPlaceWithNothingChosenGoesBackToTheNewestBackupNotTheEndOfTheArchive(t *testing.T) {
	svc, watch := restoreWatch(t,
		timedBackup("older", "completed", "2026-12-20T06:00:00Z", "2026-12-20T06:00:30Z"),
		timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"),
		timedBackup("running", "running", "2026-12-20T07:43:00Z", ""),
	)

	if err := svc.RestoreInPlace(context.Background(), "src", nothingChosen()); err != nil {
		t.Fatalf("RestoreInPlace: %v", err)
	}
	if len(watch.targets) != 1 {
		t.Fatalf("one replace expected, got %d", len(watch.targets))
	}
	target := watch.targets[0]
	if target["backupID"] != "barman-taken" || target["targetImmediate"] != true {
		t.Errorf("the project must go back to the newest completed backup as it was, got %v", target)
	}
}

func TestRestoreInPlaceDecidesTheBackupBeforeTheSafetyBackupStarts(t *testing.T) {
	svc, watch := restoreWatch(t, timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"))

	if err := svc.RestoreInPlace(context.Background(), "src", nothingChosen()); err != nil {
		t.Fatalf("RestoreInPlace: %v", err)
	}
	if target := watch.targets[0]; target["backupID"] == "barman-safety" {
		t.Fatalf("the safety backup of this restore must never be the target: %v", target)
	}
	if want := []string{"safety-backup", "replace"}; !slices.Equal(watch.calls, want) {
		t.Errorf("calls %v", watch.calls)
	}
}

func TestRestoreInPlaceWithNoCompletedBackupIsRefusedBeforeAnythingChanges(t *testing.T) {
	svc, watch := restoreWatch(t, timedBackup("running", "running", "2026-12-20T07:43:00Z", ""))

	err := svc.RestoreInPlace(context.Background(), "src", nothingChosen())
	if !errors.Is(err, ErrNoCompletedBackup) {
		t.Fatalf("got %v", err)
	}
	if len(watch.calls) != 0 {
		t.Errorf("nothing may change: %v", watch.calls)
	}
}

// Restore to a time and restore of a named backup keep what they did.
func TestRestoreInPlaceOfATimeOrABackupIsNotPinned(t *testing.T) {
	svc, watch := restoreWatch(t,
		timedBackup("older", "completed", "2026-12-20T06:00:00Z", "2026-12-20T06:00:30Z"),
		timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"),
	)
	req := nothingChosen()
	req.BackupID = "older"
	if err := svc.RestoreInPlace(context.Background(), "src", req); err != nil {
		t.Fatalf("RestoreInPlace: %v", err)
	}
	if got := watch.targets[0]["backupID"]; got != "barman-older" {
		t.Errorf("a chosen backup is restored as chosen, got %v", got)
	}
}

func TestPinLatestBackupLeavesATimeAlone(t *testing.T) {
	svc, _ := restoreWatch(t, timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"))
	inst, _ := svc.GetInstance("src")
	req := nothingChosen()
	req.TargetTime = &domain.ZonedTime{}
	pinned, err := svc.PinLatestBackup(context.Background(), inst, req)
	if err != nil || pinned.BackupID != "" {
		t.Fatalf("a time is restored to that time: %+v %v", pinned, err)
	}
}

// The restore form and the copy form say "latest backup": a copy into a new
// project goes back to that backup too, not to the end of the archive.
func TestPinLatestBackupNamesTheNewestCompletedBackupForACopyToo(t *testing.T) {
	svc, _ := restoreWatch(t,
		timedBackup("older", "completed", "2026-12-20T06:00:00Z", "2026-12-20T06:00:30Z"),
		timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"),
	)
	inst, _ := svc.GetInstance("src")
	pinned, err := svc.PinLatestBackup(context.Background(), inst, domain.RestoreRequest{NewProjectName: "copy", Copy: true})
	if err != nil || pinned.BackupID != "taken" || !pinned.Copy {
		t.Fatalf("got %+v %v", pinned, err)
	}
}

func TestLatestRestorePointNamesTheBackupStudioShows(t *testing.T) {
	svc, _ := restoreWatch(t, timedBackup("taken", "completed", "2026-12-20T07:39:53Z", "2026-12-20T07:40:20Z"))
	got, err := svc.LatestRestorePoint(context.Background(), "src")
	if err != nil || got == nil || got.ID != "taken" {
		t.Fatalf("got %+v %v", got, err)
	}
}

func (w *inPlaceWatch) DatabaseAnswers(context.Context, *domain.DatabaseInstance) bool { return true }
