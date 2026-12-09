package enforce

import (
	"net/http"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
)

const hideDocument = `{"version":1,"statements":[{"effect":"deny","actions":["*"],"resources":["project/` + testContainer + `","project/` + testContainer + `/*"]}]}`

func hidden() *world {
	return &world{
		attachments: []iam.Attachment{{Managed: "OwnerAccess", Scope: iam.ScopeAll}, {CustomID: "pol-hide", Version: 1, Scope: iam.ScopeAll, DenyBearing: true}},
		document:    []byte(hideDocument),
	}
}

// A caller a deny hides a project from gets, for a read and a write, the exact answer an id that is not there gets.
func TestGate_APolicyDenyOnAProjectAnswersLikeAProjectThatIsNotThere(t *testing.T) {
	paths := map[string]string{
		"read":   projectRead,
		"delete": "/api/projects/" + testContainer,
	}
	for name, path := range paths {
		method := http.MethodGet
		if name == "delete" {
			method = http.MethodDelete
		}
		denied := newCall(hidden(), features.NewStatic(features.IAMEnforce)).serve(method, path, person())
		absent := newCall(&world{attachments: viewer(), missing: true}, features.NewStatic(features.IAMEnforce)).serve(method, path, person())
		if denied.Code != http.StatusNotFound || absent.Code != http.StatusNotFound {
			t.Fatalf("%s: denied %d, absent %d, want 404 for both", name, denied.Code, absent.Code)
		}
		if denied.Body.String() != absent.Body.String() || denied.Header().Get("Content-Type") != absent.Header().Get("Content-Type") {
			t.Errorf("%s: denied %q differs from absent %q", name, denied.Body, absent.Body)
		}
	}
}
