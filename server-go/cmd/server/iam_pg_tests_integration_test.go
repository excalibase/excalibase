//go:build integration

package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/iam/decision"
)

// TestRealRouterAndDecisionAgreeOnRealData makes orgs, members, projects, tokens and access keys through
// the handlers and the store of a real platform database, then asks the real router and the decision
// (which reads that same database) the same representative requests. One container serves every part.
func TestRealRouterAndDecisionAgreeOnRealData(t *testing.T) {
	w := buildSlice(t)
	cells := w.drive()
	index := indexCells(cells)
	t.Run("every caller whose access the live server reads", func(t *testing.T) { w.judgeOwnAccess(t, cells) })
	t.Run("the scenario did what it says", func(t *testing.T) { w.checkScenario(t, index) })
	t.Run("a spelling of the project id names the same decision", func(t *testing.T) { checkSpellings(t, cells) })
	t.Run("only the IAM tables record the access of some callers", func(t *testing.T) { w.checkIAMOnly(t, index, cells) })
	t.Run("the owner is served what the table says", func(t *testing.T) { w.checkServedSpellings(t, index) })
}

type cellKey struct{ caller, method, template, project, spell string }

func indexCells(cells []sliceCell) map[cellKey]sliceCell {
	index := make(map[cellKey]sliceCell, len(cells))
	for _, cell := range cells {
		index[cellKey{cell.caller, cell.route.method, cell.route.path, cell.project, cell.spell}] = cell
	}
	return index
}

func (w *sliceWorld) judgeOwnAccess(t *testing.T, cells []sliceCell) {
	var own []sliceCell
	for _, cell := range cells {
		if !w.callerIsIAMOnly(cell.caller) {
			own = append(own, cell)
		}
	}
	report := judgeSlice(own)
	t.Logf("%d agreed, %d skipped for a server error, explained %v, real statuses %v", report.agreed, report.skipped, report.explained, report.statuses)
	for _, fault := range report.faults {
		t.Error(fault)
	}
	admitted := liveAdmittedToProject(own)
	for _, outsider := range []string{"stranger alpha", "stranger beta", "otherowner alpha", "otherowner beta", w.out.name + " alpha", w.out.name + " beta"} {
		if admitted[outsider] {
			t.Errorf("%s counts as let into the project; a twin could hide a wider allow", outsider)
		}
	}
	pinned := map[string]int{classSpelling: 140, classSpellingAllowed: 122, classRoleFirst: 3}
	if report.skipped != 34 || !reflect.DeepEqual(report.explained, pinned) {
		t.Errorf("the exemptions drifted: %d skipped for a server error (want 34), explained %v (want %v)", report.skipped, report.explained, pinned)
	}
	if report.agreed < 900 {
		t.Errorf("only %d requests were compared", report.agreed)
	}
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound} {
		if report.statuses[status] == 0 {
			t.Errorf("no request was answered %d: the callers do not cover the gates", status)
		}
	}
}

func (w *sliceWorld) cellOf(t *testing.T, index map[cellKey]sliceCell, caller, method, template, project, spell string) sliceCell {
	t.Helper()
	cell, found := index[cellKey{caller, method, template, project, spell}]
	if !found {
		t.Fatalf("no cell %s %s %s %s/%s", caller, method, template, project, spell)
	}
	return cell
}

// checkScenario holds each way of becoming a caller to the live answer it should have.
func (w *sliceWorld) checkScenario(t *testing.T, index map[cellKey]sliceCell) {
	want := []struct {
		caller, method, template, project, spell string
		real                                     int
	}{
		{"viewer", "GET", "/api/orgs/{o}/members/", "alpha", "key", http.StatusOK},
		{"demoted", "GET", "/api/orgs/{o}/members/", "alpha", "key", http.StatusOK},
		{"demoted", "POST", "/api/orgs/{o}/members/", "alpha", "key", http.StatusForbidden},
		{"admin", "POST", "/api/orgs/{o}/members/", "alpha", "key", http.StatusBadRequest},
		{"removed", "GET", "/api/orgs/{o}/members/", "alpha", "key", http.StatusNotFound},
		{"removed", "GET", "/api/provision/{p}/", "alpha", "key", http.StatusNotFound},
		{"adminReadOnlyToken", "POST", "/api/orgs/{o}/members/", "alpha", "key", http.StatusForbidden},
		{"adminBoundToBeta", "GET", "/api/provision/{p}/", "alpha", "key", http.StatusNotFound},
		{"adminBoundToAlpha", "GET", "/api/provision/{p}/cluster", "beta", "key", http.StatusNotFound},
		{"adminAccessKey", "GET", "/api/orgs/{o}/members/", "alpha", "key", http.StatusOK},
		{"devReadOnlyAccessKey", "GET", "/api/orgs/{o}/members/", "alpha", "key", http.StatusOK},
		{"otherowner", "GET", "/api/provision/{p}/", "alpha", "key", http.StatusNotFound},
		{"anonymous", "GET", "/api/provision/{p}/", "alpha", "key", http.StatusUnauthorized},
	}
	for _, expectation := range want {
		cell := w.cellOf(t, index, expectation.caller, expectation.method, expectation.template, expectation.project, expectation.spell)
		if cell.real != expectation.real {
			t.Errorf("%s %s as %s: %d, the scenario meant %d: %s", cell.route.method, cell.path, cell.caller, cell.real, expectation.real, cell.body)
		}
	}
}

