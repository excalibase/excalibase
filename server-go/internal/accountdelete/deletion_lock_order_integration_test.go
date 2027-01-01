//go:build integration

package accountdelete_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A deletion of an account locks the organizations it owns and then the account. Whatever the accountable owner does
// to their organization at the same moment takes the two in the same order, so neither ends as an internal error.

const (
	lockGuest   = "u-new"
	lockProject = "proj-lock"
)

// ownersActs is what an accountable owner can do that locks their organization and their own row.
var ownersActs = map[string]func(ctx context.Context, w *world, org, owner, other string) error{
	"change a role": func(ctx context.Context, w *world, org, owner, other string) error {
		return w.pg.UpdateOrgMemberRole(ctx, storage.MemberChange{OrgID: org, ActorID: owner, UserID: other}, "admin")
	},
	"remove a member": func(ctx context.Context, w *world, org, owner, other string) error {
		return w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: org, ActorID: owner, UserID: other})
	},
	"transfer": func(ctx context.Context, w *world, org, owner, other string) error {
		_, err := w.store.TransferOwnership(ctx, org, owner, other)
		return err
	},
	"make a policy": func(ctx context.Context, w *world, org, owner, _ string) error {
		_, err := w.pg.CreatePolicy(ctx, storage.PolicyDraft{OrgID: org, Name: "reads", CreatedBy: owner,
			Document: []byte(`{"version":1,"statements":[{"effect":"allow","actions":["project:Get"],"resources":["*"]}]}`)})
		return err
	},
	"add a member": func(ctx context.Context, w *world, org, owner, _ string) error {
		return w.pg.AddOrgMember(ctx, &domain.OrgMember{OrgID: org, UserID: lockGuest, Role: "developer", AddedBy: owner})
	},
	"add a project member": func(ctx context.Context, w *world, org, owner, _ string) error {
		return w.pg.AddProjectMember(ctx, &domain.ProjectMember{ProjectID: lockProject + "-" + org, OrgID: org, UserID: lockGuest, Role: "viewer", AddedBy: owner})
	},
	"invite": func(ctx context.Context, w *world, org, owner, _ string) error {
		return w.pg.CreatePendingInvite(ctx, &domain.PendingInvite{OrgID: org, Email: "guest@example.test", Role: "developer", InvitedBy: owner,
			TokenHash: "sent-" + org, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}})
	},
}

// ownedOrg is an organization of owner with another Owner and a project.
func (w *world) ownedOrg(i int) (org, owner, other string) {
	w.t.Helper()
	org, owner, other = fmt.Sprintf("org-%d", i), fmt.Sprintf("u-own%d", i), fmt.Sprintf("u-other%d", i)
	w.user(owner, "user")
	w.user(other, "user")
	w.org(org, owner, map[string]string{other: ownerRole})
	w.project(lockProject+"-"+org, org)
	return org, owner, other
}

func aborted(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr)
}

func TestLockOrder_TheOwnersActsAndTheirDeletionBothGetAnAnswer(t *testing.T) {
	acts := map[string]func(ctx context.Context, w *world, org, owner, other string) error{
		"the other leaves": func(ctx context.Context, w *world, org, _, other string) error {
			return w.pg.RemoveOrgMember(ctx, storage.MemberChange{OrgID: org, ActorID: other, UserID: other})
		},
	}
	for name, act := range ownersActs {
		acts[name] = act
	}
	for name, act := range acts {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.servicePrincipal()
			w.user(lockGuest, "user")
			for i := range lockRounds {
				w.besideTheDeletion(i, act)
			}
			w.noDeadlocks()
		})
	}
}

// besideTheDeletion runs one act and the deletion of the owner's account at once; both have to get their answer.
func (w *world) besideTheDeletion(i int, act func(ctx context.Context, w *world, org, owner, other string) error) {
	w.t.Helper()
	org, owner, other := w.ownedOrg(i)
	req := selfRequest(baseTime)
	req.UserID, req.CancelHash = owner, accountdelete.HashToken("cancel-"+org)
	var actErr, deleteErr error
	first, second := func() { actErr = act(uncheckedContext(), w, org, owner, other) },
		func() { _, deleteErr = w.store.RequestDeletion(context.Background(), req) }
	if i%2 == 1 {
		first, second = second, first
	}
	atOnce(i/2, first, second)
	if aborted(actErr) || aborted(deleteErr) {
		w.t.Fatalf("round %d: act %v, deletion %v", i, actErr, deleteErr)
	}
	if holder := w.ownerOf(org); w.roleOf(org, holder) != ownerRole {
		w.t.Fatalf("round %d: the organization answers to %s, who is no Owner in it", i, holder)
	}
}

// whileHeld runs act while a transaction that did lock is open, calls during once act waits, and returns act's answer.
func (w *world) whileHeld(lock func(*sql.Tx), act func() error, during func()) error {
	w.t.Helper()
	holder, err := w.db.Begin()
	w.must(err)
	defer func() { _ = holder.Rollback() }()
	lock(holder)
	done := make(chan error, 1)
	go func() { done <- act() }()
	w.waitForALockWait()
	during()
	w.must(holder.Commit())
	return <-done
}

// rowIsFree says whether nobody holds the account's row.
func (w *world) rowIsFree(user string) bool {
	w.t.Helper()
	probe, err := w.db.Begin()
	w.must(err)
	defer func() { _ = probe.Rollback() }()
	_, err = probe.Exec(`SELECT 1 FROM users WHERE id = $1 FOR UPDATE NOWAIT`, user)
	return err == nil
}

func run(w *world, query string, args ...any) func(*sql.Tx) {
	return func(tx *sql.Tx) {
		w.t.Helper()
		if _, err := tx.Exec(query, args...); err != nil {
			w.t.Fatal(err)
		}
	}
}

