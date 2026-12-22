package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// The Slow queries and Running queries scripts leave out the statements the
// platform marked (EXC-1082); the marker is the shared one, never a copy.

func marked(script string) bool {
	return strings.Contains(script, "NOT coalesce(starts_with(") && strings.Contains(script, "'"+platformsql.Marker+"'")
}

func TestSlowQueriesScriptLeavesOutPlatformStatements(t *testing.T) {
	script := queryStatsScript(statsTargetOf(&domain.DatabaseInstance{DatabaseName: "app"}), sortByTotal, 10)
	if !marked(script) {
		t.Fatalf("the statistics script does not filter the platform marker:\n%s", script)
	}
}

func TestRunningQueriesScriptLeavesOutPlatformSessions(t *testing.T) {
	script := activityScript(statsTargetOf(&domain.DatabaseInstance{DatabaseName: "app"}), 50)
	if !marked(script) {
		t.Fatalf("the activity script does not filter the platform marker:\n%s", script)
	}
}

func TestResetAndCancelScriptsAreNotFilteredByTheMarker(t *testing.T) {
	// Reset clears every project role's statistics and Cancel stops a named
	// session: the marker only hides rows from the two lists.
	target := statsTargetOf(&domain.DatabaseInstance{DatabaseName: "app"})
	for name, script := range map[string]string{
		"reset":  resetQueryStatsSQL(target.databaseOID),
		"cancel": cancelScript(target, 7, "2026-01-02T03:04:05.123456Z"),
	} {
		if strings.Contains(script, platformsql.Marker) {
			t.Errorf("%s script filters the marker", name)
		}
	}
}
