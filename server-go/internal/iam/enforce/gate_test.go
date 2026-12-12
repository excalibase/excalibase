package enforce

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

const (
	testOrg       = "org-1"
	testContainer = "prj-aaaaaaaaaaaa"
	testUser      = "user-1"
	projectRead   = "/api/projects/" + testContainer + "/services"
)

// world is a platform with one org, one project and one member with the given managed policy.
type world struct {
	reads        atomic.Int64
	attachments  []iam.Attachment
	failGrants   error
	failReads    error
	failBound    bool
	findCalls    atomic.Int64
	panicOnRead  bool
	blockOnRead  bool
	notAMember   bool
	document     []byte
	keyDocument  []byte
	missing      bool
	lastObserved []Outcome
}

func (w *world) read(ctx context.Context) error {
	w.reads.Add(1)
	if w.panicOnRead {
		panic("the store blew up")
	}
	if w.failReads != nil {
		return w.failReads
	}
	if w.blockOnRead {
		<-ctx.Done()
		return ctx.Err()
	}
	return nil
}

func (w *world) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	return &domain.Org{ID: id}, nil
}

func (w *world) FindProject(ctx context.Context, id string) (*domain.Project, error) {
	if w.failBound && w.findCalls.Add(1) > 1 {
		return nil, errors.New("platform database down")
	}
	if err := w.read(ctx); err != nil {
		return nil, err
	}
	if w.missing {
		return nil, nil
	}
	return &domain.Project{ID: id, OrgID: testOrg, Status: domain.ProjectActive}, nil
}

func (w *world) ProjectForDatabase(ctx context.Context, _ string) (*domain.Project, error) {
	return w.FindProject(ctx, testContainer)
}

func (w *world) DatabaseKey(_ context.Context, alias string) (string, bool, error) {
	return alias, false, nil
}

func (w *world) Attachments(context.Context, string, string) ([]iam.Attachment, error) {
	w.reads.Add(1)
	if w.failGrants != nil {
		return nil, w.failGrants
	}
	if w.notAMember {
		return nil, nil
	}
	return w.attachments, nil
}

func (w *world) PolicyDocument(_ context.Context, _, policyID string, _ int) ([]byte, error) {
	if policyID == testKeyPolicy && w.keyDocument != nil {
		return w.keyDocument, nil
	}
	if w.document != nil {
		return w.document, nil
	}
	return nil, errors.New("managed policies only")
}

func viewer() []iam.Attachment {
	return []iam.Attachment{{Managed: "ViewerAccess", Scope: iam.ScopeAll}}
}

type call struct {
	gate     *Gate
	reached  bool
	outcomes []Outcome
}

func newCall(w *world, flags features.Flags) *call {
	c := &call{}
	c.gate = New(Options{Flags: flags, Directory: w, Grants: w, Timeout: 200 * time.Millisecond, Observe: func(o Outcome) { c.outcomes = append(c.outcomes, o) }})
	return c
}

func (c *call) serve(method, path string, user *domain.User) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	if user != nil {
		request = request.WithContext(auth.SetUser(request.Context(), user))
		request = request.WithContext(auth.SetToken(request.Context(), &domain.AccessToken{UserID: user.ID, Scopes: auth.ScopeSession}))
	}
	recorder := httptest.NewRecorder()
	c.gate.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c.reached = true
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(recorder, request)
	return recorder
}

func person() *domain.User { return &domain.User{ID: testUser, Role: "user", Active: true} }

func TestGate_FlagOffIsNextAndReadsNothing(t *testing.T) {
	w := &world{attachments: viewer()}
	c := newCall(w, features.NewStatic())
	if recorder := c.serve(http.MethodGet, projectRead, nil); recorder.Code != http.StatusNoContent || !c.reached {
		t.Fatalf("flag off: %d, reached %v", recorder.Code, c.reached)
	}
	if recorder := c.serve(http.MethodGet, "/api/no-such-route", nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("flag off refused an unknown route: %d", recorder.Code)
	}
	if w.reads.Load() != 0 || len(c.outcomes) != 0 {
		t.Fatalf("flag off read the store %d times and judged %d requests", w.reads.Load(), len(c.outcomes))
	}
}

func TestGate_AMemberWhoseRoleHoldsTheActionPasses(t *testing.T) {
	c := newCall(&world{attachments: viewer()}, features.NewStatic(features.IAMEnforce))
	if recorder := c.serve(http.MethodGet, projectRead, person()); recorder.Code != http.StatusNoContent || !c.reached {
		t.Fatalf("a viewer reading a project: %d, reached %v", recorder.Code, c.reached)
	}
	if len(c.outcomes) != 1 || c.outcomes[0].Verdict != Allowed {
		t.Fatalf("outcomes %+v", c.outcomes)
	}
}

