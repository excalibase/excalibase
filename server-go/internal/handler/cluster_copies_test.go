package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-952: what a copies refusal answers, so a caller can tell a bad count from
// a plan, host or engine that will not do it.
func TestClusterChangeStatus_Copies(t *testing.T) {
	cases := map[error]int{
		service.ErrInvalidCopies:     http.StatusBadRequest,
		service.ErrCopiesAbovePlan:   http.StatusConflict,
		service.ErrCopiesSingleHost:  http.StatusConflict,
		service.ErrCopiesMySQLNotYet: http.StatusConflict,
		service.ErrCopiesUnknown:     http.StatusConflict,
	}
	for refusal, want := range cases {
		if got := clusterChangeStatus(fmt.Errorf("wrapped: %w", refusal)); got != want {
			t.Errorf("%v: status %d, want %d", refusal, got, want)
		}
	}
}

func TestProjectCreationError_CopiesConflictsAreConflicts(t *testing.T) {
	for _, refusal := range []error{service.ErrCopiesAbovePlan, service.ErrCopiesSingleHost} {
		rec := httptest.NewRecorder()
		if !writeProjectCreationError(rec, fmt.Errorf("create: %w", refusal)) || rec.Code != http.StatusConflict {
			t.Errorf("%v: handled with %d, want 409", refusal, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	if writeProjectCreationError(rec, errors.New("some other error")) && rec.Code == http.StatusConflict {
		t.Error("an unrelated error became a conflict")
	}
}
