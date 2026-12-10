package enforce

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/authz"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/policyctx"
)

func iamOn() features.Flags { return features.NewStatic(features.IAMEnforce) }

// seen is what a handler behind the gate finds on its request.
type seen struct {
	checker policyctx.Checker
	decided bool
}

func serveBehind(w *world, flags features.Flags, method string) seen {
	gate := New(Options{Flags: flags, Directory: w, Grants: w, Timeout: 200 * time.Millisecond})
	var found seen
	handler := gate.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		found = seen{policyctx.From(r.Context()), policyctx.Decided(r.Context())}
	}))
	request := httptest.NewRequest(method, projectRead, nil)
	request = request.WithContext(auth.SetUser(request.Context(), person()))
	request = request.WithContext(auth.SetToken(request.Context(), &domain.AccessToken{UserID: testUser, Scopes: auth.ScopeSession}))
	handler.ServeHTTP(httptest.NewRecorder(), request)
	return found
}

func gateOver(w *world) *Gate {
	return New(Options{Flags: iamOn(), Directory: w, Grants: w, Timeout: 200 * time.Millisecond})
}

func TestGate_PutsTheCheckerAndTheDecisionOnTheRequestItAllows(t *testing.T) {
	if found := serveBehind(&world{attachments: viewer()}, iamOn(), http.MethodGet); found.checker == nil || !found.decided {
		t.Fatalf("checker %v decided %v: the gate left no policy answer for the gates below", found.checker, found.decided)
	}
}

func TestGate_FlagOffLeavesNoCheckerOnTheRequest(t *testing.T) {
	if found := serveBehind(&world{attachments: viewer()}, features.NewStatic(), http.MethodGet); found.checker != nil || found.decided {
		t.Fatalf("flag off: checker %v decided %v", found.checker, found.decided)
	}
}

func TestGate_ADeferredRequestCarriesTheCheckerButNoDecision(t *testing.T) {
	if found := serveBehind(&world{}, iamOn(), http.MethodOptions); found.checker == nil || found.decided {
		t.Fatalf("a preflight: checker %v decided %v, want a checker and no decision", found.checker, found.decided)
	}
}

func TestStanding_ProjectMemberIsWhoHasAnAttachmentThatReachesIt(t *testing.T) {
	standing := gateOver(&world{attachments: viewer()}).ForProject(context.Background(), testUser, testContainer)
	if member, err := standing.Member(); !member || err != nil {
		t.Fatalf("member %v err %v", member, err)
	}
	if !standing.May(authz.ProjectGet) || standing.May(authz.ProjectDelete) {
		t.Errorf("a viewer's standing: may get %v, may delete %v", standing.May(authz.ProjectGet), standing.May(authz.ProjectDelete))
	}
	if standing.Role() != domain.OrgRoleViewer {
		t.Errorf("role %q, want the managed policy's viewer", standing.Role())
	}
}

func TestStanding_AGrantOnOneProjectIsMembershipOfThatProjectAndNoOrgRole(t *testing.T) {
	scoped := []iam.Attachment{{Managed: "DeveloperAccess", Scope: iam.ProjectScope(testContainer)}}
	gate := gateOver(&world{attachments: scoped})
	standing := gate.ForProject(context.Background(), testUser, testContainer)
	if member, _ := standing.Member(); !member {
		t.Fatal("a grant on this project is not membership")
	}
	if standing.Role() != policyctx.RoleCustom {
		t.Errorf("role %q: a policy scoped to one project is not an org-wide role", standing.Role())
	}
	if gate.ForOrg(context.Background(), testUser, testOrg).May(authz.OrgUpdate) {
		t.Error("a grant on one project allowed an org action")
	}
	other := gate.ForProject(context.Background(), testUser, "prj-bbbbbbbbbbbb")
	if member, _ := other.Member(); member {
		t.Error("a grant on one project reached another")
	}
}

func TestStanding_AnOutsiderIsNotAMemberAndMayNothing(t *testing.T) {
	standing := gateOver(&world{notAMember: true}).ForProject(context.Background(), "someone-else", testContainer)
	if member, err := standing.Member(); member || err != nil {
		t.Errorf("member %v err %v, want a plain no", member, err)
	}
	if standing.May(authz.ProjectGet) {
		t.Error("an outsider may get the project")
	}
}

func TestStanding_AnUnreadableStoreIsAnErrorNeverANo(t *testing.T) {
	down := errors.New("platform database down")
	for name, w := range map[string]*world{
		"attachments": {attachments: viewer(), failGrants: down},
		"directory":   {attachments: viewer(), failReads: down},
	} {
		t.Run(name, func(t *testing.T) {
			standing := gateOver(w).ForProject(context.Background(), testUser, testContainer)
			if _, err := standing.Member(); !errors.Is(err, policyctx.ErrUnreadable) {
				t.Errorf("err %v, want ErrUnreadable", err)
			}
			if standing.May(authz.ProjectGet) {
				t.Error("an unreadable policy allowed")
			}
		})
	}
}

func TestStanding_IsReadOnce(t *testing.T) {
	w := &world{attachments: viewer()}
	standing := gateOver(w).ForProject(context.Background(), testUser, testContainer)
	standing.Member()
	before := w.reads.Load()
	standing.May(authz.ProjectGet)
	standing.May(authz.ProjectDelete)
	standing.Role()
	if after := w.reads.Load(); after != before {
		t.Errorf("one standing read the store %d more times", after-before)
	}
}

// A container id pins no database, so an action inside a database has no name to be decided on: the standing
// says so, and the org is never pinned by a project.
func TestStanding_AContainerIdPinsNoDatabaseAction(t *testing.T) {
	standing := gateOver(&world{attachments: viewer()}).ForProject(context.Background(), testUser, testContainer)
	pinner, ok := standing.(policyctx.Pinner)
	if !ok {
		t.Fatal("a project standing must say what it can name")
	}
	if pinner.Pins(authz.DatabaseCreateServiceKey) {
		t.Error("a container id pinned a database action")
	}
	if !pinner.Pins(authz.ProjectGet) {
		t.Error("a container id did not pin a container action")
	}
}

// A request an outer gate allowed and an inner one only deferred (an MCP tool call made from an allowed /mcp
// request) carries no decision: the mark of the outer request must not carry into the inner.
func TestGate_ADeferredInnerRequestDoesNotInheritTheOuterDecision(t *testing.T) {
	w := &world{attachments: viewer()}
	var decided bool
	inner := gateOver(w).Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { decided = policyctx.Decided(r.Context()) }))
	outer := gateOver(w).Middleware(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !policyctx.Decided(r.Context()) {
			t.Fatal("the outer gate did not allow its request")
		}
		next := r.Clone(r.Context())
		next.Method = http.MethodOptions
		inner.ServeHTTP(rw, next)
	}))
	request := httptest.NewRequest(http.MethodGet, projectRead, nil)
	request = request.WithContext(auth.SetUser(request.Context(), person()))
	request = request.WithContext(auth.SetToken(request.Context(), &domain.AccessToken{UserID: testUser, Scopes: auth.ScopeSession}))
	outer.ServeHTTP(httptest.NewRecorder(), request)
	if decided {
		t.Error("a deferred inner request passed as decided")
	}
}
