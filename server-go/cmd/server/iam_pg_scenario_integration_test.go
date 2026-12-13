//go:build integration

package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// sliceCaller is one way of calling: a name and the credential it sends.
type sliceCaller struct {
	name, token string
	// iamOnly callers hold what only the IAM tables record (a deny, a project-scoped grant, no member row).
	iamOnly bool
}

// sliceWorld is what the scenario made: two orgs, three projects, and everyone who calls.
type sliceWorld struct {
	*pgWorld
	orgA, orgB                   string
	alpha, beta, gamma           pgProject
	callers                      []sliceCaller
	owner, admin, dev, viewer    *pgPerson
	denied, scoped, demoted, out *pgPerson
}

const credentialsDeny = `{"version":1,"statements":[{"effect":"deny","actions":["database:GetCredentials"],"resources":["*"]}]}`

// buildSlice makes every caller through the routes and the store, in the order a customer would.
func buildSlice(t *testing.T) *sliceWorld {
	t.Helper()
	w := &sliceWorld{pgWorld: newPGWorld(t)}
	w.owner, w.admin, w.dev, w.viewer = w.signUp("owner"), w.signUp("admin"), w.signUp("dev"), w.signUp("viewer")
	w.denied, w.scoped, w.demoted, w.out = w.signUp("denied"), w.signUp("scoped"), w.signUp("demoted"), w.signUp("removed")
	stranger, otherOwner := w.signUp("stranger"), w.signUp("otherowner")
	w.orgA, w.orgB = w.createOrg(w.owner, "acme"), w.createOrg(otherOwner, "globex")
	for person, role := range map[*pgPerson]string{w.admin: "admin", w.dev: "developer", w.viewer: "viewer", w.denied: "admin",
		w.scoped: "viewer", w.demoted: "admin", w.out: "developer"} {
		w.join(w.orgA, w.owner, person, role)
	}
	w.alpha, w.beta = w.project(w.owner, w.orgA, "alpha"), w.project(w.owner, w.orgA, "beta")
	w.gamma = w.project(otherOwner, w.orgB, "gamma")
	w.setRole(w.orgA, w.owner, w.demoted, "viewer")
	w.remove(w.orgA, w.owner, w.out)
	w.addProjectMember(w.dev, w.alpha, "admin")
	w.addProjectMember(w.viewer, w.alpha, "editor")
	w.grantIAMOnly()
	w.callers = w.collectCallers(stranger, otherOwner)
	return w
}

func (w *sliceWorld) addProjectMember(person *pgPerson, project pgProject, role string) {
	w.t.Helper()
	w.setup(w.owner.session, "POST", "/api/orgs/"+w.orgA+"/projects/"+project.key+"/members/",
		jsonOf(map[string]string{"userId": person.id, "role": role}), 201)
}

// grantIAMOnly gives two people what only the IAM store can: a deny beside an Admin role, and a
// Developer grant on one project in place of any org-wide role.
func (w *sliceWorld) grantIAMOnly() {
	w.t.Helper()
	ctx := context.Background()
	policy, err := w.store.CreatePolicy(credgen.Unchecked(ctx), storage.PolicyDraft{OrgID: w.orgA, Name: "no-credentials", Document: []byte(credentialsDeny), CreatedBy: w.owner.id})
	if err != nil {
		w.t.Fatalf("create the deny policy: %v", err)
	}
	change := func(person *pgPerson, ref storage.PolicyRef, scope string) storage.AttachmentChange {
		return storage.AttachmentChange{MemberChange: storage.MemberChange{OrgID: w.orgA, ActorID: w.owner.id, UserID: person.id}, Policy: ref, Scope: scope}
	}
	managed := func(role string) storage.PolicyRef {
		policy, _ := iam.ManagedForRole(role)
		return storage.PolicyRef{Managed: policy.ID()}
	}
	steps := []storage.AttachmentChange{
		change(w.denied, storage.PolicyRef{CustomID: policy.ID}, iam.ScopeAll),
		change(w.scoped, managed("developer"), iam.ProjectScope(w.alpha.container)),
	}
	for _, step := range steps {
		if err := w.store.AttachPolicy(credgen.Unchecked(ctx), step); err != nil {
			w.t.Fatalf("attach %+v: %v", step, err)
		}
	}
	if err := w.store.DetachPolicy(credgen.Unchecked(ctx), change(w.scoped, managed("viewer"), iam.ScopeAll)); err != nil {
		w.t.Fatalf("detach the org-wide role of the scoped person: %v", err)
	}
}

func (w *sliceWorld) collectCallers(stranger, otherOwner *pgPerson) []sliceCaller {
	callers := []sliceCaller{{name: "anonymous"}}
	for _, person := range []*pgPerson{w.owner, w.admin, w.dev, w.viewer, w.demoted, w.out, stranger, otherOwner} {
		callers = append(callers, sliceCaller{name: person.name, token: person.session})
	}
	callers = append(callers,
		sliceCaller{name: "denied", token: w.denied.session, iamOnly: true},
		sliceCaller{name: "scoped", token: w.scoped.session, iamOnly: true},
		sliceCaller{name: "adminReadOnlyToken", token: w.token(w.admin, map[string]any{"scopes": []string{"read"}}, false)},
		sliceCaller{name: "adminWriteToken", token: w.token(w.admin, map[string]any{"scopes": []string{"read", "write"}}, false)},
		sliceCaller{name: "adminBoundToAlpha", token: w.token(w.admin, map[string]any{"projectId": w.alpha.key, "scopes": []string{"read", "write"}}, false)},
		sliceCaller{name: "adminBoundToBeta", token: w.token(w.admin, map[string]any{"projectId": w.beta.key, "scopes": []string{"read", "write"}}, false)},
		sliceCaller{name: "adminAccessKey", token: w.token(w.admin, map[string]any{"scopes": []string{"read", "write"}}, true)},
		sliceCaller{name: "devReadOnlyAccessKey", token: w.token(w.dev, map[string]any{"scopes": []string{"read"}}, true)},
		sliceCaller{name: "ownerBoundAccessKey", token: w.token(w.owner, map[string]any{"projectId": w.alpha.key, "scopes": []string{"read", "write"}}, true)},
	)
	return callers
}

func (w *sliceWorld) callerIsIAMOnly(name string) bool {
	for _, caller := range w.callers {
		if caller.name == name {
			return caller.iamOnly
		}
	}
	return false
}
