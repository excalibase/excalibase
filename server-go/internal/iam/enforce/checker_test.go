package enforce

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

func checkerOf(w *world) *Gate {
	return New(Options{Flags: features.NewStatic(features.IAM), Directory: w, Grants: w, Timeout: 200 * time.Millisecond})
}

func TestChecker_FollowsTheAttachmentsOfThePersonOnTheProject(t *testing.T) {
	gate := checkerOf(&world{attachments: viewer()})
	policy := gate.ForProject(context.Background(), testUser, testContainer)
	if !policy(authz.ProjectGet) {
		t.Error("a viewer may get the project")
	}
	if policy(authz.ProjectDelete) {
		t.Error("a viewer may not delete it")
	}
	org := gate.ForOrg(context.Background(), testUser, testOrg, "org")
	if !org(authz.OrgGet) || org(authz.OrgDelete) {
		t.Errorf("a viewer's org rights: get %v, delete %v", org(authz.OrgGet), org(authz.OrgDelete))
	}
}

func TestChecker_AnythingItCannotReadIsNo(t *testing.T) {
	cases := map[string]*world{
		"not a member":      {notAMember: true},
		"unreadable grants": {failGrants: errors.New("down")},
		"a read that hangs": {blockOnRead: true},
	}
	for name, w := range cases {
		t.Run(name, func(t *testing.T) {
			gate := checkerOf(w)
			project := gate.ForProject(context.Background(), testUser, testContainer)
			org := gate.ForOrg(context.Background(), testUser, testOrg, "org")
			for _, action := range []authz.Action{authz.ProjectGet, authz.OrgGet, authz.ProjectDelete} {
				if project(action) || org(action) {
					t.Errorf("%s: %s was allowed", name, action)
				}
			}
		})
	}
	gate := checkerOf(&world{attachments: viewer()})
	if gate.ForProject(context.Background(), testUser, "not-a-project-id")(authz.ProjectGet) {
		t.Error("an id that is no project was allowed")
	}
	if gate.ForOrg(context.Background(), "", testOrg, "org")(authz.OrgGet) {
		t.Error("no person was allowed")
	}
	unwired := New(Options{Flags: features.NewStatic(features.IAM)})
	if unwired.ForProject(context.Background(), testUser, testContainer)(authz.ProjectGet) || unwired.ForOrg(context.Background(), testUser, testOrg, "org")(authz.OrgGet) {
		t.Error("a gate with no store allowed")
	}
}

func TestChecker_IsReadOnceAndStaysTheSameAnswer(t *testing.T) {
	w := &world{attachments: viewer()}
	policy := checkerOf(w).ForProject(context.Background(), testUser, testContainer)
	policy(authz.ProjectGet)
	reads := w.reads.Load()
	for range 50 {
		policy(authz.ProjectGet)
		policy(authz.ProjectDelete)
	}
	if w.reads.Load() != reads {
		t.Errorf("each question read the store: %d reads after the first answer, %d now", reads, w.reads.Load())
	}
}

// A request that passes the gate carries it, so the handlers below follow the policies; with the flag off
// it carries nothing and the policies have no say.
func TestGate_PutsItselfOnTheContextOnlyWhileTheFlagIsOn(t *testing.T) {
	var seen policyctx.Checker
	probe := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = policyctx.From(r.Context()) })
	on, off := checkerOf(&world{attachments: viewer()}), New(Options{Flags: features.NewStatic()})
	for name, mount := range map[string]func(http.Handler) http.Handler{"Middleware": on.Middleware} {
		seen = nil
		request, _ := http.NewRequest(http.MethodGet, "/healthz", nil)
		mount(probe).ServeHTTP(&discard{}, request)
		if seen != on {
			t.Errorf("%s: with the flag on the context carries %v", name, seen)
		}
	}
	for name, mount := range map[string]func(http.Handler) http.Handler{"Middleware": off.Middleware} {
		seen = nil
		request, _ := http.NewRequest(http.MethodGet, "/healthz", nil)
		mount(probe).ServeHTTP(&discard{}, request)
		if seen != nil {
			t.Errorf("%s: with the flag off the context carries %v", name, seen)
		}
	}
}

type discard struct{ header http.Header }

func (d *discard) Header() http.Header {
	if d.header == nil {
		d.header = http.Header{}
	}
	return d.header
}
func (d *discard) Write(b []byte) (int, error) { return len(b), nil }
func (d *discard) WriteHeader(int)             {}

func TestGate_ProjectPolicyHasNoSayWhileTheFlagIsOff(t *testing.T) {
	w := &world{attachments: viewer()}
	off := New(Options{Flags: features.NewStatic(), Directory: w, Grants: w})
	if policy := off.ProjectPolicy(context.Background(), testUser, testContainer); policy != nil {
		t.Error("with the flag off the policies have a say")
	}
	if w.reads.Load() != 0 {
		t.Errorf("the store was read %d times with the flag off", w.reads.Load())
	}
	policy := checkerOf(w).ProjectPolicy(context.Background(), testUser, testContainer)
	if policy == nil || !policy(authz.ProjectGet) || policy(authz.ProjectDelete) {
		t.Error("with the flag on the policies did not answer for a viewer")
	}
}
