package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The credit queries carry the org join as plain text; it must stay the one planbudget defines.
func TestCreditQueriesSpellOutThePlanbudgetOrgJoin(t *testing.T) {
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	for name, query := range map[string]string{"inTransition": inTransitionSQL, "runningApps": runningAppsSQL} {
		if !strings.Contains(flat(query), flat(planbudget.OrgAppsFrom)) || !strings.Contains(flat(query), planbudget.AppOrgID) {
			t.Errorf("%s no longer spells out planbudget.OrgAppsFrom and AppOrgID", name)
		}
	}
}
