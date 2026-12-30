package handler

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// answeredOverABreak is a write's answer when the platform database broke while it was made.
func answeredOverABreak(answer func(http.ResponseWriter)) *httptest.ResponseRecorder {
	broken := uint64(0)
	wrapped := middleware.TryAgainWhenDatabaseBreaks(func() uint64 { return broken })(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			broken++
			answer(w)
		}))
	got := httptest.NewRecorder()
	wrapped.ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/x", nil))
	return got
}

// EXC-1447: a sentence that names what is left for the customer to clean up is not replaced.
func TestTheSentenceThatNamesWhatToCleanUpIsKeptOverABreak(t *testing.T) {
	for name, c := range map[string]struct {
		answer func(http.ResponseWriter)
		kept   string
	}{
		"template leftovers": {func(w http.ResponseWriter) {
			writeTemplateError(w, &service.TemplateRollbackError{Remaining: []string{"shop-db", "shop-web"}})
		}, "could not remove shop-db, shop-web; delete them and deploy again"},
		"access keys left": {func(w http.ResponseWriter) {
			writeSweepFailure(w, "password changed", "u1", auth.ErrAccessTokensNotEnded)
		}, "revoke them on the access keys page"},
		"sessions left": {func(w http.ResponseWriter) {
			writeSweepFailure(w, "password changed", "u1", errors.New("sessions"))
		}, "to sign them out"},
		"apps to check": {func(w http.ResponseWriter) {
			writeDeprovisionError(w, service.ErrDeletionStopFailed)
		}, "check them, then retry the request"},
	} {
		got := answeredOverABreak(c.answer)
		for header := range got.Header() {
			if header != "Content-Type" && header != "Set-Cookie" {
				t.Errorf("%s: the answer carries %s", name, header)
			}
		}
		if got.Code != http.StatusInternalServerError || !strings.Contains(got.Body.String(), c.kept) ||
			got.Header().Get("Retry-After") != "" {
			t.Errorf("%s: %d %v %s", name, got.Code, got.Header(), got.Body)
		}
	}
	// Any other sentence of the same writers still says nothing true over a break.
	got := answeredOverABreak(func(w http.ResponseWriter) { writeTemplateError(w, errors.New("dial tcp")) })
	if got.Code != http.StatusServiceUnavailable || !strings.Contains(got.Body.String(), "check whether the change was applied") {
		t.Errorf("an ordinary failure: %d %s", got.Code, got.Body)
	}
}
