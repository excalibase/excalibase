//go:build integration

package accountdelete_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const movedAddress = "alice-moved@example.test"

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// moveAddress changes alice's address through the store, asked for and confirmed at now.
func (w *world) moveAddress(ctx context.Context, now time.Time) {
	w.t.Helper()
	w.must(w.pg.CreateStudioEmailChange(ctx, &domain.StudioEmailChange{UserID: alice, OldEmail: alice + "@example.test", NewEmail: movedAddress,
		RequestedAt: now, ExpiresAt: now.Add(time.Hour)}, "ask-hash"))
	_, err := w.pg.ConfirmStudioEmailChange(ctx, alice, "ask-hash", "undo-hash", now)
	w.must(err)
}

func (w *world) undo(ctx context.Context) *domain.StudioEmailRevert {
	w.t.Helper()
	undone, err := w.pg.RevertStudioEmailChange(ctx, "undo-hash", "unusable", time.Now())
	w.must(err)
	return undone
}

func (w *world) ownerOf(orgID string) string {
	w.t.Helper()
	var owner string
	w.must(w.db.QueryRow(`SELECT owner_id FROM orgs WHERE id = $1`, orgID).Scan(&owner))
	return owner
}

func (w *world) roleOf(orgID, userID string) string {
	var role string
	_ = w.db.QueryRow(`SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`, orgID, userID).Scan(&role)
	return role
}

// A change of password, address or second step holds back a transfer for OwnershipHold, and no longer.
func TestPostgres_TransferIsHeldAfterASignInChange(t *testing.T) {
	enrol := func(ctx context.Context, w *world) {
		w.must(w.pg.BeginStudioMFA(ctx, alice))
		w.must(w.pg.ConfirmStudioMFA(ctx, alice, 1, []string{"code"}, time.Now()))
	}
	changes := map[string]func(ctx context.Context, w *world){
		"password": func(ctx context.Context, w *world) { w.must(w.pg.UpdateUserPassword(ctx, alice, "new-hash")) },
		"password in Studio": func(ctx context.Context, w *world) {
			var generation int64
			w.must(w.db.QueryRow(`SELECT credential_generation FROM users WHERE id = $1`, alice).Scan(&generation))
			_, err := w.pg.ChangeUserPassword(ctx, alice, "new-hash", generation)
			w.must(err)
		},
		"password reset by link": func(ctx context.Context, w *world) {
			w.exec(`INSERT INTO password_resets (user_id, token_hash, expires_at) VALUES ($1, 'reset-hash', now() + interval '1 hour')`, alice)
			_, err := w.pg.ResetPasswordByLink(ctx, storage.PasswordResetByLink{TokenHash: "reset-hash", UserID: alice, PasswordHash: "new-hash", Now: time.Now()})
			w.must(err)
		},
		"password discarded": func(ctx context.Context, w *world) { w.must(w.pg.DiscardUserPassword(ctx, alice, "unusable")) },
		"address":            func(ctx context.Context, w *world) { w.moveAddress(ctx, time.Now()) },
		"second step on":     enrol,
		"second step off": func(ctx context.Context, w *world) {
			enrol(ctx, w)
			w.exec(`UPDATE users SET security_changed_at = NULL WHERE id = $1`, alice)
			w.must(w.pg.RemoveStudioMFA(ctx, alice))
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			w := transferWorld(t)
			ctx := credgen.Unchecked(context.Background())
			change(ctx, w)
			_, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
			var held *accountdelete.OwnershipHeldError
			if !errors.As(err, &held) {
				t.Fatalf("transfer right after the change: %v", err)
			}
			if left := time.Until(held.Until); left < domain.OwnershipHold-time.Hour || left > domain.OwnershipHold {
				t.Fatalf("held for %v", left)
			}
			if w.ownerOf(orgTeam) != alice {
				t.Fatal("a held transfer moved the org")
			}
			w.exec(`UPDATE users SET security_changed_at = $2 WHERE id = $1`, alice, time.Now().Add(-domain.OwnershipHold-time.Minute))
			if _, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob); err != nil {
				t.Fatalf("transfer once the hold is over: %v", err)
			}
		})
	}
}

