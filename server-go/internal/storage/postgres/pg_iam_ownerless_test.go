//go:build integration

package postgres

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// An org with no Owner row in org_members (legacy data, or drift) has no row for the IAM writes to lock
// as the owners' rows. Two Admins writing at once must still end in a state one of them could have
// reached first, with neither refused by a deadlock the other's order does not explain.

const ownerlessTrials = 5

var ownerlessSerial atomic.Int64

// ownerlessOrg is one org, built the way a customer's is, and then left with no Owner row.
type ownerlessOrg struct {
	t        *testing.T
	store    *Store
	id       string
	policies map[string]string
}

var ownerlessPolicyDocuments = map[string]string{
	"allow": `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`,
	"wider": `{"version":1,"statements":[{"effect":"allow","actions":["app:Get","app:List"],"resources":["*"]}]}`,
	"deny":  `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]},{"effect":"deny","actions":["database:Delete"],"resources":["*"]}]}`,
}

func newOwnerlessOrg(t *testing.T, store *Store, owner string) *ownerlessOrg {
	t.Helper()
	org := &ownerlessOrg{t: t, store: store, id: fmt.Sprintf("org-ol-%d", ownerlessSerial.Add(1)), policies: map[string]string{}}
	seedOrgWithOwner(t, store, org.id, owner)
	for user, role := range map[string]string{"a1": domain.OrgRoleAdmin, "b1": domain.OrgRoleAdmin, "t1": domain.OrgRoleAdmin, "d1": domain.OrgRoleDeveloper, "v1": domain.OrgRoleViewer} {
		if err := store.AddOrgMember(context.Background(), &domain.OrgMember{OrgID: org.id, UserID: user, Role: role, AddedBy: user}); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"allow", "deny"} {
		policy, err := store.CreatePolicy(context.Background(), storage.PolicyDraft{OrgID: org.id, Name: name, Document: []byte(ownerlessPolicyDocuments[name]), CreatedBy: owner})
		if err != nil {
			t.Fatal(err)
		}
		org.policies[name] = policy.ID
	}
	org.attach(owner, "d1", storage.PolicyRef{CustomID: org.policies["allow"]}, iam.ScopeAll)
	org.dropOwnerRows()
	return org
}

func (o *ownerlessOrg) attach(actor, user string, ref storage.PolicyRef, scope string) {
	o.t.Helper()
	change := storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: o.id, ActorID: actor, UserID: user}, Policy: ref, Scope: scope}
	if err := o.store.AttachPolicy(context.Background(), change); err != nil {
		o.t.Fatalf("attach: %v", err)
	}
}

// dropOwnerRows is the drift: the Owner rows and what mirrors them are gone, the org still names its owner.
func (o *ownerlessOrg) dropOwnerRows() {
	execWithoutTriggers(o.t, o.store, `DELETE FROM iam_attachments WHERE org_id = $1 AND managed_policy = 'OwnerAccess'`, o.id)
	execWithoutTriggers(o.t, o.store, `DELETE FROM org_members WHERE org_id = $1 AND role = 'owner'`, o.id)
}