func TestGate_RefusalsNeverReachTheHandler(t *testing.T) {
	cases := map[string]struct {
		world  *world
		method string
		path   string
		user   *domain.User
		status int
		reason string
	}{
		"not a member":        {&world{notAMember: true}, http.MethodGet, projectRead, person(), http.StatusNotFound, "not-a-member"},
		"no attachment holds": {&world{attachments: viewer()}, http.MethodDelete, "/api/projects/" + testContainer, person(), http.StatusForbidden, "no-allow"},
		"anonymous":           {&world{attachments: viewer()}, http.MethodGet, projectRead, nil, http.StatusUnauthorized, "not-authenticated"},
		"no row":              {&world{attachments: viewer()}, http.MethodGet, "/api/no-such-route", person(), http.StatusForbidden, "no-route-row"},
		"escaped path":        {&world{attachments: viewer()}, http.MethodGet, "/api/projects/" + testContainer + "/%73ervices", person(), http.StatusForbidden, "unsafe-path"},
		"unreadable grants":   {&world{failGrants: errors.New("down")}, http.MethodGet, projectRead, person(), http.StatusServiceUnavailable, "grants-unavailable"},
		"a read that panics":  {&world{panicOnRead: true}, http.MethodGet, projectRead, person(), http.StatusServiceUnavailable, "internal-error"},
		"a read that hangs":   {&world{blockOnRead: true}, http.MethodGet, projectRead, person(), http.StatusServiceUnavailable, "lookup-unavailable"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newCall(tc.world, features.NewStatic(features.IAMEnforce))
			recorder := c.serve(tc.method, tc.path, tc.user)
			if recorder.Code != tc.status || c.reached {
				t.Fatalf("%d (want %d), handler reached %v", recorder.Code, tc.status, c.reached)
			}
			if len(c.outcomes) != 1 || c.outcomes[0].Verdict != Refused || string(c.outcomes[0].Reason) != tc.reason {
				t.Fatalf("outcomes %+v, want reason %s", c.outcomes, tc.reason)
			}
			if tc.status == http.StatusServiceUnavailable && recorder.Header().Get("Retry-After") == "" {
				t.Fatal("a 503 names no Retry-After")
			}
		})
	}
}

func TestGate_AStoreThatCannotDecideRefusesEverythingWhileTheFlagIsOn(t *testing.T) {
	c := &call{}
	c.gate = New(Options{Flags: features.NewStatic(features.IAMEnforce)})
	for _, path := range []string{projectRead, "/healthz", "/api/config"} {
		if recorder := c.serve(http.MethodGet, path, person()); recorder.Code != http.StatusServiceUnavailable || c.reached {
			t.Errorf("%s: %d, reached %v", path, recorder.Code, c.reached)
		}
	}
	off := &call{}
	off.gate = New(Options{Flags: features.NewStatic()})
	if recorder := off.serve(http.MethodGet, "/healthz", nil); recorder.Code != http.StatusNoContent {
		t.Errorf("with the flag off it must be next: %d", recorder.Code)
	}
}

func TestGate_WhatTheGatesBelowDecideIsDeferred(t *testing.T) {
	cases := map[string]struct{ method, path string }{
		"preflight":              {http.MethodOptions, projectRead},
		"function JWT":           {http.MethodGet, "/functions/v1/" + testContainer + "/fn"},
		"runtime token":          {http.MethodPost, "/internal/runtime/functions/fn/metadata"},
		"org named in the body":  {http.MethodPost, "/api/projects"},
		"public route, no login": {http.MethodGet, "/healthz"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := &world{attachments: viewer()}
			c := newCall(w, features.NewStatic(features.IAMEnforce))
			if recorder := c.serve(tc.method, tc.path, nil); recorder.Code != http.StatusNoContent || !c.reached {
				t.Fatalf("%d, reached %v", recorder.Code, c.reached)
			}
			if len(c.outcomes) != 1 || c.outcomes[0].Verdict == Refused {
				t.Fatalf("outcomes %+v", c.outcomes)
			}
		})
	}
}

