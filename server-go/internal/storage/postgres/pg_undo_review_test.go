//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const reviewOrg = "org-review"

var firstPage = domain.UndoReviewPage{Limit: domain.UndoReviewPageSize}

// customPolicyBy makes a custom policy in orgID as its owner and returns its id.
func (p emailChangeProbe) customPolicyBy(orgID, owner, name string) string {
	p.t.Helper()
	policy, err := p.store.CreatePolicy(uncheckedCtx(), storage.PolicyDraft{OrgID: orgID, Name: name, Document: []byte(appGetDocument), CreatedBy: owner})
	p.must(err)
	return policy.ID
}

// editPolicy edits policyID as actor.
func (p emailChangeProbe) editPolicy(policyID, actor, document string) {
	p.t.Helper()
	_, err := p.store.EditPolicy(uncheckedCtx(), storage.PolicyChange{OrgID: reviewOrg, ActorID: actor, PolicyID: policyID}, []byte(document))
	p.must(err)
}

// Policy edits and service-account switches the mover made are listed, not rolled back;
// those made before the cut-off or by someone else are not listed.
func TestUndo_ListsPolicyEditsAndServiceAccountSwitches(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := uncheckedCtx()
	seedOrgWithOwner(t, p.store, reviewOrg, "mail-a")
	p.addMember(reviewOrg, "mail-b", domain.OrgRoleOwner, "mail-a")
	p.backdate("mail-b", p.now.Add(-2*domain.StudioSessionTTL))
	policyID := p.customPolicyBy(reviewOrg, "mail-a", "readers")
	enabled := seedServiceAccount(t, p.store, reviewOrg, "ci-enabled")
	disabled := seedServiceAccount(t, p.store, reviewOrg, "ci-disabled")
	p.must(p.store.DisableServiceAccount(ctx, reviewOrg, enabled, "mail-b", p.now))
	p.editPolicy(policyID, "mail-a", appGetAndSelfDocument)
	p.file(`UPDATE access_changes_made SET changed_at = $1`, p.now.Add(-2*domain.StudioSessionTTL))

	p.moveAddress("mail-a")
	p.editPolicy(policyID, "mail-a", appGetDocument)
	p.must(p.store.EnableServiceAccount(ctx, reviewOrg, enabled, "mail-a"))
	p.must(p.store.DisableServiceAccount(ctx, reviewOrg, disabled, "mail-a", p.now))
	p.editPolicy(policyID, "mail-b", appGetAndSelfDocument)

	p.undo("mail-a")
	review := p.reviewed("mail-a")
	if listed(review, domain.AccessChangePolicyEdit, "readers") != 1 {
		t.Fatalf("the mover's policy edit is not listed once: %+v", review)
	}
	if listed(review, domain.AccessChangeServiceAccountEnabled, "ci-enabled") != 1 || listed(review, domain.AccessChangeServiceAccountDisabled, "ci-disabled") != 1 {
		t.Fatalf("the mover's service-account switches are not listed: %+v", review)
	}
	if len(review) != 3 {
		t.Fatalf("the undo listed changes from before the cut-off or by someone else: %+v", review)
	}
	if p.count(`SELECT count(*) FROM service_accounts WHERE id = $1 AND disabled_at IS NULL`, enabled) != 1 {
		t.Fatal("the undo rolled back a service-account switch; it is listed, not rolled back")
	}
}

// Studio shows the account the changes its last undo listed, until StudioUndoReviewTTL ends;
// another account sees none of them.
func TestUndoReview_ShowsTheLastUndosListToTheAccountOnly(t *testing.T) {
	p := newEmailChangeProbe(t)
	ctx := uncheckedCtx()
	p.people("promoted")
	seedOrgWithOwner(t, p.store, reviewOrg, "mail-a")
	p.addMember(reviewOrg, "promoted", domain.OrgRoleViewer, "mail-a")
	p.backdate("promoted", p.now.Add(-2*domain.StudioSessionTTL))
	if review, err := p.store.UndoneStudioEmailChange(ctx, "mail-a", p.now, firstPage); err != nil || review != nil {
		t.Fatalf("an account with no undo has a review: %+v %v", review, err)
	}

	p.moveAddress("mail-a")
	p.must(p.store.ChangePrincipalRole(ctx, storage.MemberChange{OrgID: reviewOrg, ActorID: "mail-a", UserID: "promoted"}, domain.OrgRoleAdmin))
	p.undo("mail-a")

	undoneAt := p.now.Add(time.Hour)
	review, err := p.store.UndoneStudioEmailChange(ctx, "mail-a", undoneAt.Add(time.Minute), firstPage)
	p.must(err)
	if review == nil || len(review.Changes) != 1 || review.Changes[0].Subject != "promoted@example.test" || review.Changes[0].Kind != domain.AccessChangeOrgAccess {
		t.Fatalf("the review does not list the mover's change: %+v", review)
	}
	if !review.RevertedAt.Equal(undoneAt) || !review.Since.Equal(p.now.Add(-domain.StudioSessionTTL)) {
		t.Fatalf("the review names the wrong window: %+v", review)
	}
	if other, err := p.store.UndoneStudioEmailChange(ctx, "mail-b", undoneAt, firstPage); err != nil || other != nil {
		t.Fatalf("another account sees the review: %+v %v", other, err)
	}
	if late, err := p.store.UndoneStudioEmailChange(ctx, "mail-a", undoneAt.Add(domain.StudioUndoReviewTTL+time.Minute), firstPage); err != nil || late != nil {
		t.Fatalf("the review outlived its window: %+v %v", late, err)
	}
}

