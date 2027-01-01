package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
)

type holderOf struct {
	replicas map[string]bool
	err      error
	asked    []string
}

func (h *holderOf) ContainerHoldsReplica(_ context.Context, containerID string) (bool, error) {
	h.asked = append(h.asked, containerID)
	return h.replicas[containerID], h.err
}

// guardedRouter resolves the path project as the access gate does, from fixed rows, then runs the guard.
func guardedRouter(holder *holderOf, instances map[string]*domain.DatabaseInstance, containers map[string]*domain.Project) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				id := chi.URLParam(req, "projectId")
				access := &custommw.ProjectAccess{Instance: instances[id], Container: containers[id]}
				next.ServeHTTP(w, req.WithContext(custommw.WithProjectAccess(req.Context(), access)))
			})
		})
		r.Use(RefuseWorkloadsOnReplica(holder))
		ok := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
		r.Get("/", ok)
		r.Post("/", ok)
		r.Put("/", ok)
		r.Delete("/", ok)
	})
	return r
}

func callGuard(h http.Handler, method, id string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, "/api/projects/"+id+"/apps/", nil))
	return w
}

func TestNothingIsDeployedOntoAReadReplica(t *testing.T) {
	holder := &holderOf{replicas: map[string]bool{"prj-replica": true}}
	h := guardedRouter(holder,
		map[string]*domain.DatabaseInstance{
			"proj-replica": {ProjectID: "proj-replica", Kind: domain.KindReadReplica, SourceProjectID: "proj-src"},
			"proj-src":     {ProjectID: "proj-src"},
		},
		map[string]*domain.Project{"prj-replica": {ID: "prj-replica"}, "prj-primary": {ID: "prj-primary"}})
	want := map[string]int{
		"POST proj-replica": http.StatusConflict, "PUT proj-replica": http.StatusConflict,
		"GET proj-replica": http.StatusNoContent, "DELETE proj-replica": http.StatusNoContent,
		"POST proj-src":    http.StatusNoContent,
		"POST prj-replica": http.StatusConflict, "GET prj-replica": http.StatusNoContent, "DELETE prj-replica": http.StatusNoContent,
		"POST prj-primary": http.StatusNoContent,
	}
	for call, status := range want {
		method, id, _ := strings.Cut(call, " ")
		if w := callGuard(h, method, id); w.Code != status {
			t.Errorf("%s: %d, want %d", call, w.Code, status)
		}
	}
	slices.Sort(holder.asked)
	if !slices.Equal(holder.asked, []string{"prj-primary", "prj-replica"}) {
		t.Errorf("the container check ran for %v: only a container is asked, and only for a change that deploys", holder.asked)
	}
}

func TestAContainerThatCannotBeReadIsRefusedNotLetThrough(t *testing.T) {
	holder := &holderOf{err: errors.New("pq: down at 10.0.0.1")}
	h := guardedRouter(holder, nil, map[string]*domain.Project{"prj-a": {ID: "prj-a"}})
	w := callGuard(h, http.MethodPost, "prj-a")
	if w.Code != http.StatusInternalServerError || w.Body.Len() == 0 || strings.Contains(w.Body.String(), "10.0.0.1") {
		t.Errorf("%d %s", w.Code, w.Body)
	}
}

type silentHolder struct{ release chan struct{} }

func (s silentHolder) ContainerHoldsReplica(context.Context, string) (bool, error) {
	<-s.release
	return false, nil
}

// EXC-1368: a check nobody answers ends, and nothing is placed.
func TestAReplicaCheckNobodyAnswersIsRefused(t *testing.T) {
	shortLookups(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	access := &custommw.ProjectAccess{Container: &domain.Project{ID: "prj-a"}}
	done := make(chan error, 1)
	go func() {
		_, err := targetIsReplica(r, access, silentHolder{release: release})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v, want the wait given up", err)
		}
	case <-time.After(callLookupTimeout + 2*time.Second):
		t.Error("still waiting for the replica check")
	}
}

func TestAContainerIsRefusedWhenNothingCanSayWhatItHolds(t *testing.T) {
	h := guardedRouterWithoutHolder(map[string]*domain.Project{"prj-a": {ID: "prj-a"}})
	if w := callGuard(h, http.MethodPost, "prj-a"); w.Code != http.StatusInternalServerError {
		t.Errorf("no holder: %d, want a refusal", w.Code)
	}
}

func TestARequestTheGateNeverResolvedIsRefused(t *testing.T) {
	r := chi.NewRouter()
	r.With(RefuseWorkloadsOnReplica(&holderOf{})).Post("/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/x", nil))
	if w.Code != http.StatusInternalServerError {
		t.Errorf("no resolved access: %d, want a refusal", w.Code)
	}
}

func guardedRouterWithoutHolder(containers map[string]*domain.Project) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				access := &custommw.ProjectAccess{Container: containers[chi.URLParam(req, "projectId")]}
				next.ServeHTTP(w, req.WithContext(custommw.WithProjectAccess(req.Context(), access)))
			})
		})
		r.Use(RefuseWorkloadsOnReplica(nil))
		r.Post("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	})
	return r
}

func TestAProjectTheGateResolvedToNeitherADatabaseNorAContainerIsLeftToItsRoute(t *testing.T) {
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			next.ServeHTTP(w, req.WithContext(custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{PlatformAdmin: true})))
		})
	})
	r.With(RefuseWorkloadsOnReplica(&holderOf{})).Post("/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/x", nil))
	if w.Code != http.StatusNoContent {
		t.Errorf("a platform admin's resolution carries neither: %d", w.Code)
	}
}
