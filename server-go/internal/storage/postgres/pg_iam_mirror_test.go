//go:build integration

package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type writerCase struct {
	name  string
	write func(t *testing.T, store *Store, owner string) (org, user string, want []string)
}

func writerCases() []writerCase {
	ctx := context.Background()
	return []writerCase{
		{"AddOrgMember", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			seedOrgWithOwner(t, store, "org-add", owner)
			addInvitee(t, store, "u-add")
			if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: "org-add", UserID: "u-add", Role: domain.OrgRoleAdmin, AddedBy: "u-add"}); err != nil {
				t.Fatal(err)
			}
			return "org-add", "u-add", []string{mirrorOf(adminPolicy)}
		}},
		{"AcceptPendingInvite", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			store.CreateOrg(ctx, &domain.Org{ID: testOrgInv, Name: "Invites", Slug: "invites", Tier: domain.Free, OwnerID: owner})
			addInvitee(t, store, "u-accept")
			seedAcceptableInvite(t, store, owner, "hash-writers", time.Now().Add(time.Hour))
			if _, err := store.AcceptPendingInvite(ctx, "hash-writers", "u-accept", time.Now()); err != nil {
				t.Fatal(err)
			}
			return testOrgInv, "u-accept", []string{mirrorOf(developerPolicy)}
		}},
		{"CreateOrgWithOwner", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			seedOrgWithOwner(t, store, "org-create", owner)
			return "org-create", owner, []string{mirrorOf(ownerPolicy)}
		}},
		{"EnsurePersonalOrg", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			addInvitee(t, store, "u-personal")
			if _, err := store.EnsurePersonalOrg(ctx, ownedOrg("org-personal", "org-personal", "u-personal", domain.Free)); err != nil {
				t.Fatal(err)
			}
			return "org-personal", "u-personal", []string{mirrorOf(ownerPolicy)}
		}},
		{"UpdateOrgMemberRole", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			org, user, _ := writerCases()[0].write(t, store, owner)
			change := storage.MemberChange{OrgID: org, ActorID: owner, UserID: user}
			if err := store.UpdateOrgMemberRole(ctx, change, domain.OrgRoleViewer); err != nil {
				t.Fatal(err)
			}
			return org, user, []string{mirrorOf(viewerPolicy)}
		}},
		{"RemoveOrgMember", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			org, user, _ := writerCases()[0].write(t, store, owner)
			if err := store.RemoveOrgMember(ctx, storage.MemberChange{OrgID: org, ActorID: owner, UserID: user}); err != nil {
				t.Fatal(err)
			}
			return org, user, nil
		}},
		{"DeleteUserCascade", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			org, user, _ := writerCases()[0].write(t, store, owner)
			if err := store.DeleteUser(ctx, user); err != nil {
				t.Fatal(err)
			}
			return org, user, nil
		}},
		{"DeleteOrgCascade", func(t *testing.T, store *Store, owner string) (string, string, []string) {
			org, user, _ := writerCases()[0].write(t, store, owner)
			if err := store.DeleteOrg(ctx, org); err != nil {
				t.Fatal(err)
			}
			return org, user, nil
		}},
	}
}

// EXC-444 3.2: the trigger covers every writer of org_members (plan 1.3, found by grep for
// INSERT INTO, UPDATE and DELETE FROM org_members, plus the cascades from users and orgs).
func TestTriggerFollowsEveryWriter(t *testing.T) {
	for _, tc := range writerCases() {
		t.Run(tc.name, func(t *testing.T) {
			store, owner := setupOrgTest(t)
			org, user, want := tc.write(t, store, owner)
			wantAttachments(t, store, org, user, want...)
		})
	}
}

func TestInsertClearsLeftoverAttachments(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-left", owner)
	addInvitee(t, store, "u-left")
	mustExec(t, store, insertManagedSQL, "org-left", "u-left", viewerPolicy, "project/prj-x", iamSource)
	mustExec(t, store, insertManagedSQL, "org-left", "u-left", adminPolicy, "*", iamSource)
	mustExec(t, store, insertMemberSQL+` ON CONFLICT DO NOTHING`, "org-left", "u-left", domain.OrgRoleDeveloper)
	wantAttachments(t, store, "org-left", "u-left", mirrorOf(developerPolicy))
}

func TestInsertSkippedByConflictLeavesTheMirrorAlone(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-conf", owner)
	mustExec(t, store, insertMemberSQL+` ON CONFLICT DO NOTHING`, "org-conf", owner, domain.OrgRoleViewer)
	wantAttachments(t, store, "org-conf", owner, mirrorOf(ownerPolicy))
}