// iamWrite is one write that gives or changes access, made by mail-a in the request ctx.
type iamWrite struct {
	name  string
	write func(p emailChangeProbe, ctx context.Context) error
}

func iamWrites(projectID string) []iamWrite {
	return []iamWrite{
		{"add org member", func(p emailChangeProbe, ctx context.Context) error {
			return p.store.AddOrgMember(ctx, &domain.OrgMember{OrgID: reviewOrg, UserID: "accomplice", Role: domain.OrgRoleOwner, AddedBy: "mail-a"})
		}},
		{"org member role", func(p emailChangeProbe, ctx context.Context) error {
			return p.store.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: reviewOrg, ActorID: "mail-a", UserID: "insider"}, domain.OrgRoleOwner)
		}},
		{"principal role", func(p emailChangeProbe, ctx context.Context) error {
			return p.store.ChangePrincipalRole(ctx, storage.MemberChange{OrgID: reviewOrg, ActorID: "mail-a", UserID: "insider"}, domain.OrgRoleOwner)
		}},
		{"attach policy", func(p emailChangeProbe, ctx context.Context) error {
			return p.store.AttachPolicy(ctx, storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: reviewOrg, ActorID: "mail-a", UserID: "insider"},
				Policy: storage.PolicyRef{Managed: managedIDOf(domain.OrgRoleAdmin)}, Scope: "project/prj-a"})
		}},
		{"add project member", func(p emailChangeProbe, ctx context.Context) error {
			return p.store.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: projectID, OrgID: reviewOrg, UserID: "insider", Role: domain.ProjectRoleAdmin, AddedBy: "mail-a"})
		}},
		{"enable service account", func(p emailChangeProbe, ctx context.Context) error {
			var accountID string
			p.must(p.store.db.QueryRow(`SELECT id FROM service_accounts WHERE org_id = $1`, reviewOrg).Scan(&accountID))
			return p.store.EnableServiceAccount(ctx, reviewOrg, accountID, "mail-a")
		}},
	}
}

// staleWriteOrg is an org mail-a owns with an insider viewer, a disabled service account and a database.
func (p emailChangeProbe) staleWriteOrg() string {
	p.t.Helper()
	p.people("accomplice", "insider")
	seedOrgWithOwner(p.t, p.store, reviewOrg, "mail-a")
	p.addMember(reviewOrg, "insider", domain.OrgRoleViewer, "mail-a")
	p.backdate("insider", p.now.Add(-2*domain.StudioSessionTTL))
	account := seedServiceAccount(p.t, p.store, reviewOrg, "ci")
	p.must(p.store.DisableServiceAccount(uncheckedCtx(), reviewOrg, account, "mail-a", p.now))
	container := containerOnly(p.t, p.store, reviewOrg, domain.ProjectActive)
	projectID := "db-" + reviewOrg
	p.must(v2InsertDatabase(p.store, container, instanceRow(projectID, reviewOrg)))
	return projectID
}

// An IAM write by a request that authenticated before the undo is refused once the undo
// has committed: it would otherwise land after the undo and never be removed or listed.
func TestUndo_AnIAMWriteAuthenticatedBeforeTheUndoIsRefused(t *testing.T) {
	for _, write := range iamWrites("db-" + reviewOrg) {
		t.Run(write.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.staleWriteOrg()
			inFlight := p.stamped("mail-a")
			p.undoNow("mail-a")
			if err := write.write(p, inFlight); !errors.Is(err, credgen.ErrStale) {
				t.Fatalf("a request that authenticated before the undo made an IAM write after it: err = %v", err)
			}
			if err := write.write(p, p.stamped("mail-a")); err != nil {
				t.Fatalf("a request that authenticated after the undo was refused: %v", err)
			}
		})
	}
}

// An IAM write whose body arrives while the undo holds the account waits for it, then is
// refused: the slow-body race of an accomplice made owner after the undo.
func TestUndo_AnIAMWriteInFlightWaitsForTheUndoAndIsRefused(t *testing.T) {
	p := newEmailChangeProbe(t)
	p.staleWriteOrg()
	inFlight := p.stamped("mail-a")

	undo, err := p.store.db.BeginTx(context.Background(), nil)
	p.must(err)
	defer func() { _ = undo.Rollback() }()
	_, err = undo.Exec(`UPDATE users SET credential_generation = credential_generation + 1 WHERE id = 'mail-a'`)
	p.must(err)

	written := make(chan error, 1)
	go func() {
		written <- p.store.ChangePrincipalRole(inFlight, storage.MemberChange{OrgID: reviewOrg, ActorID: "mail-a", UserID: "insider"}, domain.OrgRoleOwner)
	}()
	p.waitForLockWait()
	p.must(undo.Commit())
	if err := <-written; !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("a write in flight landed after the undo: %v", err)
	}
	if p.roleIn(reviewOrg, "insider") != domain.OrgRoleViewer {
		t.Fatal("the insider was made owner after the undo")
	}
}

// An IAM write with no generation for its actor is refused: no path skips the check.
func TestIAMWritesNeedTheRequestsGeneration(t *testing.T) {
	for _, write := range iamWrites("db-" + reviewOrg) {
		t.Run(write.name, func(t *testing.T) {
			p := newEmailChangeProbe(t)
			p.staleWriteOrg()
			if err := write.write(p, context.Background()); !errors.Is(err, credgen.ErrUnstamped) {
				t.Fatalf("an IAM write was made with no generation: err = %v", err)
			}
		})
	}
}
