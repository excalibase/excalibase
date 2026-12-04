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
		service.ErrInvalidCopies:    http.StatusBadRequest,
		service.ErrCopiesAbovePlan:  http.StatusConflict,
		service.ErrCopiesSingleHost: http.StatusConflict,
		service.ErrCopiesUnknown:    http.StatusConflict,
		// The copies changed and are recorded; only the read address did not follow.
		service.ErrReadAddressNotFollowed: http.StatusConflict,
	}
	for refusal, want := range cases {
		if got := clusterChangeStatus(fmt.Errorf("wrapped: %w", refusal)); got != want {
			t.Errorf("%v: status %d, want %d", refusal, got, want)
		}
	}
}

// The caller is told, in words, to send the same change again.
func TestWriteClusterChangeError_ANotFollowedReadAddressNamesTheRetry(t *testing.T) {
	rec := httptest.NewRecorder()
	writeClusterChangeError(rec, "proj-1", "copies change", fmt.Errorf("wrapped: %w", service.ErrReadAddressNotFollowed))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "send the same change again") {
		t.Errorf("got %d %s, want 409 naming the retry", rec.Code, rec.Body.String())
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

// A copy count the engine does not run, or one asked for while the choice is off, is the caller's to fix.
func TestProjectCreationError_ABadCopyCountIsABadRequest(t *testing.T) {
	for _, refusal := range []error{service.ErrInvalidCopies, service.ErrCopiesNotEnabled} {
		rec := httptest.NewRecorder()
		if !writeProjectCreationError(rec, fmt.Errorf("create: %w", refusal)) || rec.Code != http.StatusBadRequest {
			t.Errorf("%v: handled with %d, want 400", refusal, rec.Code)
		}
		rec = httptest.NewRecorder()
		writeAddDatabaseError(rec, "p-1", fmt.Errorf("add: %w", refusal))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("add database, %v: %d, want 400", refusal, rec.Code)
		}
	}
}

// EXC-955: what a read-only login request answers.
func TestClusterChangeStatus_ReaderLogin(t *testing.T) {
	for _, refusal := range []error{service.ErrReaderLoginExists, service.ErrReaderLoginOff, service.ErrReaderLoginRolesPending} {
		if got := clusterChangeStatus(fmt.Errorf("wrapped: %w", refusal)); got != http.StatusConflict {
			t.Errorf("%v: status %d, want 409", refusal, got)
		}
	}
}

// A copies check that could not run is not a conflict, and says nothing of why.
func TestUpdateOrgTier_ACopiesCheckThatFailsRefusesWithoutDetail(t *testing.T) {
	nodes := &fakeNodes{nodes: 3, copiesErr: fmt.Errorf("%w: read org rows: connection refused 10.0.0.5", service.ErrCopiesUnknown)}
	w, _ := consoleTier(t, nodes, consoleAdmin, "org-plan", `{"tier":"FREE","reason":"plan agreed with the customer"}`)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), "10.0.0.5") {
		t.Fatalf("got %d %s, want 503 with no internal detail", w.Code, w.Body.String())
	}
}

func TestReaderLoginBodyShowsThePasswordOnceAndIsNeverCached(t *testing.T) {
	rec := httptest.NewRecorder()
	writeReaderLogin(rec, &service.ReaderLogin{Username: "excalibase_reader", Password: "s3cret-value"})
	if rec.Code != http.StatusCreated || rec.Header().Get("Cache-Control") != "no-store" ||
		!strings.Contains(rec.Body.String(), `"password":"s3cret-value"`) || !strings.Contains(rec.Body.String(), `"username":"excalibase_reader"`) {
		t.Fatalf("%d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}
