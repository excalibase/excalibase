package decision

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// The name a handler's own check is made against is the name the route table's row resolves to: for every row that
// names a project, whichever id spells it.
func TestScopedNameIsWhatEveryProjectRowResolvesTo(t *testing.T) {
	spellings := map[string]Resource{
		"container": {Kind: KindProject, OrgID: "org-1", ProjectID: "prj-aaaaaaaaaaaa", PathID: "prj-aaaaaaaaaaaa", Name: "project/prj-aaaaaaaaaaaa"},
		"database": {Kind: KindProject, OrgID: "org-1", ProjectID: "prj-aaaaaaaaaaaa", PathID: "proj-a", DatabaseKey: "proj-a",
			Name: "project/prj-aaaaaaaaaaaa"},
	}
	checked := 0
	for _, row := range routepolicy.Table() {
		if row.Action == "" || !strings.Contains(row.Pattern, "{projectId}") {
			continue
		}
		for spelling, project := range spellings {
			want, pinned := scopedToRow(project, row)
			got, ok := ScopedName(project, row.Action)
			if ok != pinned || (ok && got != want.Name) {
				t.Errorf("%s %s (%s id): the row resolves to %q (pinned %v), ScopedName to %q (ok %v)", row.Pattern, row.Action, spelling, want.Name, pinned, got, ok)
			}
			checked++
		}
	}
	if checked < 500 {
		t.Fatalf("only %d cases checked", checked)
	}
}

func TestScopedNameRefusesWhatNoIdPins(t *testing.T) {
	container := Resource{Kind: KindProject, ProjectID: "prj-aaaaaaaaaaaa", Name: "project/prj-aaaaaaaaaaaa"}
	if name, ok := ScopedName(container, "schema:RunSQL"); ok || name != "" {
		t.Errorf("a container id named a database action: %q %v", name, ok)
	}
	database := container
	database.DatabaseKey = "bad key/with slash"
	if name, ok := ScopedName(database, "schema:RunSQL"); ok || name != "" {
		t.Errorf("a database key outside the grammar named a resource: %q %v", name, ok)
	}
}
