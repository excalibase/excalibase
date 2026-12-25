package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1288: a resume with no data to start from answers 409 with the way out, and the project's reason reads so.
func TestAResumeWithNoDataSaysWhatToDo(t *testing.T) {
	why := domain.ErrDatabaseDataGone.Error()
	if got := publicFailureMessage(why); got != why {
		t.Errorf("customer reads %q", got)
	}
	rec := httptest.NewRecorder()
	(&ProvisioningHandler{}).writeLifecycleError(context.Background(), rec, "p1", domain.ErrDatabaseDataGone)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "new project") {
		t.Errorf("answer %d %s", rec.Code, rec.Body)
	}
}
