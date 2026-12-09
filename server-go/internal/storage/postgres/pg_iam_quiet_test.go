//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const quietRounds = 8

// The store's attach and detach run beside accepted invites and today's role change and removal on the
// same people. At every quiet point, when all of a round's writers have returned, each person passes
// the row rules and flag off is not wider than flag on.
func TestAttachInviteAndMemberChangesLeaveNoOneWiderAtQuietPoints(t *testing.T) {
	env := newIAMEnv(t)
	people := []string{env.rowTwoPerson("u-q0"), env.rowTwoPerson("u-q1"), env.member("u-q2", domain.OrgRoleDeveloper), env.outsider("u-q3")}
	denier := env.policy("quiet-denier", true)
	run := &propertyRun{iamEnv: env}
	var deadlocks sync.Map
	for round := range quietRounds {
		var wg sync.WaitGroup
		for _, person := range people {
			for name, write := range quietWriters(env, denier, person, round) {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if err := write(); err != nil && !quietRefusal(err) {
						deadlocks.Store(fmt.Sprintf("%s %s: %v", name, person, err), true)
					}
				}()
			}
		}
		wg.Wait()
		for _, person := range people {
			run.checkRows(t, person)
			run.checkNotWider(t, person)
		}
		run.checkOwners(t)
	}
	deadlocks.Range(func(message, _ any) bool {
		t.Errorf("unexpected: %v", message)
		return true
	})
}

func quietWriters(env *iamEnv, denier, person string, round int) map[string]func() error {
	change := env.change(env.owner, person)
	hash := fmt.Sprintf("quiet-%s-%d", person, round)
	return map[string]func() error{
		"attach": func() error { return env.attachAs(env.owner, person, customOf(denier), iam.ScopeAll) },
		"detach": func() error {
			return env.store.DetachPolicy(env.ctx(), env.attachment(env.owner, person, customOf(denier), iam.ScopeAll))
		},
		"promote": func() error { return env.store.ChangePrincipalRole(env.ctx(), change, domain.OrgRoleAdmin) },
		"role":    func() error { return env.store.UpdateOrgMemberRole(env.ctx(), change, domain.OrgRoleViewer) },
		"remove":  func() error { return env.store.RemoveOrgMember(env.ctx(), change) },
		"accept": func() error {
			invite := &domain.PendingInvite{OrgID: writeOrgID, Email: hash + "@test.com", Role: domain.OrgRoleAdmin, InvitedBy: env.owner,
				TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}}
			if err := env.store.CreatePendingInvite(env.ctx(), invite); err != nil {
				return err
			}
			_, err := env.store.AcceptPendingInvite(env.ctx(), hash, person, time.Now())
			return err
		},
	}
}

// quietRefusal is an answer a writer is allowed to get when it loses a race; a deadlock or any other
// error is not.
func quietRefusal(err error) bool {
	return refusalOrNil(err) || errors.Is(err, storage.ErrAlreadyOrgMember) || errors.Is(err, storage.ErrMembershipRaced)
}
