package mcpserver

import (
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sites"
)

// EXC-1447: a break answered 503 is not an install without sites: the agent reads what may have been saved.
func TestASiteToolOverABrokenDatabaseKeepsItsSentence(t *testing.T) {
	// The last is a gate's own refusal, which keeps its words over a break.
	for _, sentence := range []string{dbconn.Lost, domain.MsgNotJudged, "service temporarily unavailable"} {
		broken := &RouteError{Status: http.StatusServiceUnavailable, Message: sentence}
		for name, got := range map[string]error{"site": siteFailure(broken), "domain": domainFailure(broken)} {
			if !strings.Contains(got.Error(), sentence) {
				t.Errorf("%s: %v", name, got)
			}
		}
	}
	none := &RouteError{Status: http.StatusServiceUnavailable, Message: sites.ErrSitesUnavailable.Error()}
	if got := siteFailure(none); got.Error() != sitesUnavailableMessage {
		t.Errorf("an install without sites: %v", got)
	}
}