// checkSpellings: a database's key and its db- id are one database, so a caller gets one decision on both.
func checkSpellings(t *testing.T, cells []sliceCell) {
	byKey := map[cellKey]sliceCell{}
	for _, cell := range cells {
		if cell.spell == "key" {
			byKey[cellKey{cell.caller, cell.route.method, cell.route.path, cell.project, "alias"}] = cell
		}
	}
	compared := 0
	for _, cell := range cells {
		keyed, found := byKey[cellKey{cell.caller, cell.route.method, cell.route.path, cell.project, cell.spell}]
		if cell.spell != "alias" || !found {
			continue
		}
		compared++
		a, aok := cell.decided()
		b, bok := keyed.decided()
		if aok && bok && (a.Decision != b.Decision || a.Reason != b.Reason) {
			t.Errorf("one database, two decisions:\n  %s\n  %s", keyed, cell)
		}
	}
	if compared < 300 {
		t.Errorf("only %d key and alias pairs were compared", compared)
	}
}

// checkServedSpellings holds servedSpellings to the owner, whom no gate refuses: a spelling the table
// says a route takes is not answered "not found" or "wrong kind of id"; one it says is not taken is.
func (w *sliceWorld) checkServedSpellings(t *testing.T, index map[cellKey]sliceCell) {
	for template, served := range servedSpellings {
		route := sliceRoute{path: template}
		for _, spell := range []string{"key", "alias", "container"} {
			cell := w.cellOf(t, index, "owner", methodOfTemplate(template), template, "alpha", spell)
			notServed := cell.real == http.StatusNotFound || cell.real == http.StatusConflict || strings.Contains(cell.body, "not found")
			if served := containsString(served, spell); !notServed != served {
				t.Errorf("%s as %s: the table says served=%v, the owner got %d %s", route.path, spell, !notServed, cell.real, cell.body)
			}
		}
	}
}

func methodOfTemplate(template string) string {
	for _, route := range sliceRoutes {
		if route.path == template {
			return route.method
		}
	}
	return http.MethodGet
}

// checkNoMemberRow: what makes the live answer for these two a refusal is that attaching what is not a
// plain role removes their member row (writeAccess), so the live server, which reads only that row, sees
// strangers. Without it the live check below would be wrong for the Admin who holds a deny.
func (w *sliceWorld) checkNoMemberRow(t *testing.T) {
	for _, person := range []*pgPerson{w.denied, w.scoped} {
		if _, err := w.store.GetOrgMember(context.Background(), w.orgA, person.id); !errors.Is(err, sql.ErrNoRows) {
			t.Errorf("%s still has a member row, so the live server reads a role the IAM tables do not give: %v", person.name, err)
		}
	}
}

func (w *sliceWorld) checkIAMOnly(t *testing.T, index map[cellKey]sliceCell, cells []sliceCell) {
	w.checkNoMemberRow(t)
	for _, cell := range cells {
		if !w.callerIsIAMOnly(cell.caller) || !cell.isTenantRoute() {
			continue
		}
		if cell.real != http.StatusNotFound && cell.real != http.StatusForbidden {
			t.Errorf("LIVE ANSWERS MORE THAN A MEMBER-LESS PERSON SHOULD HAVE: %s", cell)
		}
		w.checkIAMOnlyDecision(t, index, cell)
	}
}

// checkIAMOnlyDecision: the decision reads what only the IAM tables hold, so it must answer as the
// person's grants say: a deny beside an Admin role is the Admin's answer minus the denied action, and a
// grant on one project is a Developer's answer there and an outsider's anywhere else.
func (w *sliceWorld) checkIAMOnlyDecision(t *testing.T, index map[cellKey]sliceCell, cell sliceCell) {
	got, ok := cell.decided()
	if !ok {
		t.Errorf("not decided: %s", cell)
		return
	}
	switch cell.caller {
	case "denied":
		if strings.HasSuffix(cell.route.path, "/credentials") && cell.spell != "container" && cell.project != "gamma" {
			if got.Decision != http.StatusForbidden || got.Reason != string(decision.ReasonExplicitDeny) {
				t.Errorf("the deny does not hold: %s", cell)
			}
			return
		}
		w.sameDecision(t, index, cell, "admin", cell.project, cell.spell)
	case "scoped":
		w.checkScoped(t, index, cell, got.Decision)
	}
}

func (w *sliceWorld) checkScoped(t *testing.T, index map[cellKey]sliceCell, cell sliceCell, status int) {
	if cell.namesOrg() {
		if cell.route.method != http.MethodGet && status == 0 {
			t.Errorf("a grant on one project allowed an org write: %s", cell)
		}
		return
	}
	twin := "stranger"
	if cell.project == "alpha" {
		twin = "dev"
	}
	w.sameDecision(t, index, cell, twin, cell.project, cell.spell)
}

func (w *sliceWorld) sameDecision(t *testing.T, index map[cellKey]sliceCell, cell sliceCell, twin, project, spell string) {
	other := w.cellOf(t, index, twin, cell.route.method, cell.route.path, project, spell)
	a, aok := cell.decided()
	b, bok := other.decided()
	if aok && bok && (a.Decision != b.Decision || a.Reason != b.Reason) {
		t.Errorf("%s should be decided like %s:\n  %s\n  %s", cell.caller, twin, cell, other)
	}
}
