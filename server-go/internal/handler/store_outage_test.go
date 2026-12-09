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
		"s3 keys":       func(w http.ResponseWriter) { writeS3KeyError(w, "list", outage) },
		"git builds":    func(w http.ResponseWriter) { writeSiteGitError(w, outage) },
		"token listing": func(w http.ResponseWriter) { _ = writeStoreOutage(w, outage) },
	} {
		recorder := httptest.NewRecorder()
		write(recorder)
		if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") == "" {
			t.Errorf("%s: %d, Retry-After %q; want 503 with Retry-After", name, recorder.Code, recorder.Header().Get("Retry-After"))
		}
	}
}
