//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	rowMoveSetting = `current_setting('excalibase.iam_row_move', true)`
	snapshotSQL    = `SELECT COALESCE((SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2), '') || '|' ||
		COALESCE((SELECT string_agg(source || ':' || COALESCE(managed_policy, custom_policy_id), ',' ORDER BY source, COALESCE(managed_policy, custom_policy_id))
			FROM iam_attachments WHERE org_id = $1 AND user_id = $2), '')`
	moveRounds = 30
)

// A reader looking at the person while they move between row 1 and row 2 sees one of the two whole
// states, never the row without the attachments or the other way round.
func TestRowMoveIsOneTransaction(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-flip", domain.OrgRoleDeveloper)
	denier := env.policy("denier", true)
	row1 := domain.OrgRoleDeveloper + "|mirror:" + developerPolicy
	row2 := "|iam:" + developerPolicy + ",iam:" + denier

	var stop atomic.Bool
	var seen sync.Map
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for !stop.Load() {
			var state string
			if err := env.store.db.QueryRow(snapshotSQL, writeOrgID, person).Scan(&state); err != nil {
				t.Error(err)
				return
			}
			seen.Store(state, true)
		}
	}()
	for range moveRounds {
		env.mustAttach(person, customOf(denier), iam.ScopeAll)
		env.mustDetach(person, customOf(denier), iam.ScopeAll)
	}
	stop.Store(true)
	wg.Wait()
	seen.Range(func(state, _ any) bool {
		if state != row1 && state != row2 {
			t.Errorf("a reader saw %q, neither %q nor %q", state, row1, row2)
		}
		return true
	})
}

// A failed move leaves the person as they were.
func TestFailedRowMoveChangesNothing(t *testing.T) {
	env := newIAMEnv(t)
	person := env.member("u-stay", domain.OrgRoleDeveloper)
	env.mustAttach(person, customOf(env.policy("extra", false)), projectScope)
	before := attachmentsOf(t, env.store, writeOrgID, person)
	err := env.attach(person, customOf("pol-ghost"), iam.ScopeAll)
	if !errors.Is(err, storage.ErrPolicyNotFound) {
		t.Fatalf("attach of a policy that is not there = %v", err)
	}
	if got := attachmentsOf(t, env.store, writeOrgID, person); strings.Join(got, ",") != strings.Join(before, ",") || env.rowRole(person) != domain.OrgRoleDeveloper {
		t.Fatalf("after a failed attach: %v, row %q", got, env.rowRole(person))
	}
}

// The marker is SET LOCAL: on a pooled connection that is reused, a plain member insert clears the
// leftovers again, as the trigger always did.
func TestRowMoveMarkerDoesNotOutliveItsTransaction(t *testing.T) {
	env := newIAMEnv(t)
	env.store.db.SetMaxOpenConns(1)
	person := env.member("u-marker", domain.OrgRoleAdmin)
	denier := env.policy("denier", true)
	env.mustAttach(person, customOf(denier), iam.ScopeAll)
	env.mustDetach(person, customOf(denier), iam.ScopeAll)
	assertMarkerOff(t, env)

	env.mustAttach(person, customOf(denier), iam.ScopeAll)
	mustExec(t, env.store, `INSERT INTO org_members (org_id, user_id, role) VALUES ($1, $2, 'viewer')`, writeOrgID, person)
	wantAttachments(t, env.store, writeOrgID, person, mirrorOf(viewerPolicy))

	tx, err := env.store.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(rowMoveOnSQL); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	assertMarkerOff(t, env)
}

func assertMarkerOff(t *testing.T, env *iamEnv) {
	t.Helper()
	var setting *string
	if err := env.store.db.QueryRow(`SELECT ` + rowMoveSetting).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if setting != nil && *setting == "on" {
		t.Fatal("the row-move marker is still on after its transaction")
	}
}

