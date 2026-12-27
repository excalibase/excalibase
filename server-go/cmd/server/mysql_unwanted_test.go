package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1244: whatever else is in the way of a MySQL plan move or disk growth.

// requireUntouched asks for both changes, on a database that could take them, and wants neither.
func (l *halfwayLab) requireUntouched(move, grow func() (int, map[string]any)) {
	l.t.Helper()
	for name, ask := range map[string]func() (int, map[string]any){"move": move, "growth": grow} {
		if ask == nil {
			continue
		}
		before := l.everything() + l.settings()
		if code, got := ask(); code < http.StatusBadRequest {
			l.t.Errorf("%s answered %d %v", name, code, got)
		}
		if after := l.everything() + l.settings(); after != before {
			l.t.Errorf("%s changed something:\n%s\n%s", name, before, after)
		}
	}
}

// growStandard grows the disk of a database that is on Standard.
func (l *halfwayLab) growTo(size string) func() (int, map[string]any) {
	return func() (int, map[string]any) {
		tier := l.record().Tier
		l.record().Tier = domain.Standard
		defer func() { l.record().Tier = tier }()
		return l.grow(mcpDevPAT, matrixProjectA, size)
	}
}

func TestMySQLChangesAreRefusedInEveryStateButActive(t *testing.T) {
	for _, status := range []string{"PAUSING", "PAUSED", "RESUMING", "DELETING", "PENDING_DELETION", "PROVISIONING", "FAILED", "UPGRADING"} {
		t.Run(status, func(t *testing.T) {
			lab := newHalfwayLab(t)
			lab.record().Status = status
			lab.requireUntouched(lab.standard, lab.growTo("60Gi"))
		})
	}
}

func TestMySQLChangesRefuseEmptyHugeAndOddInput(t *testing.T) {
	lab := newHalfwayLab(t)
	for _, size := range []string{"", "0Gi", "-60Gi", "060Gi", "60.5Gi", "60G", "60gi", " 60Gi", "999999Gi", "9999999Gi",
		strings.Repeat("9", 5000) + "Gi", "６０Gi", "60Ti", strings.Repeat("a", 3<<20)} {
		lab.requireUntouched(nil, lab.growTo(size))
	}
	for _, body := range []string{"", "null", "{}", "[]", `{"tier":""}`, `{"tier":"GOLD"}`, `{"tier":"standard","acceptRestart":true}`,
		`{"tier":7}`, `{"tier":"` + strings.Repeat("a", 3<<20) + `"}`} {
		lab.requireUntouched(func() (int, map[string]any) { return lab.move(mcpDevPAT, matrixProjectA, body) }, nil)
	}
}

// fullBudget is a platform database that cannot record the size a plan adds.
type fullBudget struct{ *heldSize }

var errNoSpace = errors.New("could not extend file: No space left on device")

func (fullBudget) ReserveDatabaseSize(context.Context, string, planbudget.Reservation) (planbudget.Reservation, error) {
	return planbudget.Reservation{}, errNoSpace
}

type brokenClaimer struct{}

func (brokenClaimer) Claim(context.Context, string, service.ProjectOperation) (func(), bool, error) {
	return nil, false, errNoSpace
}

// Our own database full or read only: whatever write fails first, the change is not made, and the same
// request ends it once it takes writes again.
func TestMySQLChangesWhileOurDatabaseCannotBeWritten(t *testing.T) {
	cases := map[string]struct {
		fail, mend func(*halfwayLab)
		growthToo  bool
	}{
		"the project cannot be held": {
			fail: func(l *halfwayLab) { l.svc.SetOperationClaimer(brokenClaimer{}) },
			mend: func(l *halfwayLab) { l.svc.SetOperationClaimer(service.NewInProcessOperationClaimer()) }, growthToo: true,
		},
		"the project cannot be read": {
			fail: func(l *halfwayLab) { l.instances.Err = errNoSpace },
			mend: func(l *halfwayLab) { l.instances.Err = nil }, growthToo: true,
		},
		"the disk cannot be recorded": {
			fail: func(l *halfwayLab) { l.records.disk = func() error { return errNoSpace } },
			mend: func(l *halfwayLab) { l.records.disk = nil }, growthToo: true,
		},
		"the plan budget cannot be written": {
			fail: func(l *halfwayLab) { l.svc.SetBudgetReserver(fullBudget{l.budget}) },
			mend: func(l *halfwayLab) { l.svc.SetBudgetReserver(l.budget) },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			lab := newHalfwayLab(t)
			tc.fail(lab)
			before := lab.disk() + lab.settings() + string(lab.record().Tier) + lab.record().StorageSize
			if code, got := lab.standard(); code == http.StatusOK {
				t.Errorf("the move answered %v", got)
			}
			if tc.growthToo {
				if code, got := lab.growTo("60Gi")(); code == http.StatusOK {
					t.Errorf("the growth answered %v", got)
				}
			}
			tc.mend(lab)
			if after := lab.disk() + lab.settings() + string(lab.record().Tier) + lab.record().StorageSize; after != before {
				t.Errorf("changed:\n%s\n%s", before, after)
			}
			lab.requireMoved(lab.standard())
		})
	}
}

// A growth under way ends whatever the organization's plan becomes meanwhile.
func TestMySQLDiskGrowWhenTheOrganizationPlanChangesMeanwhile(t *testing.T) {
	lab := newHalfwayLab(t)
	lab.record().Tier = domain.Standard
	lab.kube.clusterWrite = func(write func() error) error {
		lab.orgs.AddOrg(matrixOrgA, domain.Free)
		return write()
	}
	if code, got := lab.grow(mcpDevPAT, matrixProjectA, "60Gi"); code != http.StatusOK || lab.disk() != "60Gi" || lab.record().StorageSize != "60Gi" {
		t.Fatalf("%d %v, cluster %s record %s", code, got, lab.disk(), lab.record().StorageSize)
	}
}
