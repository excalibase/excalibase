//go:build integration

package handler

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// A platform admin mints the token of a service account (the install bootstrap does this for
// svc-auth and svc-graphql). The new token belongs to the service account, so the store holds that
// account's credential generation, not the admin's; the request carries only the admin's.
func TestCreateToken_AdminMintsAServiceAccountToken(t *testing.T) {
	store := pgtest.New(t)
	ctx := credgen.Unchecked(context.Background())
	admin := &domain.User{ID: "user-admin", Username: "admin", Email: "admin@example.com", Role: "platform_admin", Active: true}
	service := &domain.User{ID: "user-svc-auth", Username: "svc-auth", Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	for _, u := range []*domain.User{admin, service} {
		if err := store.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	signedIn, err := store.FindUserByID(context.Background(), admin.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := NewAuthHandler(store, store)
	body := `{"name":"svc-auth","expiresIn":"never","userId":"user-svc-auth","permissions":["projects:info:read"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", bytes.NewBufferString(body))
	session := &domain.AccessToken{TokenHash: "session-admin", UserID: admin.ID, Name: "session", Scopes: auth.ScopeSession}
	req = req.WithContext(auth.Stamp(auth.SetToken(auth.SetUser(req.Context(), signedIn), session), signedIn))
	rec := httptest.NewRecorder()
	h.CreateToken(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin minting a service account token: %d %s", rec.Code, rec.Body)
	}
}