func TestRefusalStatusIsNeverASuccess(t *testing.T) {
	for _, status := range []int{0, http.StatusOK, http.StatusNoContent, http.StatusFound} {
		if got := refusalStatus(status); got != http.StatusForbidden {
			t.Errorf("a refusal that carries %d is answered %d, want 403", status, got)
		}
	}
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusServiceUnavailable} {
		if got := refusalStatus(status); got != status {
			t.Errorf("%d became %d", status, got)
		}
	}
}

func serveWith(c *call, path string, user *domain.User, token *domain.AccessToken) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	if user != nil {
		request = request.WithContext(auth.SetUser(request.Context(), user))
		request = request.WithContext(auth.SetToken(request.Context(), token))
	}
	recorder := httptest.NewRecorder()
	c.gate.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c.reached = true
		w.WriteHeader(http.StatusNoContent)
	})).ServeHTTP(recorder, request)
	return recorder
}

func TestGate_AFailedReadOfABoundTokensProjectIsA503(t *testing.T) {
	c := newCall(&world{attachments: viewer(), failBound: true}, features.NewStatic(features.IAMEnforce))
	token := &domain.AccessToken{UserID: testUser, Scopes: "read", ProjectID: testContainer}
	recorder := serveWith(c, "/api/orgs/"+testOrg+"/projects/"+testContainer+"/members/", person(), token)
	if recorder.Code != http.StatusServiceUnavailable || c.reached {
		t.Fatalf("%d, reached %v; want 503", recorder.Code, c.reached)
	}
}

func TestGate_APublicRouteAndADeferredCallerReadNothing(t *testing.T) {
	capability := &domain.AccessToken{UserID: testUser, Permissions: []string{"projects:read:*"}}
	cases := map[string]struct {
		path  string
		user  *domain.User
		token *domain.AccessToken
	}{
		"public object": {"/storage/v1/object/public/" + testContainer + "/bucket/a.png", nil, nil},
		"capability":    {projectRead, person(), capability},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := &world{failReads: errors.New("platform database down")}
			c := newCall(w, features.NewStatic(features.IAMEnforce))
			recorder := serveWith(c, tc.path, tc.user, tc.token)
			if w.reads.Load() != 0 {
				t.Fatalf("read the store %d times", w.reads.Load())
			}
			if recorder.Code == http.StatusServiceUnavailable {
				t.Fatalf("a store outage turned this into a 503")
			}
		})
	}
}

// A caller who is not signed in is answered 401 without a database read, so an outage never turns it into a 503.
func TestGate_AnAnonymousCallerOnATenantRouteReadsNothing(t *testing.T) {
	w := &world{failReads: errors.New("platform database down")}
	c := newCall(w, features.NewStatic(features.IAMEnforce))
	recorder := serveWith(c, projectRead, nil, nil)
	if w.reads.Load() != 0 {
		t.Fatalf("read the store %d times", w.reads.Load())
	}
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous caller got %d, want 401", recorder.Code)
	}
}

// A service account passes only with the permit its own gate gave this request for this route's action.
func TestGate_AServiceAccountPassesOnlyWithItsPermitForThisAction(t *testing.T) {
	account := auth.ServiceAccountIdentity{AccountID: "sa-1", OrgID: testOrg}
	match, _ := routepolicy.LookupMatch(http.MethodGet, projectRead)
	cases := map[string]struct {
		permit *auth.ServiceAccountPermit
		want   int
	}{
		"no permit":           {nil, http.StatusForbidden},
		"permit for another":  {&auth.ServiceAccountPermit{AccountID: "sa-1", OrgID: testOrg, Action: "project:Delete"}, http.StatusForbidden},
		"permit for this one": {&auth.ServiceAccountPermit{AccountID: "sa-1", OrgID: testOrg, Action: string(match.Row.Action)}, http.StatusNoContent},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			w := &world{attachments: viewer()}
			c := newCall(w, features.NewStatic(features.IAMEnforce))
			ctx := auth.WithServiceAccountPrincipal(context.Background(), account)
			if tc.permit != nil {
				ctx = auth.WithServiceAccountPermit(ctx, *tc.permit)
			}
			request := httptest.NewRequest(http.MethodGet, projectRead, nil).WithContext(ctx)
			recorder := httptest.NewRecorder()
			c.gate.Middleware(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				c.reached = true
				rw.WriteHeader(http.StatusNoContent)
			})).ServeHTTP(recorder, request)
			if recorder.Code != tc.want || c.reached != (tc.want == http.StatusNoContent) || w.reads.Load() != 0 {
				t.Fatalf("%d reached %v reads %d, want %d", recorder.Code, c.reached, w.reads.Load(), tc.want)
			}
		})
	}
}
