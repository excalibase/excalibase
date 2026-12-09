//go:build integration

package postgres

import (
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

func (e *iamEnv) account(name string) string {
	e.t.Helper()
	return seedServiceAccount(e.t, e.store, writeOrgID, name)
}

func (e *iamEnv) accountChange(actor, account string, ref storage.PolicyRef, scope string) storage.ServiceAccountPolicyChange {
	return storage.ServiceAccountPolicyChange{OrgID: writeOrgID, ActorID: actor, ServiceAccountID: account, Policy: ref, Scope: scope}
}

func (e *iamEnv) attachAccount(account string, ref storage.PolicyRef, scope string) error {
	return e.store.AttachServiceAccountPolicy(e.ctx(), e.accountChange(e.owner, account, ref, scope))
}

func (e *iamEnv) mustAttachAccount(account string, ref storage.PolicyRef, scope string) {
	e.t.Helper()
	if err := e.attachAccount(account, ref, scope); err != nil {
		e.t.Fatalf("attach %v to %s: %v", ref, account, err)
	}
}

func (e *iamEnv) mustDetachAccount(account string, ref storage.PolicyRef, scope string) {
	e.t.Helper()
	if err := e.store.DetachServiceAccountPolicy(e.ctx(), e.accountChange(e.owner, account, ref, scope)); err != nil {
		e.t.Fatalf("detach %v from %s: %v", ref, account, err)
	}
}

// heldBy lists what the account holds as "policy:scope", sorted, read from the table.
func (e *iamEnv) heldBy(account string) []string {
	e.t.Helper()
	rows, err := e.store.db.Query(`SELECT COALESCE(managed_policy, custom_policy_id), scope FROM iam_service_account_attachments
		WHERE service_account_id = $1`, account)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var policy, scope string
		if err := rows.Scan(&policy, &scope); err != nil {
			e.t.Fatal(err)
		}
		held = append(held, policy+":"+scope)
	}
	sort.Strings(held)
	return held
}

func (e *iamEnv) wantHeld(account string, want ...string) {
	e.t.Helper()
	sort.Strings(want)
	if got := e.heldBy(account); strings.Join(got, ",") != strings.Join(want, ",") {
		e.t.Fatalf("%s holds %v, want %v", account, got, want)
	}
}

func TestServiceAccountAttachDetachList(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	custom := env.policy("deploys", false)
	env.mustAttachAccount(account, managedOf(viewerPolicy), iam.ScopeAll)
	env.mustAttachAccount(account, customOf(custom), projectScope)
	env.wantHeld(account, viewerPolicy+":*", custom+":"+projectScope)

	listed, err := env.store.ListServiceAccountPolicies(env.ctx(), writeOrgID, account)
	if err != nil || len(listed) != 2 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	if listed[0].Policy.Managed != viewerPolicy || listed[1].Policy.CustomID != custom || listed[1].Scope != projectScope || listed[1].Version != 1 || listed[1].CreatedAt.IsZero() {
		t.Fatalf("list = %+v", listed)
	}
	wantRefusal(t, "attach twice", env.attachAccount(account, customOf(custom), projectScope), storage.ErrAttachmentExists)
	env.mustDetachAccount(account, customOf(custom), projectScope)
	wantRefusal(t, "detach twice", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(env.owner, account, customOf(custom), projectScope)), storage.ErrAttachmentNotFound)
	env.wantHeld(account, viewerPolicy+":*")
	if got := attachmentsOf(t, env.store, writeOrgID, account); len(got) != 0 {
		t.Fatalf("a person's attachment appeared for the account: %v", got)
	}
}

