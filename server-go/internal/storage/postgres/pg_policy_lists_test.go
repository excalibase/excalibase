//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func orgIDsOfList(orgs []*domain.Org) map[string]bool {
	ids := map[string]bool{}
	for _, org := range orgs {
		ids[org.ID] = true
	}
	return ids
}

// A person who holds an attachment and has no member row has the org; so does one with a member row only,
// through the mirror, and a stranger has none.
func TestFindOrgsByAttachmentListsTheOrgsOfAPolicyOnlyPerson(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := context.Background()
	seedOrgWithOwner(t, store, "org-listed", owner)
	seedOrgWithOwner(t, store, "org-unlisted", owner)
	addInvitee(t, store, "u-policy-only")
	addInvitee(t, store, "u-stranger")
	seedCustomPolicy(t, store, "org-listed", "pol-list", 1, readPolicyDocument, false)
	seedCustomAttachment(t, store, "org-listed", "u-policy-only", "pol-list", "project/prj-a")

	got, err := store.FindOrgsByAttachment(ctx, "u-policy-only")
	if err != nil || len(got) != 1 || got[0].ID != "org-listed" {
		t.Fatalf("a policy-only person: %v, %v", orgIDsOfList(got), err)
	}
	if got, err = store.FindOrgsByAttachment(ctx, "u-stranger"); err != nil || len(got) != 0 {
		t.Fatalf("a stranger: %v, %v", orgIDsOfList(got), err)
	}
	if got, err = store.FindOrgsByAttachment(ctx, owner); err != nil || len(got) < 2 {
		t.Fatalf("the owner's mirrored attachment lists both orgs once each: %v, %v", orgIDsOfList(got), err)
	}
}

func TestDatabaseHomesMapsEveryDatabaseToItsContainerAndOrg(t *testing.T) {
	store := testStore(t)
	seedOrg(t, store, "org-homes")
	container := containerOnly(t, store, "org-homes", domain.ProjectActive)
	mustExec(t, store, `INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, container_id)
		VALUES ('proj-homes1', 'org-homes', 'owner-org-homes', 'ACTIVE', 'Homes', 'ns-homes', '1Gi', FALSE, $1)`, container)

	homes, err := store.DatabaseHomes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if home := homes["proj-homes1"]; home.ContainerID != container || home.OrgID != "org-homes" {
		t.Errorf("home %+v, want container %s and the org", home, container)
	}
}
