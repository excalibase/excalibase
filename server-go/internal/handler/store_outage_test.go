package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A platform database that cannot answer is a retry for the caller, never a 500 that reads as a verdict.
func TestAStoreOutageIsA503WithRetryAfter(t *testing.T) {
	outage := fmt.Errorf("check the creator: %w", storage.ErrPoolBusy)
	for name, write := range map[string]func(http.ResponseWriter){
		"s3 keys":    func(w http.ResponseWriter) { writeS3KeyError(w, "list", outage) },
		"git builds": func(w http.ResponseWriter) { writeSiteGitError(w, outage) },
	} {
		recorder := httptest.NewRecorder()
		write(recorder)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d, Retry-After %q; want 503 with Retry-After", name, recorder.Code, recorder.Header().Get("Retry-After"))
		}
	}
}

// The token list asks the standing check and answers 503 when that cannot read; the route is the thing under test.
func TestTokenListingAnswers503WhenTheStandingCheckIsUnavailable(t *testing.T) {
	standing := fixedStanding{err: fmt.Errorf("check the creator: %w", storage.ErrPoolBusy)}
	if code, listed := listedTokens(t, standing); code != http.StatusServiceUnavailable || len(listed) != 0 {
		t.Errorf("token listing: %d %+v; want 503", code, listed)
	}
}
