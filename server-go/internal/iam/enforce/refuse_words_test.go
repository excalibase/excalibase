package enforce

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// EXC-1070: a refusal is a sentence that is true for a person's role and for a limited token or key alike.
func TestARefusalOfRightsIsSaidInASentence(t *testing.T) {
	rec := httptest.NewRecorder()
	refuse(rec, http.StatusForbidden)
	want := `{"error":"You do not have permission to do this with this sign-in, token or key.","code":"forbidden"}`
	if rec.Code != http.StatusForbidden || rec.Body.String() != want {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}
