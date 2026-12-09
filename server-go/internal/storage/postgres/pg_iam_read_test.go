//go:build integration

package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

const readPolicyDocument = `{"version":1,"statements":[{"effect":"allow","actions":["app:Deploy"],"resources":["project/prj-a/*"]}]}`

func seedCustomPolicy(t *testing.T, store *Store, orgID, id string, version int, document string, hasDeny bool) {
	t.Helper()
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, version, has_deny) VALUES ($1, $2, $1, $3::jsonb, $4, $5)`,
		id, orgID, document, version, hasDeny)
}

func seedCustomAttachment(t *testing.T, store *Store, orgID, userID, policyID, scope string) {
	t.Helper()
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, scope, source) VALUES ($1, $2, $3, $4, 'iam')`,
		orgID, userID, policyID, scope)
}

func TestLoadGrantsFromTheStoredMirrorAndCustomAttachments(t *testing.T) {
	store, owner := setupOrgTest(t)
	ctx := context.Background()
	seedOrgWithOwner(t, store, "org-read", owner)
	addInvitee(t, store, "u-read")
	mustExec(t, store, insertMemberSQL, "org-read", "u-read", domain.OrgRoleViewer)
	seedCustomPolicy(t, store, "org-read", "pol-deploy", 4, readPolicyDocument, false)
	seedCustomAttachment(t, store, "org-read", "u-read", "pol-deploy", "project/prj-a")

	grants, err := iam.LoadGrants(ctx, store, iam.NewCache(0), "org-read", "u-read")
	if err != nil || len(grants) != 2 {
		t.Fatalf("grants %d, err %v", len(grants), err)
	}
	if !iam.Decide(grants, authz.AppDeploy, "project/prj-a/app/x").Allowed {
		t.Error("the stored custom policy was not read")
	}
	if iam.Decide(grants, authz.AppDeploy, "project/prj-b/app/x").Allowed {
		t.Error("a project scope reached another project")
	}
	if !iam.Decide(grants, authz.ProjectGet, "project/prj-b").Allowed {
		t.Error("the mirrored viewer role was not read")
	}
}

func TestLoadGrantsOfANonMemberIsEmpty(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-none", owner)
	addInvitee(t, store, "u-none")
	grants, err := iam.LoadGrants(context.Background(), store, iam.NewCache(0), "org-none", "u-none")
	if err != nil || len(grants) != 0 {
		t.Errorf("grants %v, err %v", grants, err)
	}
}

func TestLoadGrantsReadsOnlyTheAskedOrg(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-one", owner)
	seedOrgWithOwner(t, store, "org-two", owner)
	grants, err := iam.LoadGrants(context.Background(), store, iam.NewCache(0), "org-two", owner)
	if err != nil || len(grants) != 1 || grants[0].Policy.ID() != ownerPolicy {
		t.Errorf("grants %v, err %v", grants, err)
	}
}

func TestPolicyDocumentOfAVersionThatMovedOnIsAnError(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-moved", owner)
	seedCustomPolicy(t, store, "org-moved", "pol-new", 2, readPolicyDocument, false)
	if _, err := store.PolicyDocument(context.Background(), "org-moved", "pol-new", 1); err == nil {
		t.Error("an old version answered with the current document")
	}
	if _, err := store.PolicyDocument(context.Background(), "org-two", "pol-new", 2); err == nil {
		t.Error("another org's id answered")
	}
	if document, err := store.PolicyDocument(context.Background(), "org-moved", "pol-new", 2); err != nil || len(document) == 0 {
		t.Errorf("current version: %q %v", document, err)
	}
}