// Held up on the organization, the owner's act must not yet hold the owner's row, which the deletion takes next.
func TestLockOrder_TheOwnersActsTakeTheOrganizationFirst(t *testing.T) {
	for name, act := range ownersActs {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.user(lockGuest, "user")
			org, owner, other := w.ownedOrg(0)
			err := w.whileHeld(run(w, `SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE`, org),
				func() error { return act(uncheckedContext(), w, org, owner, other) },
				func() {
					if !w.rowIsFree(owner) {
						t.Error("the act holds the owner's row while it waits for the organization")
					}
				})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Staff are not the owner: their row stays first, so a change of their sign-in is still seen before anything else.
func TestLockOrder_StaffsHandOverStillHoldsStaffFirst(t *testing.T) {
	w := stuckWorld(t)
	claim := w.claim()
	err := w.whileHeld(run(w, `SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE`, orgTeam),
		func() error {
			_, err := w.store.HandOverStuck(staffAsks(), claim, handStaff, orgTeam, carol)
			return err
		},
		func() {
			if w.rowIsFree(handStaff) {
				t.Error("staff's row is not held while the hand over waits for the organization")
			}
		})
	if err != nil {
		t.Fatal(err)
	}
}

// The organization is taken before the sign-in is checked; the check still sees what changed while it waited.
func TestLockOrder_AnOldSignInIsStillRefusedAfterTheWait(t *testing.T) {
	for name, act := range ownersActs {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.user(lockGuest, "user")
			org, owner, other := w.ownedOrg(0)
			signedIn := credgen.With(context.Background(), owner, int64(w.count(`SELECT credential_generation FROM users WHERE id = $1`, owner)))
			err := w.whileHeld(run(w, `UPDATE users SET credential_generation = credential_generation + 1 WHERE id = $1`, owner),
				func() error { return act(signedIn, w, org, owner, other) }, func() {})
			if !errors.Is(err, credgen.ErrStale) {
				t.Fatalf("an old sign-in was answered %v", err)
			}
		})
	}
}

// Two transfers by the same owner: the one that waited finds somebody else's organization.
func TestLockOrder_AFormerOwnerIsStillRefusedAfterTheWait(t *testing.T) {
	w := newWorld(t)
	org, owner, other := w.ownedOrg(0)
	err := w.whileHeld(run(w, `UPDATE orgs SET owner_id = $2 WHERE id = $1`, org, other),
		func() error { return ownersActs["transfer"](uncheckedContext(), w, org, owner, other) }, func() {})
	if !errors.Is(err, accountdelete.ErrNotAccountableOwner) || w.ownerOf(org) != other {
		t.Fatalf("a former owner's transfer was answered %v; the organization belongs to %s", err, w.ownerOf(org))
	}
}

// An act whose request ends while it waits for the organization fails, and leaves everything as it was.
func TestLockOrder_AnActThatGivesUpWaitingChangesNothing(t *testing.T) {
	for name, act := range ownersActs {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.user(lockGuest, "user")
			org, owner, other := w.ownedOrg(0)
			ctx, giveUp := context.WithCancel(uncheckedContext())
			defer giveUp()
			// The holder lets go only after the act has answered, so the act cannot win the race.
			answered := make(chan error, 1)
			_ = w.whileHeld(run(w, `SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE`, org),
				func() error { err := act(ctx, w, org, owner, other); answered <- err; return err },
				func() {
					giveUp()
					if err := <-answered; err == nil {
						t.Error("an act whose request ended says it was done")
					}
				})
			if w.ownerOf(org) != owner || w.roleOf(org, other) != ownerRole || w.joined(org, lockGuest) {
				t.Errorf("owner %s, the other's role %q, the new person in %v", w.ownerOf(org), w.roleOf(org, other), w.joined(org, lockGuest))
			}
			if n := w.count(`SELECT (SELECT count(*) FROM pending_invites) + (SELECT count(*) FROM iam_policies WHERE org_id = $1) + (SELECT count(*) FROM project_members)`, org); n != 0 {
				t.Errorf("%d rows were left behind", n)
			}
		})
	}
}

// The undo of a change of address locks the account and then the organizations it gives back. Whatever whoever holds
// the account does to another of its organizations meanwhile, the undo goes through.
func TestLockOrder_TheUndoGoesThroughBesideTheOwnersActs(t *testing.T) {
	for name, names := range map[string][]string{
		"a transfer":                  {"transfer"},
		"a change":                    {"change a role"},
		"a transfer and a change too": {"transfer", "change a role"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			for i := range lockRounds {
				o := w.takeOver(i)
				second := fmt.Sprintf("org-second%d", i)
				w.org(second, o.account, map[string]string{o.helper: ownerRole})
				// The hold on transfers after a change of address would refuse the transfer before it locks more.
				w.exec(`UPDATE users SET security_changed_at = NULL WHERE id = $1`, o.account)
				var acts sync.WaitGroup
				var undoErr error
				atOnce(i, func() {
					for _, act := range names {
						acts.Add(1)
						go func() {
							defer acts.Done()
							_ = ownersActs[act](uncheckedContext(), w, second, o.account, o.helper)
						}()
					}
				}, func() {
					_, undoErr = w.pg.RevertStudioEmailChange(uncheckedContext(), o.undo, "unusable", time.Now())
				})
				acts.Wait()
				if undoErr != nil || w.ownerOf(o.org) != o.account {
					t.Fatalf("round %d: undo %v, the organization handed over before belongs to %s", i, undoErr, w.ownerOf(o.org))
				}
			}
		})
	}
}