// state is everything the writes may change, with policy ids written as their names.
func (o *ownerlessOrg) state() string {
	o.t.Helper()
	names := map[string]string{}
	for name, id := range o.policies {
		names[id] = name
	}
	var lines []string
	rows, err := o.store.db.Query(`SELECT 'row', user_id, role, '' FROM org_members WHERE org_id = $1
		UNION ALL SELECT 'attached', user_id, COALESCE(managed_policy, custom_policy_id), scope || '/' || source FROM iam_attachments WHERE org_id = $1
		UNION ALL SELECT 'policy', name, version::text, has_deny::text FROM iam_policies WHERE org_id = $1`, o.id)
	if err != nil {
		o.t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, a, b, c string
		if err := rows.Scan(&kind, &a, &b, &c); err != nil {
			o.t.Fatal(err)
		}
		if name, known := names[b]; known {
			b = name
		}
		lines = append(lines, strings.Join([]string{kind, a, b, c}, ":"))
	}
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

var ownerlessRefusals = []error{storage.ErrActorNotAllowed, storage.ErrOwnerOnly, storage.ErrLastOwner, storage.ErrOrgMemberNotFound,
	storage.ErrAttachmentExists, storage.ErrAttachmentNotFound, storage.ErrPolicyAttached, storage.ErrPolicyNotFound, storage.ErrAccountableOwner,
	storage.ErrPolicyDenyFlagChanged, storage.ErrMembershipRaced, storage.ErrBeyondActor, storage.ErrDenyOwnRemoval}

// kindOf names an answer, and keeps what is not a refusal of the store whole, so a deadlock shows.
func kindOf(err error) string {
	if err == nil {
		return "ok"
	}
	for _, refusal := range ownerlessRefusals {
		if errors.Is(err, refusal) {
			return refusal.Error()
		}
	}
	return "UNEXPECTED " + err.Error()
}

type ownerlessOp struct {
	name string
	run  func(o *ownerlessOrg, actor, other string) error
}

func memberChange(o *ownerlessOrg, actor, user string) storage.MemberChange {
	return storage.MemberChange{OrgID: o.id, ActorID: actor, UserID: user}
}

func attachment(o *ownerlessOrg, actor, user string, ref storage.PolicyRef, scope string) storage.AttachmentChange {
	return storage.AttachmentChange{MemberChange: memberChange(o, actor, user), Policy: ref, Scope: scope}
}

var ownerlessOps = []ownerlessOp{
	{"demote the target", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.ChangePrincipalRole(context.Background(), memberChange(o, actor, "t1"), domain.OrgRoleViewer)
	}},
	{"remove the target", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.RemovePrincipal(context.Background(), memberChange(o, actor, "t1"))
	}},
	{"give the target a deny", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.AttachPolicy(context.Background(), attachment(o, actor, "t1", storage.PolicyRef{CustomID: o.policies["deny"]}, iam.ScopeAll))
	}},
	{"demote the other admin", func(o *ownerlessOrg, actor, other string) error {
		return o.store.ChangePrincipalRole(context.Background(), memberChange(o, actor, other), domain.OrgRoleViewer)
	}},
	{"remove the other admin", func(o *ownerlessOrg, actor, other string) error {
		return o.store.RemovePrincipal(context.Background(), memberChange(o, actor, other))
	}},
	{"give the other admin a deny", func(o *ownerlessOrg, actor, other string) error {
		return o.store.AttachPolicy(context.Background(), attachment(o, actor, other, storage.PolicyRef{CustomID: o.policies["deny"]}, iam.ScopeAll))
	}},
	{"grant the developer a project", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.AttachPolicy(context.Background(), attachment(o, actor, "d1", storage.PolicyRef{Managed: "AdminAccess"}, iam.ProjectScope("prj-a")))
	}},
	{"detach the allow policy", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.DetachPolicy(context.Background(), attachment(o, actor, "d1", storage.PolicyRef{CustomID: o.policies["allow"]}, iam.ScopeAll))
	}},
	{"edit the allow policy", func(o *ownerlessOrg, actor, _ string) error {
		_, err := o.store.EditPolicy(context.Background(), storage.PolicyChange{OrgID: o.id, ActorID: actor, PolicyID: o.policies["allow"]}, []byte(ownerlessPolicyDocuments["wider"]))
		return err
	}},
	{"delete the allow policy", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.DeletePolicy(context.Background(), storage.PolicyChange{OrgID: o.id, ActorID: actor, PolicyID: o.policies["allow"]})
	}},
	{"create a policy", func(o *ownerlessOrg, actor, _ string) error {
		_, err := o.store.CreatePolicy(context.Background(), storage.PolicyDraft{OrgID: o.id, Name: "by-" + actor, Document: []byte(ownerlessPolicyDocuments["allow"]), CreatedBy: actor})
		return err
	}},
	{"demote the target the old way", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.UpdateOrgMemberRole(context.Background(), memberChange(o, actor, "t1"), domain.OrgRoleViewer)
	}},
	{"remove the target the old way", func(o *ownerlessOrg, actor, _ string) error {
		return o.store.RemoveOrgMember(context.Background(), memberChange(o, actor, "t1"))
	}},
}

// outcome is what both admins were told and what the org then held.
type outcome struct{ first, second, state string }

func (o outcome) String() string {
	return fmt.Sprintf("a1: %s | b1: %s\n%s", o.first, o.second, o.state)
}

func runSerial(o *ownerlessOrg, first, second ownerlessOp, firstActor, secondActor, firstOther, secondOther string) outcome {
	a := kindOf(first.run(o, firstActor, firstOther))
	b := kindOf(second.run(o, secondActor, secondOther))
	return orderedOutcome(firstActor, a, b, o.state())
}

// orderedOutcome keeps the answers by admin, whichever ran first.
func orderedOutcome(firstActor, first, second, state string) outcome {
	if firstActor == "a1" {
		return outcome{first, second, state}
	}
	return outcome{second, first, state}
}

func runConcurrent(o *ownerlessOrg, opA, opB ownerlessOp) outcome {
	var a, b string
	var group sync.WaitGroup
	start := make(chan struct{})
	for _, side := range []struct {
		op      ownerlessOp
		actor   string
		other   string
		receive *string
	}{{opA, "a1", "b1", &a}, {opB, "b1", "a1", &b}} {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			*side.receive = kindOf(side.op.run(o, side.actor, side.other))
		}()
	}
	close(start)
	group.Wait()
	return outcome{a, b, o.state()}
}

func TestTwoAdminsWritingAtOnceInAnOrgWithNoOwnerRowEndAsOneOfThemFirst(t *testing.T) {
	store, owner := setupOrgTest(t)
	for _, user := range []string{"a1", "b1", "t1", "d1", "v1"} {
		addInvitee(t, store, user)
	}
	pairs, interleavings := 0, 0
	for _, opA := range ownerlessOps {
		for _, opB := range ownerlessOps {
			pairs++
			ab := runSerial(newOwnerlessOrg(t, store, owner), opA, opB, "a1", "b1", "b1", "a1")
			ba := runSerial(newOwnerlessOrg(t, store, owner), opB, opA, "b1", "a1", "a1", "b1")
			for range ownerlessTrials {
				interleavings++
				got := runConcurrent(newOwnerlessOrg(t, store, owner), opA, opB)
				if strings.Contains(got.first+got.second, "UNEXPECTED") || got.String() != ab.String() && got.String() != ba.String() {
					t.Errorf("a1 does %q while b1 does %q\nconcurrent: %s\na1 first:   %s\nb1 first:   %s", opA.name, opB.name, got, ab, ba)
				}
			}
		}
	}
	t.Logf("%d pairs, %d interleavings", pairs, interleavings)
}
