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

// Row moves run beside the reconcile and beside a delete of the person or of the org, or no delete. No
// statement deadlocks, and after every round the end state is one the rollback table allows: a
// deleted person or org leaves nothing behind, and a person who is still there passes checkRows and
// is not wider with the flag off.
func TestRowMoveAgainstReconcileAndDeletes(t *testing.T) {
	env := newIAMEnv(t)
	deleteBy := map[string]string{
		"user": `DELETE FROM users WHERE id = $1`,
		"org":  `DELETE FROM orgs WHERE id = $1`,
		"none": "",
	}
	var failures sync.Map
	record := func(err error) {
		if isDeadlock(err) {
			failures.Store(err.Error(), true)
		}
	}
	for kind, deleteSQL := range deleteBy {
		for round := range raceRounds {
			orgID, person, denier := env.seedRaceRound(kind, round)
			raceOnce(env, orgID, person, denier, deleteSQL, kind == "org", record)
			env.assertEndState(orgID, person, kind)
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

// seedRaceRound makes a person who is an Admin member of an org and a deny policy to move them with.
func (e *iamEnv) seedRaceRound(kind string, round int) (orgID, person, denier string) {
	e.t.Helper()
	orgID, person = fmt.Sprintf("org-%s-%d", kind, round), fmt.Sprintf("u-%s-%d", kind, round)
	if kind == "none" {
		orgID = writeOrgID
	} else {
		seedOrgWithOwner(e.t, e.store, orgID, e.owner)
	}
	addInvitee(e.t, e.store, person)
	if err := e.store.AddOrgMember(e.ctx(), &domain.OrgMember{OrgID: orgID, UserID: person, Role: domain.OrgRoleAdmin, AddedBy: person}); err != nil {
		e.t.Fatal(err)
	}
	created, err := e.store.CreatePolicy(e.ctx(), storage.PolicyDraft{OrgID: orgID, Name: "denier-" + person, Document: []byte(denyDocument), CreatedBy: e.owner})
	if err != nil {
		e.t.Fatal(err)
	}
	return orgID, person, created.ID
}

// assertEndState is what is left once a round's writers have all returned.
func (e *iamEnv) assertEndState(orgID, person, kind string) {
	e.t.Helper()
	if kind == "none" {
		e.assertQuiet(person)
		return
	}
	if left := attachmentsOf(e.t, e.store, orgID, person); len(left) != 0 {
		e.t.Fatalf("%s: %s left %v behind", kind, person, left)
	}
	if kind == "user" {
		if held := countRows(e.t, e.store, "org_members WHERE user_id = '"+person+"'"); held != 0 {
			e.t.Fatalf("a deleted user keeps %d member rows", held)
		}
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
		if deleteSQL == "" {
			return
		}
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
		person := env.member(fmt.Sprintf("u-del-%d", round), domain.OrgRoleViewer)
		policyID := env.policy(fmt.Sprintf("racer-%d", round), false)
		before := len(attachmentsOf(t, env.store, writeOrgID, person))
		var attachErr, deleteErr error
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			attachErr = env.attach(person, customOf(policyID), iam.ScopeAll)
		}()
		go func() {
			defer wg.Done()
			deleteErr = env.store.DeletePolicy(env.ctx(), env.policyChange(policyID))
		}()
		wg.Wait()
		held := len(attachmentsOf(t, env.store, writeOrgID, person)) - before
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
	var version int
	var document string
	if err := attach.QueryRow(lockPolicySQL, policyID, writeOrgID).Scan(&denies, &version, &document); err != nil {
		t.Fatal(err)
	}
	deleted := make(chan error, 1)
	go func() { deleted <- env.store.DeletePolicy(env.ctx(), env.policyChange(policyID)) }()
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
