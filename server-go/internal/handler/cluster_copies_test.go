package handler

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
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

// The plan change is refused before the org moves when a database runs more copies than the plan allows.
func TestUpdateOrgTier_RefusedWhenADatabaseRunsMoreCopiesThanThePlan(t *testing.T) {
	nodes := &fakeNodes{nodes: 3, copiesErr: fmt.Errorf("proj-1 runs 3 copies: %w", service.ErrCopiesAbovePlan)}
	w, _ := consoleTier(t, nodes, consoleAdmin, "org-plan", `{"tier":"FREE","reason":"plan agreed with the customer"}`)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "proj-1") {
		t.Fatalf("got %d %s, want 409 naming the database", w.Code, w.Body.String())
	}
	nodes.copiesErr = nil
	if w, _ := consoleTier(t, nodes, consoleAdmin, "org-plan", `{"tier":"FREE","reason":"plan agreed with the customer"}`); w.Code != http.StatusOK {
		t.Fatalf("nothing in the way: got %d %s", w.Code, w.Body.String())
	}
}
