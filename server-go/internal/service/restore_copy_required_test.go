package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1228: no safety copy, no restore, as soon as a database that answers is
// there, whoever built it.

// uncopyableSilent cannot be copied and does not answer either.
type uncopyableSilent struct{ uncopyable }

func (u *uncopyableSilent) DatabaseAnswers(context.Context, *domain.DatabaseInstance) bool {
	return false
}

func TestInPlaceRestore_ADatabaseThatAnswersIsNeverReplacedUncopied(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			standing := r.cluster
			r.cluster = &failingReplace{InPlaceCluster: standing, fails: 2, built: asAPIServer(r)}
			kept := failedFirstTime(t, r)
			told := &alerts{}
			r.restorer.alerter = told
			r.cluster = &uncopyable{InPlaceCluster: standing}

			err := r.run()

			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || !strings.Contains(outcome.Public, "could not be copied") || !strings.Contains(outcome.Public, kept) {
				t.Fatalf("answer = %v", err)
			}
			if row := r.row(t); row.Status != string(domain.StatusRestoring) || !strings.Contains(row.FailureReason, kept) {
				t.Errorf("row = %s %q", row.Status, row.FailureReason)
			}
			if len(told.uncopiable) != 1 {
				t.Errorf("staff are told it is stuck until they act: %+v", told)
			}
		})
	}
}

func TestInPlaceRestore_WritingOurNoteKeepsTheOtherNotes(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	project.RollbackLog = `[{"name":"remove-volume","ok":false},{"name":"restore-built-database","ok":true,"forFailure":"old"}]`
	w, restorer := newInPlaceWorld(t, project)

	restorer.noteBuiltDatabase(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{{id: "new", found: true}}},
		project, databaseState{gone: true}, errInjectedStop)

	var records []provisioner.CleanupResult
	if err := json.Unmarshal([]byte(stopRowOf(t, w).RollbackLog), &records); err != nil {
		t.Fatal(err)
	}
	names := []string{}
	for _, record := range records {
		names = append(names, record.Name+"/"+record.ForFailure)
	}
	if !slices.Equal(names, []string{"remove-volume/", "restore-built-database/new"}) {
		t.Errorf("records = %v", names)
	}
}

// A second try that is refused after its own copy answers with every copy the
// project page names.
func TestInPlaceRestore_ARefusedSecondTryNamesTheCopiesThePageNames(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	project.FailureReason = "this restore has not succeeded; the data from just before it is in backup older-1"
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{notReplaced(errInjectedStop)}

	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())

	var outcome *InPlaceRestoreError
	if !errors.As(err, &outcome) {
		t.Fatalf("answer = %v", err)
	}
	for _, backup := range []string{"older-1", "safety-1"} {
		if !strings.Contains(stopRowOf(t, w).FailureReason, backup) || !strings.Contains(outcome.Public, backup) {
			t.Errorf("%s: answer %q, page %q", backup, outcome.Public, stopRowOf(t, w).FailureReason)
		}
	}
}

// outOfTime is a restore whose time ends while the safety copy is taken; a
// database is only heard by a question that still has time.
type outOfTime struct {
	InPlaceCluster
	cancel context.CancelFunc
}

func (o *outOfTime) TakeSafetyBackup(context.Context, *domain.DatabaseInstance) (string, error) {
	o.cancel()
	return "", context.Canceled
}

func (o *outOfTime) DatabaseAnswers(ctx context.Context, _ *domain.DatabaseInstance) bool {
	return ctx.Err() == nil
}

func (o *outOfTime) DatabaseIdentity(ctx context.Context, inst *domain.DatabaseInstance) (string, bool, error) {
	return o.InPlaceCluster.(DatabaseIdentifier).DatabaseIdentity(ctx, inst)
}

func TestInPlaceRestore_ARestoreOutOfTimeDoesNotTakeADatabaseForSilent(t *testing.T) {
	for kind, build := range cutKinds() {
		t.Run(kind, func(t *testing.T) {
			r := build(t)
			standing := r.cluster
			r.cluster = &failingReplace{InPlaceCluster: standing, fails: 2, built: asAPIServer(r)}
			kept := failedFirstTime(t, r)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			err := r.restorer.Restore(ctx, &outOfTime{InPlaceCluster: standing, cancel: cancel}, r.request.TargetProjectID, r.request)

			var outcome *InPlaceRestoreError
			if !errors.As(err, &outcome) || !strings.HasPrefix(outcome.Public, RestoreUncopied) {
				t.Fatalf("answer = %v, want the database kept (the way back is %s)", err, kept)
			}
		})
	}
}

// With no database left there is nothing to copy: the copy an earlier try
// named stays named while the database is rebuilt, which is what the recovery
// pass keeps after a restart, and after that fails too.
func TestInPlaceRestore_WithTheDatabaseGoneTheNamedCopyStaysNamed(t *testing.T) {
	project := inPlaceProject()
	project.Status, project.CurrentStep = string(domain.StatusRestoring), domain.RestoreStepRestoreStopped
	named := "this restore has not succeeded; the data from just before it is in backup older-1"
	project.FailureReason = named
	w, restorer := newInPlaceWorld(t, project)
	w.replaceErrs = []error{errInjectedStop}
	during := ""
	w.onStopReplication = func() { during = stopRowOf(t, w).FailureReason }

	err := restorer.Restore(context.Background(), &identified{inPlaceWorld: w, reads: []identityRead{{}}}, "proj-a", restoreAt())

	row := stopRowOf(t, w)
	if err == nil || !strings.Contains(err.Error(), "older-1") {
		t.Errorf("answer = %v", err)
	}
	if during != named || row.FailureReason != named || row.CurrentStep != domain.RestoreStepRestoreStopped {
		t.Errorf("while replacing %q; after: %s %q", during, row.CurrentStep, row.FailureReason)
	}
}
