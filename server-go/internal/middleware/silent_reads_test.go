package middleware

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/trust"
	"github.com/go-chi/chi/v5"
)

// EXC-1368: every read a request waits on before its handler ends, whether or
// not the store listens to its context.

type hung struct {
	storage.InstanceStore
	storage.OrgStore
	storage.ContainerFinder
	release chan struct{}
}

func (h hung) FindByProjectID(string) (*domain.DatabaseInstance, error) { <-h.release; return nil, nil }

func (h hung) FindProject(context.Context, string) (*domain.Project, error) {
	<-h.release
	return nil, nil
}

func (h hung) GetOrgMember(context.Context, string, string) (*domain.OrgMember, error) {
	<-h.release
	return nil, nil
}

func (h hung) Decide(context.Context, decision.AccountRequest) decision.Decision {
	<-h.release
	return decision.Decision{Allowed: true}
}

func (h hung) ForProject(context.Context, string) (trust.State, error) {
	<-h.release
	return trust.Full, nil
}

func (h hung) ResolveDeployToken(context.Context, string) (*sites.DeployToken, error) {
	<-h.release
	return nil, nil
}

func (h hung) RecordDeployTokenUse(context.Context, *sites.DeployToken) {}

// namesTheCreator answers the token and never the account behind it.
type namesTheCreator struct{ hung }

func (namesTheCreator) ResolveDeployToken(context.Context, string) (*sites.DeployToken, error) {
	return &sites.DeployToken{ID: "t", ProjectID: "p", SiteID: "s", CreatedBy: "u"}, nil
}

type silentUsers struct {
	auth.TokenLookup
	release chan struct{}
}

func (s silentUsers) FindUserByID(context.Context, string) (*domain.User, error) {
	<-s.release
	return nil, nil
}

// EXC-1368: the second read of a deploy token; the request goes on as nobody.
func TestDeployToken_ACreatorNobodyAnswersForIsNobody(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	signedIn := make(chan bool, 1)
	next := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { signedIn <- auth.GetUser(r.Context()) != nil })
	endsInTime(t, deployTokenReadTimeout+2*time.Second, func() string {
		r := httptest.NewRequest(http.MethodPost, "/api/projects/p/sites/s/deploy", nil)
		r.Header.Set("Authorization", "Bearer "+sites.DeployTokenPrefix+"unread")
		SiteDeployTokenGate(namesTheCreator{}, silentUsers{release: release})(next).ServeHTTP(httptest.NewRecorder(), r)
		if len(signedIn) != 1 || <-signedIn {
			return "want the request passed on with nobody signed in"
		}
		return ""
	})
}

func inProject(projectID, method, path string) *http.Request {
	rctx := chi.NewRouteContext()
	rctx.URLParams.Add(projectIDParam, projectID)
	r := httptest.NewRequest(method, path, nil)
	return r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, rctx))
}

// endsInTime reports what call found wrong. A call that never ends says nothing
// later: the test it belonged to is over.
func endsInTime(t *testing.T, limit time.Duration, call func() string) {
	t.Helper()
	done := make(chan string, 1)
	go func() { done <- call() }()
	select {
	case wrong := <-done:
		if wrong != "" {
			t.Error(wrong)
		}
	case <-time.After(limit):
		t.Errorf("still waiting after %s", limit)
	}
}

func TestProjectReads_ANobodyAnswersIsUnavailable(t *testing.T) {
	h := hung{release: make(chan struct{})}
	t.Cleanup(func() { close(h.release) })
	for name, read := range map[string]func() error{
		"the project":   func() error { _, err := findProject(context.Background(), h, "p"); return err },
		"the container": func() error { _, err := findContainer(context.Background(), h, "prj-1"); return err },
		"the membership": func() error {
			_, err := withMembership(context.Background(), &ProjectAccess{}, h, "o", "u")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			endsInTime(t, accessLookupTimeout+2*time.Second, func() string {
				if err := read(); !storage.IsUnavailable(err) {
					return fmt.Sprintf("got %v, want unavailable", err)
				}
				return ""
			})
		})
	}
}

func TestGates_AReadNobodyAnswersIs503(t *testing.T) {
	h := hung{release: make(chan struct{})}
	t.Cleanup(func() { close(h.release) })
	for name, serve := range map[string]func(*httptest.ResponseRecorder){
		"a service account's decision": func(w *httptest.ResponseRecorder) {
			serveDecided(w, httptest.NewRequest(http.MethodGet, "/", nil), http.NotFoundHandler(), h, routepolicy.Match{}, auth.Principal{})
		},
		"a deploy token": func(w *httptest.ResponseRecorder) {
			r := httptest.NewRequest(http.MethodPost, "/api/projects/p/sites/s/deploy", nil)
			r.Header.Set("Authorization", "Bearer "+sites.DeployTokenPrefix+"unread")
			SiteDeployTokenGate(h, nil)(http.NotFoundHandler()).ServeHTTP(w, r)
		},
		"the project's database": func(w *httptest.ResponseRecorder) {
			databaseServes(h, w, inProject("p", http.MethodGet, "/api/schema/p/tables"))
		},
		"the owner's verification": func(w *httptest.ResponseRecorder) {
			gate := trust.NewGate(h, trust.Policy{})
			RequireVerifiedForContainers(gate)(http.NotFoundHandler()).ServeHTTP(w, inProject("p", http.MethodPost, "/api/projects/p/functions"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			endsInTime(t, 6*time.Second, func() string {
				serve(w)
				if w.Code != http.StatusServiceUnavailable {
					return fmt.Sprintf("got %d %s, want 503", w.Code, w.Body)
				}
				return ""
			})
		})
	}
}

// EXC-1375: a platform admin's request, the engine's too, reads the project once more.
func TestAPlatformAdminsProjectReadNobodyAnswersEnds(t *testing.T) {
	h := hung{release: make(chan struct{})}
	t.Cleanup(func() { close(h.release) })
	endsInTime(t, accessLookupTimeout+2*time.Second, func() string {
		access := &ProjectAccess{PlatformAdmin: true, projectID: "p"}
		if inst, err := access.instanceOrLookup(h); inst != nil || err == nil {
			return fmt.Sprintf("got %v, want no project", inst)
		}
		return ""
	})
}
