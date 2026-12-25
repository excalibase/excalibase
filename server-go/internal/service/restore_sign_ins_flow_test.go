package service

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1292: a restore in place ends the app users' sign-ins before the database opens; a database put back keeps them.

// signInWorld records the steps around the end of the sign-ins.
type signInWorld struct {
	*accessFailing
	endErrs []error
	steps   []string
}

func (w *signInWorld) ReapplyAccess(ctx context.Context, inst *domain.DatabaseInstance) error {
	w.steps = append(w.steps, "access")
	return w.accessFailing.ReapplyAccess(ctx, inst)
}

func (w *signInWorld) EndAppSignIns(context.Context, *domain.DatabaseInstance) error {
	w.steps = append(w.steps, "end-sign-ins")
	if len(w.endErrs) == 0 {
		return nil
	}
	err := w.endErrs[0]
	w.endErrs = w.endErrs[1:]
	return err
}

func (w *signInWorld) AdmitCustomers(context.Context, *domain.DatabaseInstance) error {
	w.steps = append(w.steps, "admit")
	return nil
}

func signInRestore(t *testing.T, accessErrs, endErrs []error) (*signInWorld, error) {
	t.Helper()
	failing, restorer := accessWorld(t, inPlaceProject(), accessErrs...)
	w := &signInWorld{accessFailing: failing, endErrs: endErrs}
	restorer.projects = w
	return w, restorer.Restore(context.Background(), w, "proj-a", restoreAt())
}

func TestInPlaceRestoreEndsTheSignInsBeforeCustomersAreLetIn(t *testing.T) {
	w, err := signInRestore(t, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"access", "end-sign-ins", "admit"}; !slices.Equal(w.steps, want) {
		t.Errorf("steps %v, want %v", w.steps, want)
	}
}

// The copy taken with writes stopped holds the sign-ins as they were: putting it back ends none.
func TestInPlaceRestorePuttingTheDatabaseBackKeepsItsSignIns(t *testing.T) {
	w, err := signInRestore(t, []error{errors.New("down")}, nil)
	var public *InPlaceRestoreError
	if !errors.As(err, &public) || len(w.targets) != 2 {
		t.Fatalf("err %v, targets %v", err, w.targets)
	}
	if want := []string{"access", "access", "admit"}; !slices.Equal(w.steps, want) {
		t.Errorf("steps %v, want %v", w.steps, want)
	}
}

func TestInPlaceRestoreThatCannotEndTheSignInsDoesNotSucceed(t *testing.T) {
	w, err := signInRestore(t, nil, []error{errors.New("down")})
	var public *InPlaceRestoreError
	if !errors.As(err, &public) {
		t.Fatalf("err %v", err)
	}
	// The restored database was never opened: the copy from before is put back and opened.
	if want := []string{"access", "end-sign-ins", "access", "admit"}; !slices.Equal(w.steps, want) || len(w.targets) != 2 {
		t.Errorf("steps %v, targets %v, want %v", w.steps, w.targets, want)
	}
}
