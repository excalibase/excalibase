package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storagebudget"
)

type brokenCount struct{}

func (brokenCount) Capacity(context.Context) (int64, error) {
	return 0, errors.New(`User "system:serviceaccount:ns:sa" cannot list clusters`)
}

// EXC-1198: a budget another replica keeps holding is a retry too, not a 500.
func TestABusyStorageBudgetIsRetryable(t *testing.T) {
	for name, write := range map[string]func(http.ResponseWriter){
		"pool busy helper": func(w http.ResponseWriter) { writeIfPoolBusy(w, storagebudget.ErrBudgetBusy) },
		"an app disk":      func(w http.ResponseWriter) { (&AppDeployHandler{}).writeDiskError(w, storagebudget.ErrBudgetBusy) },
		"a resize": func(w http.ResponseWriter) {
			writeClusterError(w, "p", "resize", errClusterChangeFailed, fmt.Errorf("grow: %w", storagebudget.ErrBudgetBusy))
		},
	} {
		rec := httptest.NewRecorder()
		write(rec)
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
}

// EXC-1198: whatever writes the refusal, a failed count is 503, Retry-After and our one sentence.
func TestAFailedStorageCountIsRetryableFromEveryWriter(t *testing.T) {
	budget := storagebudget.New(storagebudget.NewClusterSource(brokenCount{}, nil), 100)
	failed := budget.Check(context.Background(), 1, "x")
	apps := &AppDeployHandler{}
	for name, write := range map[string]func(http.ResponseWriter){
		"pool busy helper": func(w http.ResponseWriter) { writeIfPoolBusy(w, failed) },
		"an app disk":      func(w http.ResponseWriter) { apps.writeDiskError(w, failed) },
		"a resize":         func(w http.ResponseWriter) { writeClusterError(w, "p", "resize", errClusterChangeFailed, failed) },
		"a generic answer": func(w http.ResponseWriter) { writePublicError(w, failed, http.StatusInternalServerError) },
		"a writer's own 400": func(w http.ResponseWriter) {
			httpError(w, safeError(fmt.Errorf("check the room: %w", failed)), http.StatusBadRequest)
		},
		"a project create": func(w http.ResponseWriter) {
			if !writeProjectCreationError(w, failed) {
				httpError(w, safeError(failed), http.StatusBadRequest)
			}
		},
	} {
		rec := httptest.NewRecorder()
		write(rec)
		want := `{"error":"` + storagebudget.ErrCountFailed.Error() + `","status":503}` + "\n"
		if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" || rec.Body.String() != want {
			t.Errorf("%s: %d %q %s", name, rec.Code, rec.Header().Get("Retry-After"), rec.Body)
		}
	}
}

// A busy database pool while an app disk is admitted is a retry, not a 500.
func TestAnAppDiskRefusedByABusyPoolIsRetryable(t *testing.T) {
	rec := httptest.NewRecorder()
	writeDiskBudgetRefusal(rec, fmt.Errorf("lock: %w", storage.ErrPoolBusy))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") == "" {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
