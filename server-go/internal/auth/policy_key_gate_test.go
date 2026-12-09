package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestPolicyKeyFailsUnrestrictedGate(t *testing.T) {
	full := &domain.AccessToken{KeyID: "EXCKA", UserID: "u1"}
	narrowed := &domain.AccessToken{KeyID: "EXCKA", UserID: "u1", PolicyRef: "policy-1"}
	if !IsUnrestrictedCredential(full) {
		t.Fatal("a key with no scope, binding or policy is the user's full credential")
	}
	if IsUnrestrictedCredential(narrowed) {
		t.Fatal("a key narrowed by a policy passed the unrestricted check")
	}
}

func TestPolicyKeyIsRefusedByTheUnrestrictedWriteGate(t *testing.T) {
	token := &domain.AccessToken{KeyID: "EXCKA", UserID: "u1", PolicyRef: "policy-1"}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), tokenKey, token))
	rec := httptest.NewRecorder()
	RequireUnrestrictedCredentialForWrites(okHandler()).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("a policy key's write answered %d, want 403", rec.Code)
	}
}
