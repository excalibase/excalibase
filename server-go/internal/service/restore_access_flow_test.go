package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// accessFailing fails ReapplyAccess once per error in errs.
type accessFailing struct {
	*inPlaceWorld
	errs  []error
	tries int
}

func (w *accessFailing) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	w.tries++
	if len(w.errs) == 0 {
		return w.inPlaceWorld.ReapplyAccess(ctx, inst)
	}
	err := w.errs[0]
	w.errs = w.errs[1:]
	return err
}

func accessWorld(t *testing.T, project *domain.DatabaseInstance, errs ...error) (*accessFailing, *InPlaceRestore) {
	t.Helper()
	world, restorer := newInPlaceWorld(t, project)
	failing := &accessFailing{inPlaceWorld: world, errs: errs}
	restorer.projects = failing
	return failing, restorer
}

func accessRow(t *testing.T, w *accessFailing) *domain.DatabaseInstance {
	t.Helper()
	row, err := w.instances.FindByProjectID("proj-a")
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestInPlaceRestore_AccessNotAppliedPutsTheDatabaseBackAndAppliesItAgain(t *testing.T) {
	w, restorer := accessWorld(t, inPlaceProject(), errors.New("down"))
	err := restorer.Restore(context.Background(), w, "proj-a", restoreAt())
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || w.tries != 2 || len(w.targets) != 2 {
		t.Fatalf("err %v, tries %d, targets %v", err, w.tries, w.targets)
	}
	if row := accessRow(t, w); row.Status != string(domain.StatusActive) {
		t.Errorf("status %s", row.Status)
	}
}

func TestInPlaceRestore_AccessNeverAppliedStaysClosedUntilARestoreAppliesIt(t *testing.T) {
	down := errors.New("down")
	w, restorer := accessWorld(t, inPlaceProject(), down, down)
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err == nil {
		t.Fatal("want an error")
	}
	row := accessRow(t, w)
	if row.Status != string(domain.StatusRestoring) || row.CurrentStep != domain.RestoreStepRestoreStopped || hasEntry(w.calls, "announce") {
		t.Fatalf("opened: %+v %v", row, w.calls)
	}
	// The recovery pass does not open it either.
	pass := NewProvisioningService(w.instances, nil, nil)
	pass.SetRestoreWriteResumer(func(context.Context, *domain.DatabaseInstance) error { return nil })
	pass.RecoverInterruptedInPlaceRestores(context.Background())
	if row = accessRow(t, w); row.Status != string(domain.StatusRestoring) {
		t.Fatalf("the recovery pass opened it: %+v", row)
	}
	if err := restorer.Restore(context.Background(), w, "proj-a", restoreAt()); err != nil {
		t.Fatalf("again: %v", err)
	}
	if got := accessRow(t, w); got.Status != string(domain.StatusActive) || got.FailureReason != "" {
		t.Errorf("after the retry: %+v", got)
	}
}
