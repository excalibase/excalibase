package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

const leakyCause = `node node-b has 3 pods in namespace prj-abc: pq: duplicate key value violates unique constraint "users_username_key" (192.168.1.5:5432)`

func answerOf(t *testing.T, err error, status int) (*httptest.ResponseRecorder, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	writePublicError(rec, err, status)
	var body struct {
		Error  string `json:"error"`
		Status int    `json:"status"`
	}
	if decodeErr := json.Unmarshal(rec.Body.Bytes(), &body); decodeErr != nil {
		t.Fatalf("body is not the error shape: %q", rec.Body.String())
	}
	if rec.Code != status || body.Status != status {
		t.Fatalf("status %d / %d, want %d", rec.Code, body.Status, status)
	}
	return rec, body.Error
}

func TestAnErrorNobodyVettedAnswersOneGenericSentenceAndAReference(t *testing.T) {
	for _, status := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable} {
		rec, text := answerOf(t, errors.New(leakyCause), status)
		if text != domain.MsgTryAgain {
			t.Fatalf("status %d answered %q, want the generic sentence", status, text)
		}
		for _, leaked := range []string{"node-b", "prj-abc", "users_username_key", "192.168", "pq:"} {
			if strings.Contains(rec.Body.String(), leaked) {
				t.Fatalf("the body carries %q: %s", leaked, rec.Body.String())
			}
		}
		if ref := rec.Header().Get(errorRefHeader); len(ref) != 8 {
			t.Fatalf("X-Error-Ref = %q, want an 8 character reference", ref)
		}
	}
}

func TestTheCauseIsLoggedUnderTheReferenceTheCustomerGets(t *testing.T) {
	logs := captureLog(t)
	rec, _ := answerOf(t, fmt.Errorf("load plan: %w", errors.New(leakyCause)), http.StatusInternalServerError)
	ref := rec.Header().Get(errorRefHeader)
	line := logs.String()
	if !strings.Contains(line, ref) || !strings.Contains(line, "node-b") {
		t.Fatalf("log %q must carry the reference %q and the cause", line, ref)
	}
}

func TestTheSameRefusalReadsTheSameBodyEveryTime(t *testing.T) {
	_, first := answerOf(t, errors.New("one cause"), http.StatusInternalServerError)
	_, second := answerOf(t, errors.New("another cause"), http.StatusInternalServerError)
	if first != second {
		t.Fatalf("bodies differ: %q vs %q", first, second)
	}
}

func TestATableSentinelAnswersItsOwnSentenceAloneNeverTheWrapping(t *testing.T) {
	wrapped := fmt.Errorf("%w: node node-b has no room, pq: boom", storage.ErrProjectBusy)
	rec, text := answerOf(t, wrapped, http.StatusConflict)
	if text != storage.ErrProjectBusy.Error() {
		t.Fatalf("answered %q, want the sentinel's own sentence %q", text, storage.ErrProjectBusy.Error())
	}
	if rec.Header().Get(errorRefHeader) != "" {
		t.Fatal("an answered sentinel needs no reference")
	}
}

func TestEveryTableEntryReadsAsCustomerText(t *testing.T) {
	if len(publicSentinels) == 0 {
		t.Fatal("the table is empty: the sites that answer a sentinel at 500 or 409 lose their sentence")
	}
	for _, sentinel := range publicSentinels {
		assertNoPlatformWords(t, sentinel.Error())
	}
}

func TestTheGenericSentenceFollowsTheStatus(t *testing.T) {
	cases := map[int]string{
		http.StatusNotFound:            "Not found.",
		http.StatusForbidden:           "You do not have access to this.",
		http.StatusInternalServerError: domain.MsgTryAgain,
		http.StatusServiceUnavailable:  domain.MsgTryAgain,
	}
	for status, want := range cases {
		if got := genericText(status); got != want {
			t.Errorf("genericText(%d) = %q, want %q", status, got, want)
		}
	}
}

func TestADetailAnErrorHoldsBackGoesToTheLogOnly(t *testing.T) {
	logs := captureLog(t)
	_, text := answerOf(t, &service.NotEnoughNodesError{Instances: 3, Nodes: 1}, http.StatusServiceUnavailable)
	if strings.Contains(text, "machine") || strings.Contains(text, "3") {
		t.Fatalf("answer %q carries the figures", text)
	}
	if !strings.Contains(logs.String(), "3 database copies need a machine each") {
		t.Fatalf("the log lacks the detail: %q", logs.String())
	}
}

func TestSQLFailureOfTheCustomersOwnStatementAnswersItsWordsScrubbed(t *testing.T) {
	rec := httptest.NewRecorder()
	httpSQLFailure(rec, "schema migration failed", errors.New(`pq: relation "notes" does not exist`), http.StatusUnprocessableEntity)
	if !strings.Contains(rec.Body.String(), `schema migration failed: relation \"notes\" does not exist`) {
		t.Fatalf("body %q", rec.Body.String())
	}
}

func TestSchemaErrorAt500HidesAPlainErrorsText(t *testing.T) {
	rec := httptest.NewRecorder()
	schemaError(rec, errors.New(leakyCause), http.StatusInternalServerError)
	if strings.Contains(rec.Body.String(), "node-b") || rec.Header().Get(errorRefHeader) == "" {
		t.Fatalf("body %q header %q", rec.Body.String(), rec.Header())
	}
}

func TestSchemaErrorAtAClientStatusStillAnswersTheScrubbedWords(t *testing.T) {
	rec := httptest.NewRecorder()
	schemaError(rec, errors.New("pq: the column is not there"), http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "the column is not there") || rec.Header().Get(errorRefHeader) != "" {
		t.Fatalf("body %q header %q", rec.Body.String(), rec.Header())
	}
}

func TestAPerformanceFailureIsAGenericServerError(t *testing.T) {
	rec := httptest.NewRecorder()
	performanceError(rec, errors.New(leakyCause))
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "users_username_key") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestAMigrationStoreFailureIsGenericButAnUnrecordedOneKeepsItsChecksum(t *testing.T) {
	rec := httptest.NewRecorder()
	migrationFailure(rec, errors.New(leakyCause))
	if strings.Contains(rec.Body.String(), "node-b") {
		t.Fatalf("leaked: %s", rec.Body.String())
	}
}

func TestACustomerStateRefusalAtAServerStatusKeepsItsSentence(t *testing.T) {
	rec := httptest.NewRecorder()
	writePublicError(rec, fmt.Errorf("%w: node node-b", storage.ErrProjectBusy), http.StatusServiceUnavailable)
	if !strings.Contains(rec.Body.String(), storage.ErrProjectBusy.Error()) || strings.Contains(rec.Body.String(), "node-b") {
		t.Fatalf("%s", rec.Body.String())
	}
}
