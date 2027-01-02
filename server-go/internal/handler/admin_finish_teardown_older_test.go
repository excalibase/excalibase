package handler

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Staff finish a stuck teardown while our database may be older: refused, nothing is removed, "try again later".
func TestFinishTeardownWaitsWhileTheDatabaseIsOlder(t *testing.T) {
	for name, c := range map[string]struct {
		older func(context.Context) (bool, error)
		want  int
	}{
		"older":     {func(context.Context) (bool, error) { return true, nil }, http.StatusServiceUnavailable},
		"not known": {func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") }, http.StatusServiceUnavailable},
		"all well":  {func(context.Context) (bool, error) { return false, nil }, http.StatusOK},
	} {
		store := &fakeTeardownStore{container: markedContainer(), swept: 1, services: []domain.StuckService{{Kind: "app", ProjectID: "proj-old", ID: "a1"}}}
		remover := &fakeRemover{}
		svc := newDockerProvSvc(t, &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{}})
		svc.SetRemovalGate(c.older)
		h := NewAdminHandler(svc, nil, nil, &syncAudit{}, nil, "", nil)
		h.SetContainerTeardown(store, remover)
		r := chi.NewRouter()
		r.Post("/api/admin/projects/{projectId}/finish-teardown", h.FinishTeardown)
		w := post(r, stuckPath, stuckReason)
		if gone := len(remover.deleted) + store.sweeps + store.cleared; w.Code != c.want || (gone == 0) != (c.want != http.StatusOK) {
			t.Errorf("%s: %d %s, %d removals", name, w.Code, w.Body, gone)
		}
	}
}
