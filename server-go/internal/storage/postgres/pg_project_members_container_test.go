//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// twoDatabases is a container of org with two databases and one extra user.
func twoDatabases(t *testing.T, store *Store, org string) (first, second, user string) {
	t.Helper()
	seedOrg(t, store, org)
	container := containerOnly(t, store, org, domain.ProjectActive)
	first, second = "db-"+org+"-one", "db-"+org+"-two"
	for _, id := range []string{first, second} {
		if err := v2InsertDatabase(store, container, instanceRow(id, org)); err != nil {
			t.Fatal(err)
		}
	}
	user = "member-" + org
	mustExec(t, store, `INSERT INTO users (id, username, email, password_hash) VALUES ($1, $1, $1 || '@x.test', 'x')`, user)
	return first, second, user
}

func TestProjectMembersAreSharedByTheDatabasesOfAContainer(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, second, user := twoDatabases(t, store, "org-pm")
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-pm", UserID: user, Role: domain.ProjectRoleViewer}); err != nil {
		t.Fatal(err)
	}

	for _, database := range []string{first, second} {
		members, err := store.ListProjectMembers(ctx, database)
		if err != nil || len(members) != 1 || members[0].UserID != user {
			t.Fatalf("members seen from %s: %v, %v", database, members, err)
		}
		if _, err := store.GetProjectMember(ctx, database, user); err != nil {
			t.Fatalf("get from %s: %v", database, err)
		}
	}
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: second, OrgID: "org-pm", UserID: user, Role: domain.ProjectRoleViewer}); !errors.Is(err, storage.ErrProjectMemberExists) {
		t.Fatalf("the same user cannot be added again through the other database: %v", err)
	}
	if err := store.UpdateProjectMemberRole(ctx, second, user, domain.ProjectRoleEditor); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetProjectMember(ctx, first, user); got == nil || got.Role != domain.ProjectRoleEditor {
		t.Fatalf("a role changed through one database is the container's: %+v", got)
	}
	if err := store.RemoveProjectMember(ctx, second, user); err != nil {
		t.Fatal(err)
	}
	if members, _ := store.ListProjectMembers(ctx, first); len(members) != 0 {
		t.Fatalf("removed through the other database, still listed: %v", members)
	}
}

func TestProjectMemberOfOneContainerIsNotSeenFromAnother(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, _, user := twoDatabases(t, store, "org-pa")
	otherFirst, _, _ := twoDatabases(t, store, "org-pb")
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-pa", UserID: user, Role: domain.ProjectRoleViewer}); err != nil {
		t.Fatal(err)
	}
	if members, _ := store.ListProjectMembers(ctx, otherFirst); len(members) != 0 {
		t.Fatalf("another container sees %v", members)
	}
	if _, err := store.GetProjectMember(ctx, otherFirst, user); err == nil {
		t.Fatal("another container's database must not find the member")
	}
}

func TestProjectMemberRowCarriesItsContainerId(t *testing.T) {
	store := testStore(t)
	first, _, user := twoDatabases(t, store, "org-pc")
	if err := store.AddProjectMember(context.Background(), &domain.ProjectMember{ProjectID: first, OrgID: "org-pc", UserID: user, Role: domain.ProjectRoleViewer}); err != nil {
		t.Fatal(err)
	}
	want := containerIDOf(t, store, first)
	if got := syncString(t, store, `SELECT container_id FROM project_members WHERE user_id = $1`, user); got != want || want == "" {
		t.Fatalf("member container_id = %q, want %q", got, want)
	}
}

// A row the previous binary wrote before its container id was filled still counts.
func TestProjectMemberWithoutContainerIdIsFoundByProjectId(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, _, user := twoDatabases(t, store, "org-pd")
	mustExec(t, store, `INSERT INTO project_members (project_id, org_id, user_id, role) VALUES ($1, 'org-pd', $2, 'viewer')`, first, user)
	mustExec(t, store, `UPDATE project_members SET container_id = NULL WHERE user_id = $1`, user)

	if members, _ := store.ListProjectMembers(ctx, first); len(members) != 1 {
		t.Fatalf("members = %v", members)
	}
}

func TestDeleteDatabaseKeepsAppsSitesMembers(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, second, user := twoDatabases(t, store, "org-pe")
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-pe", UserID: user, Role: domain.ProjectRoleViewer}); err != nil {
		t.Fatal(err)
	}
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc) VALUES ($1, 'a1', 'app', 'RUNNING', '{}')`, first)

	if err := store.Delete(first); err != nil {
		t.Fatal(err)
	}
	if members, _ := store.ListProjectMembers(ctx, second); len(members) != 1 {
		t.Fatalf("deleting one database must not remove the container's members: %v", members)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM apps WHERE project_id = $1`, first); got != 1 {
		t.Fatalf("the app is the container's, not the database's: %d", got)
	}
}

func TestDeleteLastDatabaseStillRemovesItsMembers(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	first, second, user := twoDatabases(t, store, "org-pf")
	if err := store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: first, OrgID: "org-pf", UserID: user, Role: domain.ProjectRoleViewer}); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(first); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(second); err != nil {
		t.Fatal(err)
	}
	if got := syncInt(t, store, `SELECT count(*) FROM project_members WHERE user_id = $1`, user); got != 0 {
		t.Fatalf("the last database goes, and the members with it, as before: %d", got)
	}
}

// A member write that cannot complete says so and changes nothing.
func TestProjectMemberWritesReportAStoreThatCannotAnswer(t *testing.T) {
	member := func(project string) *domain.ProjectMember {
		return &domain.ProjectMember{ProjectID: project, OrgID: "org-pg", UserID: "member-org-pg", Role: domain.ProjectRoleViewer}
	}
	cases := map[string]string{
		"no database table":    `DROP TABLE database_instances CASCADE`,
		"no container table":   `DROP TABLE projects CASCADE`,
		"no member table":      `DROP TABLE project_members CASCADE`,
		"cancelled connection": ``,
	}
	for name, breakIt := range cases {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			first, _, _ := twoDatabases(t, store, "org-pg")
			ctx := context.Background()
			if breakIt == "" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			} else {
				mustExec(t, store, breakIt)
			}
			if err := store.AddProjectMember(ctx, member(first)); err == nil {
				t.Fatal("the add must fail")
			}
		})
	}
}

func TestDeleteReportsMembersThatCannotBeRemoved(t *testing.T) {
	store := testStore(t)
	first, second, _ := twoDatabases(t, store, "org-ph")
	mustExec(t, store, `DROP TABLE project_members CASCADE`)
	if err := store.Delete(first); err == nil {
		t.Fatal("a delete that cannot clear the members must fail whole")
	}
	if got := syncInt(t, store, `SELECT count(*) FROM database_instances WHERE project_id IN ($1, $2)`, first, second); got != 2 {
		t.Fatalf("the failed delete changed %d rows", 2-got)
	}
}
