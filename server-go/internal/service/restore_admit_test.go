package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1293: a rebuilt database is shut to customers until its logins match the records.

// shutUntilAdmitted is a cluster whose rebuilt database has to be opened.
type shutUntilAdmitted struct {
	*inPlaceWorld
	admitErr error
}

func (s *shutUntilAdmitted) AdmitCustomers(context.Context, *domain.DatabaseInstance) error {
	s.record("admit")
	err := s.admitErr
	s.admitErr = nil
	return err
}

func stepsAfterReplace(calls []string) string {
	kept := []string{}
	for _, call := range calls {
		if slices.Contains([]string{"replace", "reapply-credentials", "admit", "probe"}, call) {
			kept = append(kept, call)
		}
	}
	return strings.Join(kept, " ")
}

func TestARebuiltDatabaseOpensToCustomersOnlyAfterItsLoginsMatch(t *testing.T) {
	failed := errors.New("failed")
	cases := []struct {
		name  string
		setup func(*inPlaceWorld, *shutUntilAdmitted)
		want  string
	}{
		{"restored", func(*inPlaceWorld, *shutUntilAdmitted) {}, "replace reapply-credentials admit probe"},
		{"logins not matched: that database is never opened", func(w *inPlaceWorld, _ *shutUntilAdmitted) {
			w.failOnce = map[string]error{"reapply-credentials": failed}
		}, "replace reapply-credentials replace reapply-credentials admit probe"},
		{"not opened: rolled back", func(_ *inPlaceWorld, s *shutUntilAdmitted) { s.admitErr = failed },
			"replace reapply-credentials admit replace reapply-credentials admit probe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			world, restorer := newInPlaceWorld(t, inPlaceProject())
			cluster := &shutUntilAdmitted{inPlaceWorld: world}
			tc.setup(world, cluster)

			err := restorer.Restore(context.Background(), cluster, "proj-a", restoreAt())

			if (err == nil) != (tc.name == "restored") {
				t.Errorf("Restore: %v", err)
			}
			if got := stepsAfterReplace(world.calls); got != tc.want {
				t.Errorf("steps %q, want %q", got, tc.want)
			}
		})
	}
}

// rebuiltShut is a cluster whose rebuilt database stays shut until it is admitted, as MySQL's does.
type rebuiltShut struct {
	shutUntilAdmitted
	shut    bool
	shutErr error
}

func (s *rebuiltShut) ReplaceDatabase(ctx context.Context, inst *domain.DatabaseInstance, target map[string]interface{}) error {
	s.shut = true
	return s.inPlaceWorld.ReplaceDatabase(ctx, inst, target)
}

func (s *rebuiltShut) AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error {
	err := s.shutUntilAdmitted.AdmitCustomers(ctx, inst)
	if err == nil {
		s.shut = false
	}
	return err
}

func (s *rebuiltShut) NeverOpened(context.Context, *domain.DatabaseInstance) (bool, error) {
	return s.shut, s.shutErr
}

func newRebuiltShut(world *inPlaceWorld) *rebuiltShut {
	return &rebuiltShut{shutUntilAdmitted: shutUntilAdmitted{inPlaceWorld: world}}
}

func timesIn(calls []string, want string) int {
	n := 0
	for _, call := range calls {
		if call == want {
			n++
		}
	}
	return n
}

// The way back: a database never opened holds nothing to copy, so the safety copy is put back over it.
func TestAFailureBeforeAdmissionPutsTheSafetyCopyBack(t *testing.T) {
	cases := map[string]func(*inPlaceWorld, *rebuiltShut){
		"the replace": func(w *inPlaceWorld, _ *rebuiltShut) { w.replaceErrs = []error{errors.New("failed")} },
		"the logins": func(w *inPlaceWorld, _ *rebuiltShut) {
			w.failOnce = map[string]error{"reapply-credentials": errors.New("failed")}
		},
		"the admission": func(_ *inPlaceWorld, s *rebuiltShut) { s.admitErr = errors.New("failed") },
	}
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			world, restorer := newInPlaceWorld(t, inPlaceProject())
			cluster := newRebuiltShut(world)
			fail(world, cluster)

			err := restorer.Restore(context.Background(), cluster, "proj-a", restoreAt())

			if err == nil || len(world.targets) != 2 || world.targets[1]["backupID"] != "safety-1" {
				t.Fatalf("err %v, replaced with %v", err, world.targets)
			}
			if timesIn(world.calls, "stop-writes") != 1 || timesIn(world.calls, "safety-backup") != 1 {
				t.Errorf("the database that never opened was closed or copied: %v", world.calls)
			}
			row, _ := world.instances.FindByProjectID("proj-a")
			if row.Status != string(domain.StatusActive) {
				t.Errorf("project %s: %s", row.Status, row.FailureReason)
			}
		})
	}
}

// The next restore after a run that died: the shut database is replaced, not copied, so it cannot refuse forever.
func TestAShutDatabaseIsReplacedByTheNextRestoreWithoutACopy(t *testing.T) {
	project := inPlaceProject()
	project.Status = string(domain.StatusRestoring)
	project.CurrentStep = domain.RestoreStepRestoreStopped
	project.FailureReason = InPlaceInterruptedReason
	world, restorer := newInPlaceWorld(t, project)
	cluster := newRebuiltShut(world)
	cluster.shut = true
	// A shut database cannot be copied.
	world.backupErr, world.stopErr = errors.New("not ready"), errors.New("not ready")

	if err := restorer.Restore(context.Background(), cluster, "proj-a", restoreAt()); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if hasEntry(world.calls, "safety-backup") || hasEntry(world.calls, "stop-writes") {
		t.Errorf("a shut database was closed or copied: %v", world.calls)
	}
	row, _ := world.instances.FindByProjectID("proj-a")
	if row.Status != string(domain.StatusActive) || row.FailureReason != "" {
		t.Errorf("after the restore: %s %q", row.Status, row.FailureReason)
	}
}

// Without an answer the database may be open: nothing is replaced (EXC-1228).
func TestAShutStateThatCannotBeReadReplacesNothing(t *testing.T) {
	world, restorer := newInPlaceWorld(t, inPlaceProject())
	cluster := newRebuiltShut(world)
	cluster.shutErr = errors.New("unreadable")

	if err := restorer.Restore(context.Background(), cluster, "proj-a", restoreAt()); err == nil {
		t.Fatal("want an error")
	}
	if len(world.targets) != 0 {
		t.Errorf("replaced %v", world.targets)
	}
}
