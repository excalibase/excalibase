package enforce

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/excalibase/provisioning-poc/internal/iam/decision"
)

// EXC-1368: the policy reads end whether or not the store listens to its context.

type hungStore struct {
	decision.Directory
	iam.GrantSource
	release chan struct{}
}

func (h hungStore) FindOrgByID(context.Context, string) (*domain.Org, error) {
	<-h.release
	return nil, nil
}

func (h hungStore) FindProject(context.Context, string) (*domain.Project, error) {
	<-h.release
	return nil, nil
}

func (h hungStore) DatabaseKey(context.Context, string) (string, bool, error) {
	<-h.release
	return "", false, nil
}

func (h hungStore) ProjectForDatabase(context.Context, string) (*domain.Project, error) {
	<-h.release
	return nil, nil
}

func TestGate_AReadNobodyAnswersIsARefusalAndAnUnreadableStanding(t *testing.T) {
	store := hungStore{release: make(chan struct{})}
	defer close(store.release)
	gate := New(Options{Directory: store, Grants: store, Timeout: 100 * time.Millisecond})
	r := httptest.NewRequest(http.MethodGet, "/api/projects/p/services", nil)
	ctx := auth.SetUser(r.Context(), &domain.User{ID: "u", Active: true})
	done := make(chan struct{})
	go func() {
		defer close(done)
		w := httptest.NewRecorder()
		gate.Middleware(http.NotFoundHandler()).ServeHTTP(w, r.WithContext(ctx))
		if w.Code != http.StatusServiceUnavailable {
			t.Errorf("got %d, want 503", w.Code)
		}
		if _, err := gate.ForProject(context.Background(), "u", "p").Member(); err == nil {
			t.Error("the standing was read as no membership")
		}
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("still waiting")
	}
}