func TestDeleteRemovesCustomAndScopedAttachmentsToo(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-rm", owner)
	addInvitee(t, store, "u-rm")
	mustExec(t, store, insertMemberSQL, "org-rm", "u-rm", domain.OrgRoleDeveloper)
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-1', 'org-rm', 'p', '{"version":1,"statements":[]}', false)`)
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, scope, source) VALUES ('org-rm', 'u-rm', 'pol-1', 'project/prj-a', 'iam')`)
	mustExec(t, store, insertManagedSQL, "org-rm", "u-rm", viewerPolicy, "project/prj-b", iamSource)
	mustExec(t, store, `DELETE FROM org_members WHERE org_id = 'org-rm' AND user_id = 'u-rm'`)
	wantAttachments(t, store, "org-rm", "u-rm")
}

func TestUnexpectedRoleWritesNoMirrorAndDoesNotFail(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-odd", owner)
	addInvitee(t, store, "u-odd")
	mustExec(t, store, insertMemberSQL, "org-odd", "u-odd", "Superuser")
	wantAttachments(t, store, "org-odd", "u-odd")
	mustExec(t, store, `UPDATE org_members SET role = $1 WHERE org_id = 'org-odd' AND user_id = 'u-odd'`, domain.OrgRoleAdmin)
	wantAttachments(t, store, "org-odd", "u-odd", mirrorOf(adminPolicy))
	mustExec(t, store, `UPDATE org_members SET role = '' WHERE org_id = 'org-odd' AND user_id = 'u-odd'`)
	wantAttachments(t, store, "org-odd", "u-odd")
	mustExec(t, store, `DELETE FROM org_members WHERE org_id = 'org-odd' AND user_id = 'u-odd'`)
}

func TestUserDeleteCascadeRemovesAttachments(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-u1", owner)
	seedOrgWithOwner(t, store, "org-u2", owner)
	addInvitee(t, store, "u-gone")
	for _, org := range []string{"org-u1", "org-u2"} {
		mustExec(t, store, insertMemberSQL, org, "u-gone", domain.OrgRoleAdmin)
		mustExec(t, store, insertManagedSQL, org, "u-gone", viewerPolicy, "project/prj-a", iamSource)
	}
	if err := store.DeleteUser(context.Background(), "u-gone"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT count(*) FROM iam_attachments WHERE user_id = 'u-gone'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("attachments left after the user was deleted = %d, %v", left, err)
	}
	wantAttachments(t, store, "org-u1", owner, mirrorOf(ownerPolicy))
}

func TestOrgDeleteCascadeRemovesAttachmentsAndPolicies(t *testing.T) {
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, "org-del", owner)
	seedOrgWithOwner(t, store, "org-keep", owner)
	mustExec(t, store, `INSERT INTO iam_policies (id, org_id, name, document, has_deny) VALUES ('pol-del', 'org-del', 'p', '{"version":1,"statements":[]}', false)`)
	mustExec(t, store, `INSERT INTO iam_attachments (org_id, user_id, custom_policy_id, source) VALUES ('org-del', $1, 'pol-del', 'iam')`, owner)
	if err := store.DeleteOrg(context.Background(), "org-del"); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := store.db.QueryRow(`SELECT (SELECT count(*) FROM iam_attachments WHERE org_id = 'org-del') + (SELECT count(*) FROM iam_policies WHERE org_id = 'org-del')`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left after the org was deleted = %d, %v", left, err)
	}
	wantAttachments(t, store, "org-keep", owner, mirrorOf(ownerPolicy))
}

// The SQL function and the policy engine must name the same four built-in policies.
func TestMirrorPolicyNamesMatchTheEngine(t *testing.T) {
	store := testStore(t)
	for _, role := range []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, domain.OrgRoleAdmin, domain.OrgRoleOwner} {
		managed, ok := iam.ManagedForRole(role)
		if !ok {
			t.Fatalf("no managed policy for %s", role)
		}
		var got *string
		if err := store.db.QueryRow(`SELECT iam_managed_policy_for_role($1)`, role).Scan(&got); err != nil || got == nil || *got != managed.ID() {
			t.Fatalf("role %s maps to %v (%v), engine says %s", role, got, err, managed.ID())
		}
	}
	var unknown *string
	if err := store.db.QueryRow(`SELECT iam_managed_policy_for_role('Owner')`).Scan(&unknown); err != nil || unknown != nil {
		t.Fatalf("an unknown role must map to nothing, got %v (%v)", unknown, err)
	}
}
