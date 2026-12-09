//go:build integration

package main

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/enforce"
)

// enforceOnRouter puts the enforcing gate on the world's router: the same real database and the same
// people, with the policies answering every request before its handler.
func (w *sliceWorld) enforceOnRouter() {
	w.t.Helper()
	deps := w.deps()
	deps.iamEnforce = enforce.New(enforce.Options{Flags: features.NewStatic(features.IAM), Directory: w.store, Grants: w.store})
	w.router = buildRouter(config.AppConfig{DeploymentMode: "cloud", AppHostingEnabled: true}, w.store, w.store, deps)
}

func refusedStatus(code int) bool {
	return code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusNotFound
}

// The slice's real people and real routes are driven twice, over two identical worlds: once with the flag off,
// where the shadow check proves the decision of each request, and once with the gate on. Wherever the decision
// refuses, the gate on answered that refusal; wherever it allows, the answer is the one the gates give without
// the gate; and no request the live server refused is answered with the gate on.
func TestFlagOnRealDataAnswersNothingWiderThanThePolicy(t *testing.T) {
	off, on := buildSlice(t), buildSlice(t)
	on.enforceOnRouter()
	offCells := indexCells(off.drive())
	onCells := on.drive()
	var refusedByDecision, passed int
	iamOnlyAnswered := 0
	for _, cell := range onCells {
		before, found := offCells[cellKey{cell.caller, cell.route.method, cell.route.path, cell.project, cell.spell}]
		if !found {
			t.Fatalf("no flag-off twin of %s", cell)
		}
		result, decided := before.decided()
		switch {
		case decided && result.Kind == "compared" && result.Decision != 0:
			refusedByDecision++
			if cell.real != result.Decision {
				t.Errorf("the decision refuses with %d; with the gate on the answer is %d: %s", result.Decision, cell.real, cell)
			}
		default:
			passed++
			if cell.real != before.real {
				t.Errorf("flag off %d, flag on %d, and the decision does not refuse: %s", before.real, cell.real, cell)
			}
		}
		if refusedStatus(before.real) && !refusedStatus(cell.real) {
			t.Errorf("refused with the flag off (%d), answered with it on (%d): %s", before.real, cell.real, cell)
		}
		if off.callerIsIAMOnly(cell.caller) && cell.isTenantRoute() && !refusedStatus(cell.real) {
			t.Errorf("a person who holds access only through the IAM tables (no member row) was answered on a tenant route: %s", cell)
			iamOnlyAnswered++
		}
	}
	t.Logf("%d requests refused as the decision says, %d answered as without the gate", refusedByDecision, passed)
	if refusedByDecision < 500 || passed < 300 {
		t.Errorf("only %d refusals and %d passes were compared", refusedByDecision, passed)
	}
	if iamOnlyAnswered != 0 {
		t.Errorf("%d answers to people with no member row", iamOnlyAnswered)
	}
}
