//go:build integration

package postgres

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	propertySteps = 160
	denyingFrom   = 2
	seedVariable  = "IAM_PROPERTY_SEED"
)

var propertyResources = []string{"org", "project/prj-a", "project/prj-a/app/x", "project/prj-b/app/x"}

// propertyRun is one random walk over the writers, with the trace kept for the failure message.
type propertyRun struct {
	*iamEnv
	rng      *rand.Rand
	people   []string
	policies []string
	trace    []string
	stepErr  error
}

// The flag-off server reads org_members.role alone; the flag-on server reads the attachments.
// After every step the first must allow nothing the second would refuse, and the owner rules hold.
func TestFlagOffIsNeverWider(t *testing.T) {
	seed := uint64(time.Now().UnixNano())
	if fixed, err := strconv.ParseUint(os.Getenv(seedVariable), 10, 64); err == nil {
		seed = fixed
	}
	t.Logf("seed %d (set %s to replay)", seed, seedVariable)
	run := &propertyRun{iamEnv: newIAMEnv(t), rng: rand.New(rand.NewPCG(seed, seed))}
	run.people = []string{run.owner, run.member("u-bob", domain.OrgRoleOwner)}
	for i, role := range []string{domain.OrgRoleAdmin, domain.OrgRoleDeveloper, domain.OrgRoleViewer} {
		run.people = append(run.people, run.member(fmt.Sprintf("u-p%d", i), role))
	}
	run.people = append(run.people, run.outsider("u-out"))
	for i, denies := range []bool{false, false, true, true} {
		run.policies = append(run.policies, run.policy(fmt.Sprintf("pol%d", i), denies))
	}
	applied := 0
	for step := range propertySteps {
		run.trace = append(run.trace, run.randomStep(step))
		if !refusalOrNil(run.stepErr) {
			t.Errorf("unexpected error: %s", run.trace[len(run.trace)-1])
		}
		run.check(t)
		if run.stepErr == nil {
			applied++
		}
		if t.Failed() {
			t.Fatalf("seed %d, trace:\n%s", seed, strings.Join(run.trace, "\n"))
		}
	}
	t.Logf("%d of %d steps changed something", applied, propertySteps)
}

// deleteAndReplacePolicy deletes a policy; a policy that went is replaced by one of the same kind.
func (r *propertyRun) deleteAndReplacePolicy() (string, error) {
	index := r.rng.IntN(len(r.policies))
	err := r.store.DeletePolicy(r.ctx(), r.policyChange(r.policies[index]))
	what := "delete " + r.policies[index]
	if err == nil {
		r.policies[index] = r.policy(fmt.Sprintf("again-%d-%d", index, len(r.trace)), index >= denyingFrom)
	}
	return what, err
}

func (r *propertyRun) pick(list []string) string { return list[r.rng.IntN(len(list))] }

func (r *propertyRun) randomRef() (storage.PolicyRef, string) {
	scope := r.pick([]string{iam.ScopeAll, iam.ScopeAll, projectScope})
	if r.rng.IntN(2) == 0 {
		return managedOf(r.pick([]string{viewerPolicy, developerPolicy, adminPolicy, ownerPolicy})), scope
	}
	return customOf(r.pick(r.policies)), scope
}

func (r *propertyRun) randomStep(step int) string {
	person, actor := r.pick(r.people), r.pick(r.people[:2])
	if r.rng.IntN(8) == 0 {
		actor = r.pick(r.people)
	}
	var err error
	var what string
	switch r.rng.IntN(10) {
	case 0, 1, 2:
		ref, scope := r.randomRef()
		what = fmt.Sprintf("attach %v %s to %s by %s", ref, scope, person, actor)
		err = r.store.AttachPolicy(r.ctx(), r.attachment(actor, person, ref, scope))
	case 3, 4:
		ref, scope := r.randomRef()
		what = fmt.Sprintf("detach %v %s from %s by %s", ref, scope, person, actor)
		err = r.store.DetachPolicy(r.ctx(), r.attachment(actor, person, ref, scope))
	case 5:
		id, document := r.pick(r.policies), r.pick([]string{allowDocument, denyDocument})
		what = "edit " + id
		_, err = r.store.EditPolicy(r.ctx(), r.policyChange(id), []byte(document))
	case 6:
		what = fmt.Sprintf("role %s of %s by %s", "random", person, actor)
		err = r.store.ChangePrincipalRole(r.ctx(), r.change(actor, person), r.pick(orgRoles))
	case 7:
		what = fmt.Sprintf("remove %s by %s", person, actor)
		err = r.store.RemovePrincipal(r.ctx(), r.change(actor, person))
	case 8:
		what, err = r.deleteAndReplacePolicy()
	default:
		what = fmt.Sprintf("invite and accept %s", person)
		err = r.inviteAndAccept(step, person)
	}
	r.stepErr = err
	return fmt.Sprintf("%d: %s -> %v", step, what, err)
}

