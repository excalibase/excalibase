package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/planbudget"
)

// The window is written under the org the plan budget counts the app against.
func TestOpenSurgeSQL_FindsTheOrgTheWayThePlanBudgetDoes(t *testing.T) {
	flat := func(text string) string { return strings.Join(strings.Fields(text), " ") }
	if !strings.Contains(flat(openSurgeSQL), flat(planbudget.OrgAppsFrom)) || !strings.Contains(flat(openSurgeSQL), planbudget.AppOrgID) {
		t.Fatalf("the surge window finds its org another way than the plan budget:\n%s", openSurgeSQL)
	}
}
