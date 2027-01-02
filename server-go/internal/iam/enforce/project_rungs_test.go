package enforce

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
)

// databaseWorld knows the id Studio asks with: a database's (or the entry of a project without one), not the project's prj- id.
type databaseWorld struct{ *world }

func (databaseWorld) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	return alias, true, nil
}

const testDatabase = "db-aaaa"

// rungs is whether a Developer's and an Admin's actions are open, as the two answers of GET .../access/ report it.
type rungs struct{ developer, admin bool }

// EXC-1562: what the server lets a Viewer of the org do who holds more on one project, and whether the two answers of
// GET .../access/ (project ends of the developer and admin rungs) speak for every action of their rung.
func TestTheAccessAnswerSpeaksForEveryActionOfItsRung(t *testing.T) {
	for managed, want := range map[string]rungs{
		"":                {},
		"DeveloperAccess": {developer: true},
		"AdminAccess":     {developer: true, admin: true},
	} {
		t.Run("with "+managed, func(t *testing.T) {
			held := viewer()
			if managed != "" {
				held = append(held, iam.Attachment{Managed: managed, Scope: iam.ProjectScope(testContainer)})
			}
			databaseSpeaks(t, held, want)
			containerSpeaks(t, held, want)
		})
	}
}

// databaseSpeaks checks the answer under a database's id, which is what Studio asks with on a project's pages.
func databaseSpeaks(t *testing.T, held []iam.Attachment, want rungs) {
	t.Helper()
	w := &world{attachments: held}
	gate := New(Options{Directory: databaseWorld{w}, Grants: w, Timeout: 200 * time.Millisecond})
	standing := gate.ForProject(context.Background(), testUser, testDatabase)
	if standing.Role() != domain.OrgRoleViewer {
		t.Errorf("role %q, want the viewer Studio reads", standing.Role())
	}
	if standing.May(authz.AppDelete) != want.developer || standing.May(authz.ProjectDelete) != want.admin {
		t.Errorf("canDelete %v canAdminister %v", standing.May(authz.AppDelete), standing.May(authz.ProjectDelete))
	}
	open := map[string]bool{domain.OrgRoleDeveloper: want.developer, domain.OrgRoleAdmin: want.admin}
	checked := map[string]int{}
	for _, action := range authz.All() {
		role, known := routepolicy.RoleFor(action)
		expected, asked := open[role]
		if !known || !asked || action == authz.DatabaseCreate { // a database is added to the project's own id
			continue
		}
		checked[role]++
		if got := standing.May(action); got != expected {
			t.Errorf("DIFFERS %s (%s): %v", action, role, got)
		}
	}
	if checked[domain.OrgRoleDeveloper] == 0 || checked[domain.OrgRoleAdmin] == 0 {
		t.Errorf("no action of a rung was checked: %v", checked)
	}
}

// containerSpeaks checks the answer under the project's own id, which is where a database is added.
func containerSpeaks(t *testing.T, held []iam.Attachment, want rungs) {
	t.Helper()
	container := gateOver(&world{attachments: held}).ForProject(context.Background(), testUser, testContainer)
	if container.May(authz.DatabaseCreate) != want.admin || container.May(authz.ProjectDelete) != want.admin {
		t.Errorf("container: add a database %v, canAdminister %v", container.May(authz.DatabaseCreate), container.May(authz.ProjectDelete))
	}
}
