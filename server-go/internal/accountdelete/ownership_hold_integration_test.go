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

			if owner := w.ownerOf(orgTeam); owner != alice {
				t.Fatalf("the org belongs to %s after the undo", owner)
			}
			if role := w.roleOf(orgTeam, alice); role != ownerRole {
				t.Fatalf("the account is %q in its org", role)
			}
			if role := w.roleOf(orgTeam, dave); role != "" {
				t.Fatalf("the helper is still %q", role)
			}
			if len(undone.OwnershipReturned) != 1 || undone.OwnershipReturned[0] != orgTeam {
				t.Fatalf("returned %v", undone.OwnershipReturned)
			}
			want := domain.TakenOwnership{OrgName: orgTeam, Email: holder + "@example.test"}
			if len(undone.OwnershipTaken) != 1 || undone.OwnershipTaken[0] != want {
				t.Fatalf("taken back from %+v, want %+v", undone.OwnershipTaken, want)
			}
			if w.ownerOf(orgOther) != frank {
				t.Fatal("the undo touched an org the account never owned")
			}
		})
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
