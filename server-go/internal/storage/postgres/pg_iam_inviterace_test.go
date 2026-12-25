//go:build integration

package postgres

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// rowTwoPerson is an Admin who holds a deny: no member row, attachments only (row 2 of the rollback table).
func (e *iamEnv) rowTwoPerson(id string) string {
	e.t.Helper()
	person := e.member(id, domain.OrgRoleAdmin)
	e.mustAttach(person, customOf(e.policy("first-"+id, true)), iam.ScopeAll)
	if e.rowRole(person) != "" {
		e.t.Fatalf("%s kept a member row", id)
	}
	return person
}

func (e *iamEnv) inviteWriters() map[string]func(person string) error {
	return map[string]func(string) error{
		"AddOrgMember": func(person string) error {
			return e.store.AddOrgMember(e.ctx(), &domain.OrgMember{OrgID: writeOrgID, UserID: person, Role: domain.OrgRoleAdmin, AddedBy: person})
		},
		"AcceptPendingInvite": func(person string) error {
			hash := "hash-" + person
			invite := &domain.PendingInvite{OrgID: writeOrgID, Email: hash + "@test.com", Role: domain.OrgRoleAdmin, InvitedBy: e.owner,
				TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}}
			if err := e.store.CreatePendingInvite(e.ctx(), invite); err != nil {
				return err
			}
			_, err := e.store.AcceptPendingInvite(e.ctx(), hash, person, time.Now())
			return err
		},
	}
}

func (e *iamEnv) mustBegin() *sql.Tx {
	e.t.Helper()
	tx, err := e.store.db.BeginTx(credgen.Unchecked(uncheckedCtx()), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func (e *iamEnv) assertQuiet(person string) {
	e.t.Helper()
	run := &propertyRun{iamEnv: e}
	run.checkRows(e.t, person)
	run.checkNotWider(e.t, person)
}

// The invite's insert is open when the store reads the person: the store waits, then sees the member row.
func TestAttachWaitsForAnInviteInFlight(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	person := env.rowTwoPerson("u-race-a")
	second := env.policy("second", true)
	invite := env.mustBegin()
	if _, err := invite.Exec(insertMemberSQL, writeOrgID, person, domain.OrgRoleAdmin); err != nil {
		t.Fatal(err)
	}
	attach := goRun(func() error { return env.attach(person, customOf(second), iam.ScopeAll) })
	attach.settle(t, env.store)
	mustCommit(t, invite)
	if err := attach.result(); err != nil {
		t.Fatalf("attach after the invite = %v", err)
	}
	env.assertQuiet(person)
}

// The store's change is open when the invite inserts the row: the insert waits, so its clearing of
// leftovers sees the store's rows.
func TestInviteWaitsForAStoreChangeInFlight(t *testing.T) {
	ownServer(t)
	for name := range newIAMEnv(t).inviteWriters() {
		t.Run(name, func(t *testing.T) {
			env := newIAMEnv(t)
			person := env.rowTwoPerson("u-race-b")
			second := env.policy("second", true)
			change := env.mustBegin()
			if _, err := change.Exec(lockPersonSQL, iamPersonLockSpace, writeOrgID+"/"+person); err != nil {
				t.Fatal(err)
			}
			if _, err := change.Exec(insertGrantSQL, writeOrgID, person, "", second, iam.ScopeAll); err != nil {
				t.Fatal(err)
			}
			invite := goRun(func() error { return env.inviteWriters()[name](person) })
			invite.settle(t, env.store)
			mustCommit(t, change)
			err := invite.result()
			if name == "AcceptPendingInvite" {
				wantRefusal(t, name, err, storage.ErrAlreadyOrgMember)
				if kept := attachmentsOf(t, env.store, writeOrgID, person); len(kept) != 3 || env.rowRole(person) != "" {
					t.Fatalf("the invite changed what the person holds: %v, row %q", kept, env.rowRole(person))
				}
				return
			}
			if err != nil {
				t.Fatalf("%s = %v", name, err)
			}
			wantAttachments(t, env.store, writeOrgID, person, mirrorOf(adminPolicy))
			env.assertQuiet(person)
		})
	}
}

// Whoever inserts a member row waits for a store change in flight, even one that then inserts nothing.
func TestInviteOfAMemberWaitsAndThenAnswersAlreadyAMember(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	person := env.member("u-race-c", domain.OrgRoleDeveloper)
	change := env.mustBegin()
	if _, err := change.Exec(lockPersonSQL, iamPersonLockSpace, writeOrgID+"/"+person); err != nil {
		t.Fatal(err)
	}
	invite := goRun(func() error { return env.inviteWriters()["AcceptPendingInvite"](person) })
	invite.settle(t, env.store)
	mustCommit(t, change)
	if err := invite.result(); !errors.Is(err, storage.ErrAlreadyOrgMember) {
		t.Fatalf("invite of a member = %v", err)
	}
}