// inviteAndAccept is what the previous binary does for anyone, row 2 and row 3 people included.
func (r *propertyRun) inviteAndAccept(step int, person string) error {
	hash := fmt.Sprintf("hash-%d", step)
	invite := &domain.PendingInvite{OrgID: writeOrgID, Email: hash + "@test.com", Role: r.pick(orgRoles), InvitedBy: r.owner,
		TokenHash: hash, ExpiresAt: &domain.FlexTime{Time: time.Now().Add(time.Hour)}}
	if err := r.store.CreatePendingInvite(r.ctx(), invite); err != nil {
		return err
	}
	_, err := r.store.AcceptPendingInvite(r.ctx(), hash, person, time.Now())
	if errors.Is(err, storage.ErrAlreadyOrgMember) {
		return nil
	}
	return err
}

var refusals = []error{storage.ErrLastOwner, storage.ErrOwnerOnly, storage.ErrAccountableOwner, storage.ErrOrgMemberNotFound,
	storage.ErrAttachmentExists, storage.ErrAttachmentNotFound, storage.ErrAttachmentLimit, storage.ErrPolicyDenyFlagChanged, storage.ErrPolicyAttached, storage.ErrActorNotAllowed,
	storage.ErrBeyondActor, storage.ErrDenyOwnRemoval}

func refusalOrNil(err error) bool {
	for _, known := range refusals {
		if errors.Is(err, known) {
			return true
		}
	}
	return err == nil
}

func (r *propertyRun) check(t *testing.T) {
	t.Helper()
	for _, person := range r.people {
		r.checkNotWider(t, person)
		r.checkRows(t, person)
	}
	r.checkOwners(t)
}

func (r *propertyRun) checkNotWider(t *testing.T, person string) {
	t.Helper()
	role := r.rowRole(person)
	grants := r.grantsOf(person)
	for _, action := range authz.All() {
		if !routepolicy.RoleHolds(role, action) {
			continue
		}
		for _, resource := range propertyResources {
			if !iam.Decide(grants, action, resource).Allowed {
				t.Errorf("%s: flag off allows %s on %s as %q, flag on refuses", person, action, resource, role)
				return
			}
		}
	}
}

// grantsOf is the person's access as the engine reads it from the attachments.
func (r *propertyRun) grantsOf(person string) []iam.Grant {
	rows, err := r.store.db.Query(`SELECT COALESCE(a.managed_policy, ''), COALESCE(a.custom_policy_id, ''), a.scope, COALESCE(p.document::text, ''), COALESCE(p.version, 0)
		FROM iam_attachments a LEFT JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
		WHERE a.org_id = $1 AND a.user_id = $2`, writeOrgID, person)
	if err != nil {
		r.t.Fatal(err)
	}
	defer rows.Close()
	var grants []iam.Grant
	for rows.Next() {
		var managed, custom, scope, document string
		var version int
		if err := rows.Scan(&managed, &custom, &scope, &document, &version); err != nil {
			r.t.Fatal(err)
		}
		policy, err := r.policyOf(managed, custom, document, version)
		if err != nil {
			r.t.Fatal(err)
		}
		grants = append(grants, iam.Grant{Policy: policy, Scope: scope})
	}
	return grants
}

func (r *propertyRun) policyOf(managed, custom, document string, version int) (*iam.Policy, error) {
	if managed != "" {
		policy, _ := iam.ManagedForRole(roleOfManaged(managed))
		return policy, nil
	}
	parsed, err := iam.ParseDocument([]byte(document))
	if err != nil {
		return nil, err
	}
	return iam.Compile(custom, version, parsed)
}

// checkRows is the rollback table: a row means one mirror, a role and no deny; no row means no mirror
// and at most one org-wide managed attachment.
func (r *propertyRun) checkRows(t *testing.T, person string) {
	t.Helper()
	rows := attachmentsOf(t, r.store, writeOrgID, person)
	mirrors, orgWide, denies := 0, 0, countRows(t, r.store, `iam_attachments a JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
		WHERE p.has_deny AND a.org_id = '`+writeOrgID+`' AND a.user_id = '`+person+`'`)
	for _, row := range rows {
		if strings.HasPrefix(row, mirrorSource+":") {
			mirrors++
		} else if strings.HasSuffix(row, "Access:*") {
			orgWide++
		}
	}
	hasRow := r.rowRole(person) != ""
	switch {
	case hasRow && (mirrors != 1 || orgWide != 0 || denies != 0):
		t.Errorf("%s keeps a row with %v (%d denies)", person, rows, denies)
	case !hasRow && (mirrors != 0 || orgWide > 1):
		t.Errorf("%s has no row but holds %v", person, rows)
	}
}

// checkOwners holds because this walk never calls today's member handlers, which may demote the accountable
// owner while a second owner exists (TestDemotedAccountableOwnerCanBePutRight).
func (r *propertyRun) checkOwners(t *testing.T) {
	t.Helper()
	if got := countRows(t, r.store, "org_members WHERE org_id = '"+writeOrgID+"' AND role = 'owner'"); got < 1 {
		t.Errorf("the org has %d row-1 owners", got)
	}
	if r.rowRole(r.owner) != domain.OrgRoleOwner {
		t.Errorf("the accountable owner is %q, not owner", r.rowRole(r.owner))
	}
	if countRows(t, r.store, `iam_attachments a JOIN iam_policies p ON p.id = a.custom_policy_id AND p.org_id = a.org_id
		WHERE p.has_deny AND a.user_id = '`+r.owner+`'`) != 0 {
		t.Error("the accountable owner holds a deny")
	}
}
