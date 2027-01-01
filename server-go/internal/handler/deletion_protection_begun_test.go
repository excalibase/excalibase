package handler

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fullPool is the lease store when every connection to the platform database is in use.
type fullPool struct{}

func (fullPool) Claim(context.Context, string, service.ProjectOperation) (func(), bool, error) {
	return nil, false, fmt.Errorf("%w: no connection came free", storage.ErrPoolBusy)
}

// A platform too busy to answer says so and asks to come again; it is no fault of the request.
func TestProtectingOnABusyPlatformAsksToComeAgain(t *testing.T) {
	store, err := storage.NewFileSystemStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: "test-db", OrgID: "org1", Status: string(domain.StatusActive)}); err != nil {
		t.Fatal(err)
	}
	svc := service.NewProvisioningService(store, nil, nil)
	svc.SetOperationClaimer(fullPool{})
	r := chi.NewRouter()
	r.Patch("/{projectId}", NewProvisioningHandler(svc, nil).SetDeletionProtection)

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPatch, "/test-db", strings.NewReader(`{"enabled":true}`)))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s, want 503 and when to come again", w.Code, w.Body.String())
	}
}

// Protecting a project whose deletion has begun is refused, and the customer reads what to do.
func TestProtectingAProjectWhoseDeletionBeganAnswersConflict(t *testing.T) {
	for name, c := range map[string]struct {
		status, pauseReason, says string
	}{
		"scheduled for later":  {string(domain.StatusPendingDeletion), service.PauseReasonDeletion, "cancel the deletion first"},
		"being stopped for it": {string(domain.StatusPausing), service.PauseReasonDeletion, "resume the project to keep it"},
	} {
		t.Run(name, func(t *testing.T) {
			r, store, mock := fullRouter(t)
			seedInstance(store, mock)
			row, err := store.FindByProjectID("test-db")
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now()
			row.Status, row.PauseReason, row.DeletionScheduledAt = c.status, c.pauseReason, &at
			if err := store.Update(row); err != nil {
				t.Fatal(err)
			}

			w := doRequest(r, "PATCH", "/api/provision/test-db/deletion-protection", `{"enabled":true}`)
			if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), c.says) {
				t.Errorf("%d %s, want 409 that says %q", w.Code, w.Body.String(), c.says)
			}
		})
	}
}
