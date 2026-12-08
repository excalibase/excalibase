//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const raceRounds = 12

// Row moves run beside the reconcile and beside a delete of the person or of the org. No statement
// deadlocks, and what is left after the dust settles is a state the rollback table allows.
func TestRowMoveAgainstReconcileAndDeletes(t *testing.T) {
	env := newIAMEnv(t)
	deleteBy := map[string]string{
		"user": `DELETE FROM users WHERE id = $1`,
		"org":  `DELETE FROM orgs WHERE id = $1`,
	}
	var failures sync.Map
	record := func(err error) {
		if isDeadlock(err) {
			failures.Store(err.Error(), true)
		}
	}
	for kind, deleteSQL := range deleteBy {
		for round := range raceRounds {
			orgID, person := fmt.Sprintf("org-%s-%d", kind, round), fmt.Sprintf("u-%s-%d", kind, round)
			addInvitee(t, env.store, person)
			seedOrgWithOwner(t, env.store, orgID, env.owner)
			if err := env.store.AddOrgMember(env.ctx(), &domain.OrgMember{OrgID: orgID, UserID: person, Role: domain.OrgRoleAdmin}); err != nil {
				t.Fatal(err)
			}
			created, err := env.store.CreatePolicy(env.ctx(), storage.PolicyDraft{OrgID: orgID, Name: "denier", Document: []byte(denyDocument)})
			if err != nil {
				t.Fatal(err)
			}
			raceOnce(env, orgID, person, created.ID, deleteSQL, kind == "org", record)
		}
	}
	failures.Range(func(message, _ any) bool {
		t.Errorf("deadlock: %v", message)
		return true
	})
	if _, err := env.store.ReconcileIAMMirror(env.ctx()); err != nil {
		t.Fatal(err)
	}
}

func raceOnce(env *iamEnv, orgID, person, denier, deleteSQL string, deletesOrg bool, record func(error)) {
	var wg sync.WaitGroup
	moves := func() {
		defer wg.Done()
		for range 6 {
			change := storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: orgID, ActorID: env.owner, UserID: person}, Policy: customOf(denier), Scope: iam.ScopeAll}
			record(env.store.AttachPolicy(env.ctx(), change))
			record(env.store.DetachPolicy(env.ctx(), change))
		}
	}
	reconciles := func() {
		defer wg.Done()
		ctx, cancel := context.WithTimeout(env.ctx(), time.Second)
		defer cancel()
		for range 4 {
			if _, err := env.store.ReconcileIAMMirror(ctx); err != nil && !errors.Is(err, storage.ErrOrgNotFound) {
				record(err)
			}
		}
	}
	deletes := func() {
		defer wg.Done()
		time.Sleep(3 * time.Millisecond)
		target := person
		if deletesOrg {
			target = orgID
		}
		_, err := env.store.db.Exec(deleteSQL, target)
		record(err)
	}
	wg.Add(3)
	go moves()
	go reconciles()
	go deletes()
	wg.Wait()
}

// A delete racing an attach either wins and the attach finds no policy, or loses and is refused. An attach
// that answered success is never wiped by the delete's cascade.
func TestPolicyDeleteNeverDropsAnAttachmentInFlight(t *testing.T) {
	env := newIAMEnv(t)
	for round := range 25 {
		person := env.outsider(fmt.Sprintf("u-del-%d", round))
		policyID := env.policy(fmt.Sprintf("racer-%d", round), true)
		var attachErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			attachErr = env.attach(person, customOf(policyID), iam.ScopeAll)
		}()
		go func() {
			defer wg.Done()
			deleteErr = env.store.DeletePolicy(env.ctx(), writeOrgID, policyID)
		}()
		wg.Wait()
		held := len(attachmentsOf(t, env.store, writeOrgID, person))
		switch {
		case attachErr == nil && (!errors.Is(deleteErr, storage.ErrPolicyAttached) || held != 1):
			t.Fatalf("round %d: attached, yet delete = %v and %d attachments are held", round, deleteErr, held)
		case attachErr != nil && (!errors.Is(attachErr, storage.ErrPolicyNotFound) || deleteErr != nil || held != 0):
			t.Fatalf("round %d: attach = %v, delete = %v, held %d", round, attachErr, deleteErr, held)
		}
	}
}

// A delete waits for an attach that already holds the policy, then sees its attachment and refuses.
func TestPolicyDeleteWaitsForAnAttachInFlight(t *testing.T) {
	env := newIAMEnv(t)
	person := env.outsider("u-inflight")
	policyID := env.policy("held", true)
	attach, err := env.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = attach.Rollback() }()
	var denies bool
	if err := attach.QueryRow(lockPolicySQL, policyID, writeOrgID).Scan(&denies); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- env.store.DeletePolicy(env.ctx(), writeOrgID, policyID) }()
	select {
	case err := <-deleted:
		t.Fatalf("the delete did not wait for the attach: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := attach.Exec(insertGrantSQL, writeOrgID, person, "", policyID, iam.ScopeAll); err != nil {
		t.Fatal(err)
	}
	if err := attach.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-deleted; !errors.Is(err, storage.ErrPolicyAttached) {
		t.Fatalf("delete after the attach = %v", err)
	}
}
