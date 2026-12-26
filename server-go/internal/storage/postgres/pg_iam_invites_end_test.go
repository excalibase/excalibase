//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const denyInviteDocument = `{"version":1,"statements":[{"effect":"deny","actions":["iam:InviteMember"],"resources":["*"]}]}`

// invite puts sender's invite into the org, whatever they may do, and returns its token hash.
func (e *iamEnv) invite(orgID, sender, address string) string {
	e.t.Helper()
	hash := "hash-" + orgID + "-" + address
	if _, err := e.store.db.Exec(`INSERT INTO pending_invites (org_id, email, role, invited_by, token_hash, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
		orgID, address+"@test.com", domain.OrgRoleAdmin, sender, hash, time.Now().Add(time.Hour)); err != nil {
		e.t.Fatal(err)
	}
	return hash
}

func (e *iamEnv) pendingFrom(orgID, sender string) int {
	e.t.Helper()
	var count int
	if err := e.store.db.QueryRow(`SELECT count(*) FROM pending_invites WHERE org_id = $1 AND invited_by = $2`, orgID, sender).Scan(&count); err != nil {
		e.t.Fatal(err)
	}
	return count
}

func (e *iamEnv) accept(hash, person string) error {
	_, err := e.store.AcceptPendingInvite(e.ctx(), hash, person, time.Now())
	return err
}

func (e *iamEnv) wantEnded(sender, hash string) {
	e.t.Helper()
	if left := e.pendingFrom(writeOrgID, sender); left != 0 {
		e.t.Fatalf("%d invites of %s are still pending", left, sender)
	}
	wantRefusal(e.t, "accept", e.accept(hash, e.outsider("late-"+sender)), storage.ErrInviteInvalid)
}

func TestLosingTheRightToInviteEndsTheSendersInvites(t *testing.T) {
	changes := map[string]func(e *iamEnv, sender string) error{
		"removed from the org": func(e *iamEnv, sender string) error {
			return e.store.RemoveOrgMember(e.ctx(), e.change(e.owner, sender))
		},
		"removed as a principal": func(e *iamEnv, sender string) error {
			return e.store.RemovePrincipal(e.ctx(), e.change(e.owner, sender))
		},
		"lowered role": func(e *iamEnv, sender string) error {
			return e.store.UpdateOrgMemberRole(e.ctx(), e.change(e.owner, sender), domain.OrgRoleDeveloper)
		},
		"lowered principal role": func(e *iamEnv, sender string) error {
			return e.store.ChangePrincipalRole(e.ctx(), e.change(e.owner, sender), domain.OrgRoleViewer)
		},
		"detached policy": func(e *iamEnv, sender string) error {
			return e.store.DetachPolicy(e.ctx(), e.attachment(e.owner, sender, managedOf("AdminAccess"), iam.ScopeAll))
		},
		"attached deny": func(e *iamEnv, sender string) error {
			return e.attach(sender, customOf(e.ownerPolicy("no-invites", denyInviteDocument)), iam.ScopeAll)
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			env := newIAMEnv(t)
			sender := env.admin("u-sender")
			hash := env.invite(writeOrgID, sender, "second")
			if err := change(env, sender); err != nil {
				t.Fatal(err)
			}
			env.wantEnded(sender, hash)
		})
	}
}

func TestEditingTheRightOutOfAPolicyEndsItsHoldersInvites(t *testing.T) {
	env := newIAMEnv(t)
	sender := env.member("u-sender", domain.OrgRoleDeveloper)
	policy := env.ownerPolicy("inviting", `{"version":1,"statements":[{"effect":"allow","actions":["iam:InviteMember"],"resources":["*"]}]}`)
	env.mustAttach(sender, customOf(policy), iam.ScopeAll)
	hash := env.invite(writeOrgID, sender, "second")
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(policy), []byte(appGetDocument)); err != nil {
		t.Fatal(err)
	}
	env.wantEnded(sender, hash)
}

func TestInvitesOfASenderWhoKeepsTheRightStay(t *testing.T) {
	env := newIAMEnv(t)
	sender := env.member("u-sender", domain.OrgRoleOwner)
	other := env.admin("u-other")
	mine := env.invite(writeOrgID, sender, "second")
	theirs := env.invite(writeOrgID, other, "third")
	if err := env.store.UpdateOrgMemberRole(env.ctx(), env.change(env.owner, sender), domain.OrgRoleAdmin); err != nil {
		t.Fatal(err)
	}
	for hash, person := range map[string]string{mine: env.outsider("u-second"), theirs: env.outsider("u-third")} {
		if err := env.accept(hash, person); err != nil {
			t.Fatalf("accept %s: %v", hash, err)
		}
	}
}

func TestRemovalLeavesTheSendersInvitesOfAnotherOrg(t *testing.T) {
	env := newIAMEnv(t)
	sender := env.admin("u-sender")
	seedOrgWithOwner(t, env.store, "org-x", sender)
	env.invite(writeOrgID, sender, "second")
	elsewhere := env.invite("org-x", sender, "second")
	if err := env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, sender)); err != nil {
		t.Fatal(err)
	}
	if err := env.accept(elsewhere, env.outsider("u-second")); err != nil {
		t.Fatalf("invite of the other org: %v", err)
	}
}

// A row filed while the removal was under way, or before this rule, is refused when it is redeemed.
func TestAnInviteOfSomeoneWhoMayNotInviteIsNotRedeemed(t *testing.T) {
	env := newIAMEnv(t)
	sender := env.outsider("u-sender")
	hash := env.invite(writeOrgID, sender, "second")
	wantRefusal(t, "accept", env.accept(hash, env.outsider("u-second")), storage.ErrInviteInvalid)
}

// The platform's own principal holds no membership, and its invites are redeemed.
func TestAnInviteOfAServicePrincipalIsRedeemed(t *testing.T) {
	env := newIAMEnv(t)
	sender := env.outsider("u-platform")
	if _, err := env.store.db.Exec(`UPDATE users SET kind = $1 WHERE id = $2`, domain.UserKindService, sender); err != nil {
		t.Fatal(err)
	}
	hash := env.invite(writeOrgID, sender, "second")
	if err := env.accept(hash, env.outsider("u-second")); err != nil {
		t.Fatal(err)
	}
}

// Either the accept lands first or the removal ends the invite; neither fails for a lock.
func TestAcceptAndRemovalAtOnce(t *testing.T) {
	env := newIAMEnv(t)
	for round := range 20 {
		sender := env.admin(fmt.Sprintf("u-sender-%d", round))
		invitee := env.outsider(fmt.Sprintf("u-invitee-%d", round))
		hash := env.invite(writeOrgID, sender, invitee)
		accept := goRun(func() error { return env.accept(hash, invitee) })
		remove := goRun(func() error { return env.store.RemoveOrgMember(env.ctx(), env.change(env.owner, sender)) })
		if err := remove.result(); err != nil {
			t.Fatalf("round %d: remove = %v", round, err)
		}
		if err := accept.result(); err != nil && !errors.Is(err, storage.ErrInviteInvalid) {
			t.Fatalf("round %d: accept = %v", round, err)
		}
		if left := env.pendingFrom(writeOrgID, sender); left != 0 {
			t.Fatalf("round %d: %d invites left", round, left)
		}
	}
}
