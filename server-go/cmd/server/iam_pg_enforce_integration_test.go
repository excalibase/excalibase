//go:build integration

package main

import (
	"github.com/excalibase/provisioning-poc/internal/iam/shadow"
	"net/http"
	"strings"
	"testing"
)

// With FEATURE_IAMENFORCE on, the real router over a real platform database shows nothing wider than the policies:
// where the decision refuses, the live answer is that refusal, and the people who hold only what the IAM tables
// record (a deny beside an Admin role, a grant on one project) are answered as the policies say and not as any
// member row would.
func TestEnforcedRouterShowsNothingWiderThanThePolicies(t *testing.T) {
	w := buildSlice(t)
	w.enforce.on.Store(true)
	cells := w.drive()
	index := indexCells(cells)
	t.Run("a refusing decision is the live answer", func(t *testing.T) { checkRefusalsAreLive(t, cells) })
	t.Run("a deny beside an Admin role is the Admin's answer minus the denied action", func(t *testing.T) { w.checkDeniedLive(t, index, cells) })
	t.Run("a grant on one project is a Developer's there and a stranger's elsewhere", func(t *testing.T) { w.checkScopedLive(t, index, cells) })
	t.Run("a removed member stays a stranger", func(t *testing.T) { w.checkRemovedLive(t, index, cells) })
}

func checkRefusalsAreLive(t *testing.T, cells []sliceCell) {
	refused := 0
	for _, cell := range cells {
		result, ok := cell.decided()
		if !ok || result.Decision == 0 || result.Kind != shadow.KindCompared {
			continue
		}
		refused++
		if liveAllowed(cell) {
			t.Errorf("THE LIVE ROUTE ANSWERS WHAT THE POLICIES REFUSE: %s", cell)
		}
	}
	if refused < 20 {
		t.Errorf("only %d refusing decisions were seen", refused)
	}
}

func (w *sliceWorld) checkDeniedLive(t *testing.T, index map[cellKey]sliceCell, cells []sliceCell) {
	for _, cell := range cells {
		if cell.caller != "denied" || !cell.isTenantRoute() {
			continue
		}
		if strings.HasSuffix(cell.route.path, "/credentials") && cell.spell != "container" && cell.project != "gamma" {
			if cell.real != http.StatusForbidden {
				t.Errorf("the deny does not hold live: %s", cell)
			}
			continue
		}
		twin := w.cellOf(t, index, "admin", cell.route.method, cell.route.path, cell.project, cell.spell)
		if cell.real != twin.real {
			t.Errorf("denied should be answered as admin:\n  %s\n  %s", cell, twin)
		}
	}
}

func (w *sliceWorld) checkScopedLive(t *testing.T, index map[cellKey]sliceCell, cells []sliceCell) {
	compared := 0
	for _, cell := range cells {
		if cell.caller != "scoped" || !cell.isTenantRoute() {
			continue
		}
		if cell.namesOrg() {
			if cell.route.method != http.MethodGet && liveAllowed(cell) {
				t.Errorf("a grant on one project answered an org write: %s", cell)
			}
			continue
		}
		twin := "stranger"
		if cell.project == "alpha" {
			twin = "dev"
		}
		compared++
		other := w.cellOf(t, index, twin, cell.route.method, cell.route.path, cell.project, cell.spell)
		if cell.real != other.real {
			t.Errorf("scoped should be answered as %s:\n  %s\n  %s", twin, cell, other)
		}
	}
	if compared < 50 {
		t.Errorf("only %d cells compared", compared)
	}
}

func (w *sliceWorld) checkRemovedLive(t *testing.T, index map[cellKey]sliceCell, cells []sliceCell) {
	for _, cell := range cells {
		if cell.caller != "removed" || !cell.isTenantRoute() {
			continue
		}
		other := w.cellOf(t, index, "stranger", cell.route.method, cell.route.path, cell.project, cell.spell)
		if cell.real != other.real {
			t.Errorf("removed should be answered as a stranger:\n  %s\n  %s", cell, other)
		}
	}
}