func TestServiceAccountAttachRefusals(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	seedOrgWithOwner(t, env.store, "org-other", env.owner)
	foreign := seedServiceAccount(t, env.store, "org-other", "foreign")
	custom := env.policy("deploys", false)
	cases := map[string]struct {
		change storage.ServiceAccountPolicyChange
		want   error
	}{
		"an unknown managed policy":    {env.accountChange(env.owner, account, managedOf("RootAccess"), iam.ScopeAll), storage.ErrPolicyNotFound},
		"an unknown custom policy":     {env.accountChange(env.owner, account, customOf("pol-none"), iam.ScopeAll), storage.ErrPolicyNotFound},
		"both kinds of policy":         {env.accountChange(env.owner, account, storage.PolicyRef{Managed: viewerPolicy, CustomID: custom}, iam.ScopeAll), storage.ErrPolicyNotFound},
		"a scope that names no object": {env.accountChange(env.owner, account, customOf(custom), "db-1"), storage.ErrScopeInvalid},
		"an account of another org":    {env.accountChange(env.owner, foreign, customOf(custom), iam.ScopeAll), storage.ErrServiceAccountNotFound},
		"an account that is not there": {env.accountChange(env.owner, "sa-none", customOf(custom), iam.ScopeAll), storage.ErrServiceAccountNotFound},
		"an org that is not there":     {storage.ServiceAccountPolicyChange{OrgID: "org-none", ActorID: env.owner, ServiceAccountID: account, Policy: customOf(custom), Scope: iam.ScopeAll}, storage.ErrOrgNotFound},
		"a person in the account slot": {env.accountChange(env.owner, env.owner, customOf(custom), iam.ScopeAll), storage.ErrServiceAccountNotFound},
	}
	for name, one := range cases {
		wantRefusal(t, name, env.store.AttachServiceAccountPolicy(env.ctx(), one.change), one.want)
		if name == "an unknown custom policy" {
			continue // a detach names no policy to find: it is simply not attached
		}
		wantRefusal(t, "detach, "+name, env.store.DetachServiceAccountPolicy(env.ctx(), one.change), one.want)
	}
	if _, err := env.store.ListServiceAccountPolicies(env.ctx(), writeOrgID, foreign); err == nil {
		t.Fatal("the list answered for an account of another org")
	}
	env.wantHeld(account)
	env.wantHeld(foreign)
}

func TestServiceAccountHoldsAtMostTheLimitOfAttachments(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("greedy")
	for i := range storage.MaxAttachmentsPerPerson {
		env.mustAttachAccount(account, customOf(env.policy(fmt.Sprintf("p-%d", i), false)), iam.ScopeAll)
	}
	wantRefusal(t, "one too many", env.attachAccount(account, customOf(env.policy("p-over", false)), iam.ScopeAll), storage.ErrAttachmentLimit)
	wantRefusal(t, "a managed policy too", env.attachAccount(account, managedOf(viewerPolicy), iam.ScopeAll), storage.ErrAttachmentLimit)
}

// An account holds at most one org-wide managed role, like a person; a project-scoped one is separate.
func TestSecondOrgWideManagedPolicyReplacesTheFirstOnAnAccount(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("roles")
	env.mustAttachAccount(account, managedOf(viewerPolicy), iam.ScopeAll)
	env.mustAttachAccount(account, managedOf(developerPolicy), projectScope)
	env.mustAttachAccount(account, managedOf(adminPolicy), iam.ScopeAll)
	env.wantHeld(account, adminPolicy+":*", developerPolicy+":"+projectScope)
	wantRefusal(t, "the same role again", env.attachAccount(account, managedOf(adminPolicy), iam.ScopeAll), storage.ErrAttachmentExists)
	wantRefusal(t, "detach a role it does not hold", env.store.DetachServiceAccountPolicy(env.ctx(), env.accountChange(env.owner, account, managedOf(viewerPolicy), iam.ScopeAll)), storage.ErrAttachmentNotFound)
}