// The down file puts back the function of the migration before it.
func TestRowMoveMarkerMigrationDownRestoresTheOldFunction(t *testing.T) {
	env := newIAMEnv(t)
	source := func() string {
		var body string
		if err := env.store.db.QueryRow(`SELECT prosrc FROM pg_proc WHERE proname = 'iam_mirror_org_member'`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		return body
	}
	lockTriggers := func() int {
		return countRows(t, env.store, "pg_trigger WHERE tgname = 'org_members_iam_lock'")
	}
	if !strings.Contains(source(), "iam_row_move") || lockTriggers() != 1 {
		t.Fatal("the trigger function does not read the marker, or the member lock is missing")
	}
	if err := env.store.migrateTo(iamMigration); err != nil {
		t.Fatal(err)
	}
	if lockTriggers() != 0 {
		t.Fatal("down left the member lock trigger")
	}
	if strings.Contains(source(), "iam_row_move") {
		t.Fatal("down left the marker in the function")
	}
}

func TestDenyOnAccountableOrLastOwnerIsRefused(t *testing.T) {
	env := newIAMEnv(t)
	denier := env.policy("denier", true)
	if err := env.attach(env.owner, customOf(denier), iam.ScopeAll); !errors.Is(err, storage.ErrLastOwner) && !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a deny on the only owner = %v", err)
	}
	second := env.member("u-second", domain.OrgRoleOwner)
	if err := env.attach(env.owner, customOf(denier), iam.ScopeAll); !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a deny on the accountable owner = %v", err)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(second, env.owner), domain.OrgRoleAdmin); !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a demotion of the accountable owner = %v", err)
	}
	if err := env.store.RemovePrincipal(env.ctx(), env.change(second, env.owner)); !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a removal of the accountable owner = %v", err)
	}
	if err := env.store.DetachPolicy(env.ctx(), env.attachment(second, env.owner, managedOf(ownerPolicy), iam.ScopeAll)); !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a detach of the accountable owner's role = %v", err)
	}

	// With another accountable owner the second one is an ordinary owner: a deny is allowed while one stays.
	mustExec(t, env.store, `UPDATE orgs SET owner_id = $1 WHERE id = $2`, second, writeOrgID)
	if err := env.attach(second, customOf(denier), iam.ScopeAll); !errors.Is(err, storage.ErrAccountableOwner) {
		t.Fatalf("a deny on the new accountable owner = %v", err)
	}
	if err := env.attach(env.owner, customOf(denier), iam.ScopeAll); err != nil {
		t.Fatalf("a deny on a spare owner = %v", err)
	}
	admin := env.member("u-admin", domain.OrgRoleAdmin)
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(admin, env.owner), domain.OrgRoleViewer); !errors.Is(err, storage.ErrOwnerOnly) {
		t.Fatalf("an admin acting on an owner = %v", err)
	}
	if err := env.store.ChangePrincipalRole(env.ctx(), env.change(admin, "u-admin"), domain.OrgRoleOwner); !errors.Is(err, storage.ErrOwnerOnly) {
		t.Fatalf("an admin making an owner = %v", err)
	}
}

func TestEveryOrgKeepsARowOneOwner(t *testing.T) {
	store, _ := setupOrgTest(t)
	ctx := context.Background()
	addInvitee(t, store, "u-acc")
	denier := ""
	for round := range 20 {
		orgID, first, second := fmt.Sprintf("org-o%d", round), fmt.Sprintf("u-a%d", round), fmt.Sprintf("u-b%d", round)
		addInvitee(t, store, first)
		addInvitee(t, store, second)
		seedOrgWithOwner(t, store, orgID, first)
		mustExec(t, store, `UPDATE orgs SET owner_id = 'u-acc' WHERE id = $1`, orgID)
		if err := store.AddOrgMember(ctx, &domain.OrgMember{OrgID: orgID, UserID: second, Role: domain.OrgRoleOwner, AddedBy: second}); err != nil {
			t.Fatal(err)
		}
		created, err := store.CreatePolicy(ctx, storage.PolicyDraft{OrgID: orgID, Name: "denier", Document: []byte(denyDocument), CreatedBy: first})
		if err != nil {
			t.Fatal(err)
		}
		denier = created.ID
		pair := func(actor, user string) storage.MemberChange {
			return storage.MemberChange{OrgID: orgID, ActorID: actor, UserID: user}
		}
		demote := func(actor, user string) func() error {
			return func() error { return store.ChangePrincipalRole(ctx, pair(actor, user), domain.OrgRoleViewer) }
		}
		attempts := []func() error{
			demote(first, second), demote(second, first), demote(first, first), demote(second, second),
			func() error { return store.RemovePrincipal(ctx, pair(first, second)) },
			func() error {
				return store.AttachPolicy(ctx, storage.AttachmentChange{MemberChange: pair(second, first), Policy: customOf(denier), Scope: iam.ScopeAll})
			},
		}
		var wg sync.WaitGroup
		for _, attempt := range attempts {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := attempt(); err != nil && !errors.Is(err, storage.ErrLastOwner) && !errors.Is(err, storage.ErrOwnerOnly) && !errors.Is(err, storage.ErrOrgMemberNotFound) && !errors.Is(err, storage.ErrActorNotAllowed) {
					t.Errorf("round %d: %v", round, err)
				}
			}()
		}
		wg.Wait()
		if got := countRows(t, store, "org_members WHERE org_id = '"+orgID+"' AND role = 'owner'"); got < 1 {
			t.Fatalf("round %d left the org with %d row-1 owners", round, got)
		}
	}
}
