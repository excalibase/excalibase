//go:build integration

package postgres

import (
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// attachInFlight is an attach to the account that has taken its locks and written, and has not committed.
func (e *iamEnv) attachInFlight(account, managed, custom string) *sql.Tx {
	e.t.Helper()
	tx := e.mustBegin()
	scope := changeScope{orgID: writeOrgID, actorID: e.owner, orgLockSQL: lockOrgSQL, accountID: account}
	if _, err := lockForChange(e.ctx(), tx, scope); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(insertAccountGrantSQL, writeOrgID, account, managed, custom, iam.ScopeAll); err != nil {
		e.t.Fatal(err)
	}
	return tx
}

// The delete of the account commits first: the attach, which waited for it, finds no account.
func TestAttachWaitsForAnAccountDeleteInFlight(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	account := env.account("doomed")
	deletion := env.mustBegin()
	if _, err := deletion.Exec(deleteServiceAccountSQL, account, writeOrgID); err != nil {
		t.Fatal(err)
	}
	attach := goRun(func() error { return env.attachAccount(account, managedOf(viewerPolicy), iam.ScopeAll) })
	attach.settle(t, env.store)
	mustCommit(t, deletion)
	wantRefusal(t, "attach after the delete", attach.result(), storage.ErrServiceAccountNotFound)
	if got := countRows(t, env.store, "iam_service_account_attachments"); got != 0 {
		t.Fatalf("%d attachments of a deleted account", got)
	}
}

// An attach that holds the account makes the delete wait; the delete then takes the new attachment with it.
func TestAccountDeleteWaitsForAnAttachInFlight(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	account := env.account("doomed")
	attach := env.attachInFlight(account, viewerPolicy, "")
	deletion := goRun(func() error { return env.store.DeleteServiceAccount(env.ctx(), writeOrgID, account) })
	deletion.settle(t, env.store)
	mustCommit(t, attach)
	if err := deletion.result(); err != nil {
		t.Fatalf("delete after the attach: %v", err)
	}
	if got := countRows(t, env.store, "iam_service_account_attachments"); got != 0 {
		t.Fatalf("%d attachments of a deleted account", got)
	}
}

// Attach and delete of the account at once, many times: the attach is either refused as not found or its
// attachment goes with the account; nothing is left behind and nothing fails with a database error.
func TestServiceAccountAttachAgainstItsDelete(t *testing.T) {
	env := newIAMEnv(t)
	for round := range 25 {
		account := env.account(fmt.Sprintf("racer-%d", round))
		var attachErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); attachErr = env.attachAccount(account, managedOf(viewerPolicy), iam.ScopeAll) }()
		go func() { defer wg.Done(); deleteErr = env.store.DeleteServiceAccount(env.ctx(), writeOrgID, account) }()
		wg.Wait()
		if deleteErr != nil || (attachErr != nil && !errors.Is(attachErr, storage.ErrServiceAccountNotFound)) {
			t.Fatalf("round %d: attach = %v, delete = %v", round, attachErr, deleteErr)
		}
		if got := countRows(t, env.store, "iam_service_account_attachments WHERE service_account_id = '"+account+"'"); got != 0 {
			t.Fatalf("round %d: %d attachments of a deleted account", round, got)
		}
	}
}

// The Owner's attach of OwnerAccess is open when an Admin edits a policy the account holds: the edit waits
// for it and then refuses, because the account now reaches owner level.
func TestPolicyEditWaitsForAnAttachToAHolderInFlight(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	account := env.account("holder")
	shared := env.policy("shared", false)
	env.mustAttachAccount(account, customOf(shared), iam.ScopeAll)
	attach := env.attachInFlight(account, ownerPolicy, "")
	edit := goRun(func() error {
		_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: shared}, []byte(denyFreeDocument))
		return err
	})
	edit.settle(t, env.store)
	mustCommit(t, attach)
	wantRefusal(t, "the admin's edit", edit.result(), storage.ErrOwnerOnly)
}

const denyFreeDocument = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","app:List"],"resources":["*"]}]}`

// A policy delete waits for an attach to an account that already holds the policy and then refuses it.
func TestPolicyDeleteWaitsForAnAccountAttachInFlight(t *testing.T) {
	ownServer(t)
	env := newIAMEnv(t)
	account := env.account("holder")
	held := env.policy("held", true)
	attach := env.attachInFlight(account, "", held)
	deletion := goRun(func() error { return env.store.DeletePolicy(env.ctx(), env.policyChange(held)) })
	deletion.settle(t, env.store)
	mustCommit(t, attach)
	wantRefusal(t, "delete after the attach", deletion.result(), storage.ErrPolicyAttached)
}

