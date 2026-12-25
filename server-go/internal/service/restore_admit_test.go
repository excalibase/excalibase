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
