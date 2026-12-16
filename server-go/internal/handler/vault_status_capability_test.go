package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

const (
	vaultStatusPath = "/api/vault/status"
	keyKMSUnseal    = "kmsUnseal"
	statusProvider  = "plaintext"
	keyUnsealMethod = "unsealProvider"
)

// statusAs serves GET /api/vault/status as the given caller (nil user and nil token = anonymous).
func statusAs(t *testing.T, user *domain.User, token *domain.AccessToken) map[string]any {
	t.Helper()
	h, _ := kmsVaultHandler(t, prefixEncrypter{})
	h.SetUnsealProvider(statusProvider)
	req := httptest.NewRequest(http.MethodGet, vaultStatusPath, nil)
	ctx := req.Context()
	if user != nil {
		ctx = auth.SetUser(ctx, user)
	}
	if token != nil {
		ctx = auth.SetToken(ctx, token)
	}
	w := httptest.NewRecorder()
	h.Status(w, req.WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("status: %d", w.Code)
	}
	var body map[string]any
	if err := json.NewDecoder(w.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return body
}

func requireSealStateOnly(t *testing.T, body map[string]any) {
	t.Helper()
	if len(body) != 2 {
		t.Fatalf("want only initialized and sealed, got %v", body)
	}
}

func TestStatusDetailsForACapabilityTokenHoldingVaultStatus(t *testing.T) {
	user := &domain.User{ID: "svc", Username: "svc-bootstrap", Role: "user", Active: true}
	granted := &domain.AccessToken{Permissions: []string{"vault:status"}}
	body := statusAs(t, user, granted)
	if body[keyKMSUnseal] != true || body[keyUnsealMethod] != statusProvider {
		t.Fatalf("a token holding vault:status must see the details, got %v", body)
	}
}

func TestStatusSealStateOnlyWithoutTheCapability(t *testing.T) {
	user := &domain.User{ID: "svc", Username: "svc-bootstrap", Role: "user", Active: true}
	other := &domain.AccessToken{Permissions: []string{"vault:init"}}
	requireSealStateOnly(t, statusAs(t, user, other))
	requireSealStateOnly(t, statusAs(t, nil, nil))
	session := &domain.AccessToken{Scopes: auth.ScopeSession}
	requireSealStateOnly(t, statusAs(t, &domain.User{ID: "u", Role: "user", Active: true}, session))
}

func TestStatusDetailsStillForAPlatformAdmin(t *testing.T) {
	admin := &domain.User{ID: "a", Username: "admin", Role: "platform_admin", Active: true}
	body := statusAs(t, admin, &domain.AccessToken{Scopes: auth.ScopeSession})
	if body[keyKMSUnseal] != true {
		t.Fatalf("an admin must still see the details, got %v", body)
	}
}
