package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/credgen"
)

// A write refused because an undo reset the caller's credentials since the request signed in asks the
// caller to sign in again: 401, never a 500.
func TestIAMAndMemberWritesAnswerAStaleSignInWith401(t *testing.T) {
	stale := fmt.Errorf("hold: %w", credgen.ErrStale)
	writers := map[string]func(http.ResponseWriter, error){
		"iam": writeIAMError,
		"member": func(w http.ResponseWriter, err error) {
			writeOrgMemberChangeError(w, err, "the change could not be made")
		},
		"project add":  writeProjectMemberAddError,
		"project role": writeProjectRoleError,
	}
	for name, write := range writers {
		w := httptest.NewRecorder()
		write(w, stale)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s: a stale sign-in answered %d, want 401", name, w.Code)
		}
		if body := w.Body.String(); body == "" || !strings.Contains(body, "sign in again") || strings.Contains(body, "hold:") {
			t.Fatalf("%s: body %q should ask to sign in again and carry nothing else", name, body)
		}
	}
}
