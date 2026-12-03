//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/netmeter"
)

// containerApp seeds a running app in a container of the org that holds no database; the
// app's project id is the container's, as an app of a container-only project has it.
func containerApp(t *testing.T, store *Store, org, appID string) string {
	t.Helper()
	container := containerOnly(t, store, org, domain.ProjectActive)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id)
		VALUES ($1, $2, $2, $3, '{"replicas":1}'::jsonb, $1)`, container, appID, apphost.StatusRunning)
	return container
}

// goneDatabaseApp seeds an app whose project id names a database that is gone: only its container remains.
func goneDatabaseApp(t *testing.T, store *Store, org, appID string) string {
	t.Helper()
	container := containerOnly(t, store, org, domain.ProjectActive)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id)
		VALUES ('db-gone', $1, $1, $2, '{"replicas":1}'::jsonb, $3)`, appID, apphost.StatusRunning, container)
	return container
}

func TestAnAppWhoseDatabaseIsGoneIsReadThroughItsContainer(t *testing.T) {
	store, _ := consoleFixture(t)
	goneDatabaseApp(t, store, "o-cust", "a-gone")
	ctx := context.Background()
	apps, _, err := store.ReviewDirectory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var listed bool
	for _, app := range apps {
		listed = listed || (app.AppID == "a-gone" && app.ProjectID == "db-gone" && app.OwnerID == "u-cust" && app.ProjectName == "Empty")
	}
	if !listed {
		t.Fatalf("the directory misses an app whose database is gone: %+v", apps)
	}
	owners, err := store.ProjectOwners(ctx)
	if err != nil || owners["db-gone"].ID != "u-cust" {
		t.Fatalf("owners = %+v %v", owners, err)
	}
	subject, found, err := store.ProjectSubject(ctx, "db-gone")
	if err != nil || !found || subject.OrgID != "o-cust" || subject.OwnerID != "u-cust" {
		t.Fatalf("subject = %+v found %v err %v", subject, found, err)
	}
}

func TestReviewDirectoryNamesAnAppOfAContainerWithNoDatabase(t *testing.T) {
	store, _ := consoleFixture(t)
	container := containerApp(t, store, "o-cust", "a-nodb")
	apps, projects, err := store.ReviewDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, app := range apps {
		if app.AppID == "a-nodb" {
			found = app.OwnerID == "u-cust" && app.OrgID == "o-cust" && app.ProjectID == container && app.Tier == "free" && !app.RunningSince.IsZero()
		}
	}
	if !found {
		t.Fatalf("an app in a container with no database belongs to its container's org: %+v", apps)
	}
	if projects[container].OwnerID != "u-cust" {
		t.Fatalf("its project is attributed too: %+v", projects[container])
	}
}

func TestReviewDirectoryKeepsAppOfADeletedContainerOut(t *testing.T) {
	store, _ := consoleFixture(t)
	mustExec(t, store, `INSERT INTO apps (project_id, id, name, status, doc, container_id)
		VALUES ('prj-gonegonegone', 'a-lost', 'a-lost', 'ACTIVE', '{}'::jsonb, 'prj-gonegonegone')`)
	apps, _, err := store.ReviewDirectory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		if app.AppID == "a-lost" {
			t.Fatalf("an app whose container is gone has no org: %+v", app)
		}
	}
}

func TestProjectOwnersNamesAContainerWithNoDatabase(t *testing.T) {
	store, _ := consoleFixture(t)
	container := containerApp(t, store, "o-cust", "a-nodb")
	owners, err := store.ProjectOwners(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if owners[container] != (netmeter.Owner{ID: "u-cust", Tier: "free"}) {
		t.Fatalf("the meter stamps the owner of a container-only app: %+v", owners)
	}
}

func TestProjectSubjectReadsAContainerWithNoDatabase(t *testing.T) {
	store, _ := consoleFixture(t)
	container := containerApp(t, store, "o-cust", "a-nodb")
	subject, found, err := store.ProjectSubject(context.Background(), container)
	if err != nil || !found {
		t.Fatalf("found %v err %v", found, err)
	}
	if subject.OwnerID != "u-cust" || subject.OrgID != "o-cust" || subject.ProjectID != container || subject.Tier != "free" {
		t.Fatalf("subject = %+v", subject)
	}
}

func TestAdminConsoleCountsARunningAppOfAContainerWithNoDatabase(t *testing.T) {
	store, console := consoleFixture(t)
	containerApp(t, store, "o-cust", "a-nodb")
	users, err := console.ListUsers(context.Background(), adminconsole.UserQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, user := range users.Items {
		if user.ID == "u-cust" {
			seen = true
			if user.RunningApps != 2 {
				t.Fatalf("the owner runs a-run and a-nodb: %+v", user)
			}
		}
	}
	if !seen {
		t.Fatal("the owner is not listed")
	}
}

func TestAdminConsoleOrgCountsARunningAppOfAContainerWithNoDatabase(t *testing.T) {
	store, console := consoleFixture(t)
	containerApp(t, store, "o-cust", "a-nodb")
	orgs, err := console.ListOrgs(context.Background(), adminconsole.OrgQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var seen bool
	for _, org := range orgs.Items {
		if org.ID == "o-cust" {
			seen = true
			if org.RunningApps != 2 {
				t.Fatalf("the org runs a-run and a-nodb: %+v", org)
			}
		}
	}
	if !seen {
		t.Fatal("the org is not listed")
	}
}
