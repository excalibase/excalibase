//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const (
	allowDocument = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]}]}`
	denyDocument  = `{"version":1,"statements":[{"effect":"allow","actions":["app:Get"],"resources":["*"]},{"effect":"deny","actions":["database:Delete"],"resources":["*"]}]}`
	writeOrgID    = "org-w"
	projectScope  = "project/prj-a"
)

// iamEnv is one org whose accountable owner is the test's first user.
type iamEnv struct {
	t     *testing.T
	store *Store
	owner string
}

func (e *iamEnv) ctx() context.Context { return credgen.Unchecked(context.Background()) }

func newIAMEnv(t *testing.T) *iamEnv {
	t.Helper()
	store, owner := setupOrgTest(t)
	seedOrgWithOwner(t, store, writeOrgID, owner)
	return &iamEnv{t: t, store: store, owner: owner}
}

// member adds a user with a membership row, written the way the invite and the old binary write it.
func (e *iamEnv) member(id, role string) string {
	e.t.Helper()
	addInvitee(e.t, e.store, id)
	if err := e.store.AddOrgMember(e.ctx(), &domain.OrgMember{OrgID: writeOrgID, UserID: id, Role: role, AddedBy: id}); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// outsider is a user with no membership and no attachment.
func (e *iamEnv) outsider(id string) string {
	e.t.Helper()
	addInvitee(e.t, e.store, id)
	return id
}

func (e *iamEnv) policy(name string, denies bool) string {
	e.t.Helper()
	document := allowDocument
	if denies {
		document = denyDocument
	}
	created, err := e.store.CreatePolicy(e.ctx(), storage.PolicyDraft{OrgID: writeOrgID, Name: name, Document: []byte(document), CreatedBy: e.owner})
	if err != nil {
		e.t.Fatalf("create policy %s: %v", name, err)
	}
	return created.ID
}

// policyChange is a policy write by the accountable owner.
func (e *iamEnv) policyChange(policyID string) storage.PolicyChange {
	return storage.PolicyChange{OrgID: writeOrgID, ActorID: e.owner, PolicyID: policyID}
}

func (e *iamEnv) change(actor, user string) storage.MemberChange {
	return storage.MemberChange{OrgID: writeOrgID, ActorID: actor, UserID: user}
}

func (e *iamEnv) attachment(actor, user string, ref storage.PolicyRef, scope string) storage.AttachmentChange {
	return storage.AttachmentChange{MemberChange: e.change(actor, user), Policy: ref, Scope: scope}
}

func (e *iamEnv) attach(user string, ref storage.PolicyRef, scope string) error {
	return e.store.AttachPolicy(e.ctx(), e.attachment(e.owner, user, ref, scope))
}

func (e *iamEnv) mustAttach(user string, ref storage.PolicyRef, scope string) {
	e.t.Helper()
	if err := e.attach(user, ref, scope); err != nil {
		e.t.Fatalf("attach %v to %s: %v", ref, user, err)
	}
}

func (e *iamEnv) mustDetach(user string, ref storage.PolicyRef, scope string) {
	e.t.Helper()
	if err := e.store.DetachPolicy(e.ctx(), e.attachment(e.owner, user, ref, scope)); err != nil {
		e.t.Fatalf("detach %v from %s: %v", ref, user, err)
	}
}

// rowRole is the member row's role, "" when the person has no row.
func (e *iamEnv) rowRole(user string) string {
	e.t.Helper()
	var role string
	err := e.store.db.QueryRow(`SELECT role FROM org_members WHERE org_id = $1 AND user_id = $2`, writeOrgID, user).Scan(&role)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		e.t.Fatal(err)
	}
	return role
}

func managedOf(id string) storage.PolicyRef { return storage.PolicyRef{Managed: id} }
func customOf(id string) storage.PolicyRef  { return storage.PolicyRef{CustomID: id} }

func iamPolicySource(id string) string { return iamSource + ":" + id + ":*" }