// Whoever held the account hands the org to a helper, then moves the address. The undo gives the org back,
// whatever the helper did to the account's membership meanwhile.
func TestPostgres_UndoGivesBackAnOrgHandedOver(t *testing.T) {
	cases := []struct {
		name      string
		meanwhile func(ctx context.Context, w *world)
	}{
		{"nothing else happened", func(context.Context, *world) {}},
		{"the helper demoted the account", func(ctx context.Context, w *world) {
			w.must(w.pg.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: orgTeam, ActorID: dave, UserID: alice}, "viewer"))
		}},
		{"the helper removed the account", func(ctx context.Context, w *world) {
			w.must(w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: orgTeam, ActorID: dave, UserID: alice}))
		}},
		{"the helper handed the org on", func(ctx context.Context, w *world) {
			_, err := w.store.TransferOwnership(ctx, orgTeam, dave, carol)
			w.must(err)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := transferWorld(t)
			ctx := credgen.Unchecked(context.Background())
			w.must(w.pg.AddOrgMember(ctx, &domain.OrgMember{OrgID: orgTeam, UserID: dave, Role: "admin", AddedBy: alice}))
			_, err := w.store.TransferOwnership(ctx, orgTeam, alice, dave)
			w.must(err)
			c.meanwhile(ctx, w)
			holder := w.ownerOf(orgTeam)
			w.moveAddress(ctx, time.Now())

			undone := w.undo(ctx)

			w.wantGivenBack(undone, holder)
		})
	}
}

// wantGivenBack is alice owning org-team again, its helper dave gone, and holder named to be told.
func (w *world) wantGivenBack(undone *domain.StudioEmailRevert, holder string) {
	w.t.Helper()
	if owner := w.ownerOf(orgTeam); owner != alice {
		w.t.Fatalf("the org belongs to %s after the undo", owner)
	}
	if role := w.roleOf(orgTeam, alice); role != ownerRole {
		w.t.Fatalf("the account is %q in its org", role)
	}
	if role := w.roleOf(orgTeam, dave); role != "" {
		w.t.Fatalf("the helper is still %q", role)
	}
	if len(undone.OwnershipReturned) != 1 || undone.OwnershipReturned[0] != orgTeam {
		w.t.Fatalf("returned %v", undone.OwnershipReturned)
	}
	want := domain.TakenOwnership{OrgName: orgTeam, Email: holder + "@example.test"}
	if len(undone.OwnershipTaken) != 1 || undone.OwnershipTaken[0] != want {
		w.t.Fatalf("taken back from %+v, want %+v", undone.OwnershipTaken, want)
	}
	if w.ownerOf(orgOther) != frank {
		w.t.Fatal("the undo touched an org the account never owned")
	}
}

// Handing over to someone who was a member long before is taken back too; they keep their membership.
func TestPostgres_UndoTakesTheOrgBackFromAnEarlierMember(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, carol)
	w.must(err)
	w.moveAddress(ctx, time.Now())
	w.undo(ctx)
	if w.ownerOf(orgTeam) != alice || w.roleOf(orgTeam, carol) == "" {
		t.Fatalf("owner %s, earlier member %q", w.ownerOf(orgTeam), w.roleOf(orgTeam, carol))
	}
	w.must(w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: orgTeam, ActorID: alice, UserID: carol}))
}

// A transfer from before the cut-off was the holder's own and stays.
func TestPostgres_UndoKeepsAnEarlierTransfer(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
	w.must(err)
	w.exec(`UPDATE org_ownership_transfers SET transferred_at = $1`, time.Now().Add(-domain.StudioSessionTTL-time.Hour))
	w.moveAddress(ctx, time.Now())
	undone := w.undo(ctx)
	if w.ownerOf(orgTeam) != bob || w.roleOf(orgTeam, bob) != ownerRole || len(undone.OwnershipReturned) != 0 {
		t.Fatalf("owner %s, returned %v", w.ownerOf(orgTeam), undone.OwnershipReturned)
	}
}

// A transfer and an undo at the same moment both finish, and the account owns its org in the end.
func TestPostgres_TransferAndUndoAtOnce(t *testing.T) {
	for range 5 {
		w := transferWorld(t)
		ctx := credgen.Unchecked(context.Background())
		w.moveAddress(ctx, time.Now())
		w.exec(`UPDATE users SET security_changed_at = NULL WHERE id = $1`, alice)
		start, transferred := make(chan struct{}), make(chan error, 1)
		go func() {
			<-start
			_, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
			transferred <- err
		}()
		close(start)
		w.undo(ctx)
		var held *accountdelete.OwnershipHeldError
		if err := <-transferred; err != nil && !errors.As(err, &held) {
			t.Fatalf("the transfer: %v", err)
		}
		if owner := w.ownerOf(orgTeam); owner != alice {
			t.Fatalf("the org belongs to %s", owner)
		}
	}
}

// Removing a second step that was never finished changes nothing about how the account signs in.
func TestPostgres_AnUnfinishedSecondStepHoldsNothing(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	w.must(w.pg.BeginStudioMFA(ctx, alice))
	w.must(w.pg.RemoveStudioMFA(ctx, alice))
	if _, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob); err != nil {
		t.Fatalf("transfer after an unfinished set-up was removed: %v", err)
	}
}

