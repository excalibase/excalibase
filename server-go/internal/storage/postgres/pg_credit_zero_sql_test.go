package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The credit queries carry the org join as plain text; it must stay the one planbudget defines.
func TestCreditQueriesSpellOutThePlanbudgetOrgJoin(t *testing.T) {
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	for name, want := range map[string]struct {
		query string
		times int
	}{"inTransition": {inTransitionSQL, 2}, "runningApps": {runningAppsSQL, 1}, "recordStopped": {recordStoppedSQL, 1}} {
		query := flat(want.query)
		if strings.Count(query, flat(planbudget.OrgAppsFrom)) != want.times || strings.Count(query, planbudget.AppOrgID) != want.times {
			t.Errorf("%s must spell out planbudget.OrgAppsFrom and AppOrgID exactly %d time(s)", name, want.times)
		}
	}
}

// The running-apps query names a preview's app as the plan report does; it spells the text out, so this holds it equal.
func TestRunningAppsQuerySpellsOutThePlanbudgetDisplayName(t *testing.T) {
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	query := flat(runningAppsSQL)
	for name, want := range map[string]string{"name": planbudget.AppDisplayName, "joins": planbudget.AppDisplayJoins} {
		if !strings.Contains(query, flat(want)) {
			t.Errorf("runningAppsSQL must spell out planbudget's display %s", name)
		}
	}
}