// Many attaches to one account at once: the limit holds, and the rest are refused for it.
func TestServiceAccountLimitHoldsUnderConcurrentAttaches(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("crowded")
	policies := make([]string, storage.MaxAttachmentsPerPerson+4)
	for i := range policies {
		policies[i] = env.policy(fmt.Sprintf("p-%d", i), false)
	}
	results := make([]error, len(policies))
	var wg sync.WaitGroup
	for i := range policies {
		wg.Add(1)
		go func() { defer wg.Done(); results[i] = env.attachAccount(account, customOf(policies[i]), iam.ScopeAll) }()
	}
	wg.Wait()
	attached := 0
	for _, err := range results {
		switch {
		case err == nil:
			attached++
		case !errors.Is(err, storage.ErrAttachmentLimit):
			t.Fatalf("an attach failed with %v", err)
		}
	}
	if held := len(env.heldBy(account)); attached != storage.MaxAttachmentsPerPerson || held != storage.MaxAttachmentsPerPerson {
		t.Fatalf("%d attaches succeeded and %d attachments are held, want %d", attached, held, storage.MaxAttachmentsPerPerson)
	}
}

// Attach, detach, edit, policy delete, account delete and a person's attach all at once: no statement deadlocks.
func TestServiceAccountWritesDoNotDeadlock(t *testing.T) {
	env := newIAMEnv(t)
	admin := env.member("u-adm", domain.OrgRoleAdmin)
	person := env.member("u-dev", domain.OrgRoleDeveloper)
	var deadlocks sync.Map
	record := func(err error) {
		if isDeadlock(err) {
			deadlocks.Store(err.Error(), true)
		}
	}
	for round := range 15 {
		account := env.account(fmt.Sprintf("mix-%d", round))
		shared, other := env.policy(fmt.Sprintf("shared-%d", round), false), env.policy(fmt.Sprintf("other-%d", round), true)
		var wg sync.WaitGroup
		run := func(call func()) { wg.Add(1); go func() { defer wg.Done(); call() }() }
		run(func() {
			for range 3 {
				record(env.attachAccount(account, customOf(shared), iam.ScopeAll))
				record(env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(env.owner, account, customOf(shared), iam.ScopeAll)))
			}
		})
		run(func() { record(env.attachAccount(account, customOf(other), projectScope)) })
		run(func() {
			_, err := env.store.EditPolicy(env.ctx(), storage.PolicyChange{OrgID: writeOrgID, ActorID: admin, PolicyID: shared}, []byte(denyFreeDocument))
			record(err)
		})
		run(func() { record(env.store.DeletePolicy(env.ctx(), env.policyChange(shared))) })
		run(func() {
			record(env.attach(person, customOf(shared), iam.ScopeAll))
			record(env.detachQuiet(person, shared))
		})
		run(func() { record(env.store.DeleteServiceAccount(env.ctx(), writeOrgID, account)) })
		wg.Wait()
	}
	deadlocks.Range(func(message, _ any) bool {
		t.Errorf("deadlock: %v", message)
		return true
	})
}

func (e *iamEnv) detachQuiet(person, policy string) error {
	return e.store.DetachPolicy(e.ctx(), e.attachment(e.owner, person, customOf(policy), iam.ScopeAll))
}

// A policy delete racing an attach to an account either wins and the attach finds no policy, or loses and is
// refused. An attach that answered success is never wiped.
func TestPolicyDeleteNeverDropsAServiceAccountAttachmentInFlight(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("racer")
	for round := range 40 {
		policyID := env.policy(fmt.Sprintf("racer-%d", round), true)
		var attachErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); attachErr = env.attachAccount(account, customOf(policyID), iam.ScopeAll) }()
		go func() { defer wg.Done(); deleteErr = env.store.DeletePolicy(env.ctx(), env.policyChange(policyID)) }()
		wg.Wait()
		held := len(env.heldBy(account))
		switch {
		case attachErr == nil && (!errors.Is(deleteErr, storage.ErrPolicyAttached) || held != 1):
			t.Fatalf("round %d: attached, yet delete = %v and %d attachments are held", round, deleteErr, held)
		case attachErr != nil && (!errors.Is(attachErr, storage.ErrPolicyNotFound) || deleteErr != nil || held != 0):
			t.Fatalf("round %d: attach = %v, delete = %v, held %d", round, attachErr, deleteErr, held)
		}
		if attachErr == nil {
			env.mustDetachAccount(account, customOf(policyID), iam.ScopeAll)
		}
	}
}