// handedToHelper is an org of only the account and a helper it added a moment ago, handed to the helper.
func handedToHelper(t *testing.T) (*world, context.Context) {
	t.Helper()
	w := newWorld(t)
	ctx := credgen.Unchecked(context.Background())
	w.user(alice, "user")
	w.user(dave, "user")
	w.org(orgTeam, alice, nil)
	w.must(w.pg.AddOrgMember(ctx, &domain.OrgMember{OrgID: orgTeam, UserID: dave, Role: "admin", AddedBy: alice}))
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, dave)
	w.must(err)
	return w, ctx
}

// With no other Owner the helper is the last one until the organization is back, so it is given back first.
func TestPostgres_UndoRemovesAHelperWhoWasTheOnlyOwner(t *testing.T) {
	w, ctx := handedToHelper(t)
	w.must(w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: orgTeam, ActorID: dave, UserID: alice}))
	w.moveAddress(ctx, time.Now())
	w.undo(ctx)
	if owner, role := w.ownerOf(orgTeam), w.roleOf(orgTeam, dave); owner != alice || role != "" {
		t.Fatalf("owner %s, helper %q", owner, role)
	}
}

// A deny the helper attached to the account goes with the undo; what was only allowed stays.
func TestPostgres_UndoDropsTheDeniesOfTheReturnedAccount(t *testing.T) {
	w, ctx := handedToHelper(t)
	policies := map[string]string{
		"denier":  `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]},{"effect":"deny","actions":["database:Delete"],"resources":["*"]}]}`,
		"allower": `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`,
	}
	for name, document := range policies {
		policy, err := w.pg.CreatePolicy(ctx, storage.PolicyDraft{OrgID: orgTeam, Name: name, CreatedBy: dave, Document: []byte(document)})
		w.must(err)
		w.must(w.pg.AttachPolicy(ctx, storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: orgTeam, ActorID: dave, UserID: alice},
			Policy: storage.PolicyRef{CustomID: policy.ID}, Scope: iam.ScopeAll}))
	}
	w.moveAddress(ctx, time.Now())
	w.undo(ctx)
	const attached = `SELECT count(*) FROM iam_attachments a JOIN iam_policies p ON p.id = a.custom_policy_id WHERE a.user_id = $1 AND p.name = $2`
	if denier, allower := w.count(attached, alice, "denier"), w.count(attached, alice, "allower"); denier != 0 || allower != 1 {
		t.Fatalf("deny attachments %d, allow attachments %d", denier, allower)
	}
}

// An organization that came back to the account before the undo is not reported as given back.
func TestPostgres_UndoReportsNothingForAnOrgAlreadyBack(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
	w.must(err)
	_, err = w.store.TransferOwnership(ctx, orgTeam, bob, alice)
	w.must(err)
	w.moveAddress(ctx, time.Now())
	undone := w.undo(ctx)
	if len(undone.OwnershipReturned) != 0 || len(undone.OwnershipTaken) != 0 {
		t.Fatalf("returned %v, taken from %v", undone.OwnershipReturned, undone.OwnershipTaken)
	}
}

// The helper is handing the organization on as the undo runs: the undo waits, then takes it from the new owner.
func TestPostgres_UndoWaitsForATransferInFlight(t *testing.T) {
	w := transferWorld(t)
	ctx := credgen.Unchecked(context.Background())
	_, err := w.store.TransferOwnership(ctx, orgTeam, alice, bob)
	w.must(err)
	w.moveAddress(ctx, time.Now())
	inFlight, err := w.db.Begin()
	w.must(err)
	defer func() { _ = inFlight.Rollback() }()
	_, err = inFlight.Exec(`UPDATE orgs SET owner_id = $2 WHERE id = $1`, orgTeam, carol)
	w.must(err)
	type result struct {
		undone *domain.StudioEmailRevert
		err    error
	}
	finished := make(chan result, 1)
	go func() {
		undone, err := w.pg.RevertStudioEmailChange(ctx, "undo-hash", "unusable", time.Now())
		finished <- result{undone, err}
	}()
	w.waitForALockWait()
	w.must(inFlight.Commit())
	got := <-finished
	w.must(got.err)
	want := domain.TakenOwnership{OrgName: orgTeam, Email: carol + "@example.test"}
	if w.ownerOf(orgTeam) != alice || len(got.undone.OwnershipTaken) != 1 || got.undone.OwnershipTaken[0] != want {
		t.Fatalf("owner %s, taken from %+v", w.ownerOf(orgTeam), got.undone.OwnershipTaken)
	}
}