func TestServiceAccountGrantsAreLoadedLikeAPersons(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	custom := env.policy("deploys", false)
	env.mustAttachAccount(account, managedOf(viewerPolicy), iam.ScopeAll)
	env.mustAttachAccount(account, customOf(custom), "project/prj-a")
	cache := iam.NewCache(0)
	load := func(org, id string) []iam.Grant {
		t.Helper()
		grants, err := iam.LoadServiceAccountGrants(env.ctx(), env.store, cache, org, id)
		if err != nil {
			t.Fatalf("load grants of %s: %v", id, err)
		}
		return grants
	}
	grants := load(writeOrgID, account)
	if len(grants) != 2 || !iam.Decide(grants, authz.ProjectGet, "project/prj-a").Allowed || !iam.Decide(grants, authz.AppGet, "project/prj-a/app/x").Allowed {
		t.Fatalf("grants = %+v", grants)
	}
	if iam.Decide(grants, authz.OrgDelete, "org").Allowed {
		t.Fatal("the account may delete the org")
	}
	if got := load("org-other", account); len(got) != 0 {
		t.Fatalf("another org's id found %d grants", len(got))
	}
	if err := env.store.DisableServiceAccount(env.ctx(), writeOrgID, account, env.owner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := load(writeOrgID, account); len(got) != 0 {
		t.Fatalf("a disabled account has %d grants", len(got))
	}
	env.wantHeld(account, viewerPolicy+":*", custom+":project/prj-a")
	if err := env.store.DeleteServiceAccount(env.ctx(), writeOrgID, account); err != nil {
		t.Fatal(err)
	}
	if got := load(writeOrgID, account); len(got) != 0 {
		t.Fatalf("a deleted account has %d grants", len(got))
	}
}

// What an account holds is read on every call: an edit of its policy shows in the next load.
func TestServiceAccountGrantsFollowAPolicyEdit(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("deployer")
	custom := env.policy("deploys", false)
	env.mustAttachAccount(account, customOf(custom), iam.ScopeAll)
	cache := iam.NewCache(0)
	grants, err := iam.LoadServiceAccountGrants(env.ctx(), env.store, cache, writeOrgID, account)
	if err != nil || iam.Decide(grants, authz.AppList, "project/prj-a/app/x").Allowed {
		t.Fatalf("before the edit: %v %v", grants, err)
	}
	const wider = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","app:List"],"resources":["*"]}]}`
	if _, err := env.store.EditPolicy(env.ctx(), env.policyChange(custom), []byte(wider)); err != nil {
		t.Fatal(err)
	}
	if grants, err = iam.LoadServiceAccountGrants(env.ctx(), env.store, cache, writeOrgID, account); err != nil || !iam.Decide(grants, authz.AppList, "project/prj-a/app/x").Allowed {
		t.Fatalf("after the edit: %v %v", grants, err)
	}
}

// An account is not a person: it has no member row, no mirror, is no rowless principal, and a person's write
// does not find it.
func TestServiceAccountIsNeverAMember(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("holder")
	env.mustAttachAccount(account, managedOf(adminPolicy), iam.ScopeAll)
	if got := countRows(t, env.store, "org_members WHERE user_id = '"+account+"'"); got != 0 {
		t.Fatalf("the account has %d member rows", got)
	}
	rowless, err := env.store.ListRowlessPrincipals(env.ctx(), writeOrgID)
	if err != nil || len(rowless) != 0 {
		t.Fatalf("rowless = %+v, %v", rowless, err)
	}
	members, err := env.store.ListOrgMembers(env.ctx(), writeOrgID)
	if err != nil || len(members) != 1 {
		t.Fatalf("members = %d, %v", len(members), err)
	}
	wantRefusal(t, "attach to a person's slot", env.attach(account, managedOf(viewerPolicy), iam.ScopeAll), storage.ErrUserNotFound)
	wantRefusal(t, "role change", env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, account), domain.OrgRoleViewer), storage.ErrUserNotFound)
}

// Owner-level access held by an account is not an Owner: the last real Owner stays the last one.
func TestServiceAccountWithOwnerAccessIsNotTheLastOwner(t *testing.T) {
	env := newIAMEnv(t)
	account := env.account("almighty")
	env.mustAttachAccount(account, managedOf(ownerPolicy), iam.ScopeAll)
	wantRefusal(t, "demote the only owner", env.store.ChangePrincipalRole(env.ctx(), env.change(env.owner, env.owner), domain.OrgRoleAdmin), storage.ErrLastOwner)
	wantRefusal(t, "remove the only owner", env.store.RemovePrincipal(env.ctx(), env.change(env.owner, env.owner)), storage.ErrLastOwner)
	if got := env.rowRole(env.owner); got != domain.OrgRoleOwner {
		t.Fatalf("the owner's row is %q", got)
	}
}
