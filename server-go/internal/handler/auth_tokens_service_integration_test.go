//go:build integration

package handler

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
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

// The admin's own credentials were reset after the request authenticated (an undone change of
// address): the request may no longer make any credential, a service account's included.
func TestCreateToken_AStaleAdminCannotMintAServiceAccountToken(t *testing.T) {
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
	if _, err := store.DB().ExecContext(context.Background(), `UPDATE users SET credential_generation = credential_generation + 1 WHERE id = $1`, admin.ID); err != nil {
		t.Fatal(err)
	}
	h := NewAuthHandler(store, store)
	body := `{"name":"svc-auth","expiresIn":"never","userId":"user-svc-auth","permissions":["projects:info:read"]}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", bytes.NewBufferString(body))
	session := &domain.AccessToken{TokenHash: "session-admin", UserID: admin.ID, Name: "session", Scopes: auth.ScopeSession}
	req = req.WithContext(auth.Stamp(auth.SetToken(auth.SetUser(req.Context(), signedIn), session), signedIn))
	rec := httptest.NewRecorder()
	h.CreateToken(rec, req)
	if rec.Code == http.StatusCreated {
		t.Fatalf("a stale admin minted a service account token: %s", rec.Body)
	}
	var count int
	if err := store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM access_tokens WHERE user_id = $1`, service.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("%d tokens stored for the service account", count)
	}
}

func tokenMakerOf(t *testing.T, store interface {
	DB() *sql.DB
}, hash string) string {
	t.Helper()
	var maker sql.NullString
	if err := store.DB().QueryRowContext(context.Background(), `SELECT root_maker FROM access_tokens WHERE token_hash = $1`, hash).Scan(&maker); err != nil {
		t.Fatal(err)
	}
	return maker.String
}

// The token an admin mints for a service account records the admin, so the undo of the admin's change of
// address takes it; one the account mints for itself records nobody.
func TestCreateToken_ATokenMintedForAServiceAccountRecordsItsMaker(t *testing.T) {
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
	req := httptest.NewRequest(http.MethodPost, "/api/auth/tokens", bytes.NewBufferString(`{"name":"svc-auth","expiresIn":"never","userId":"user-svc-auth","permissions":["projects:info:read"]}`))
	session := &domain.AccessToken{TokenHash: "session-admin", UserID: admin.ID, Name: "session", Scopes: auth.ScopeSession}
	req = req.WithContext(auth.Stamp(auth.SetToken(auth.SetUser(req.Context(), signedIn), session), signedIn))
	rec := httptest.NewRecorder()
	h.CreateToken(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin minting a service account token: %d %s", rec.Code, rec.Body)
	}
	var made int
	if err := store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM access_tokens WHERE user_id = $1 AND root_maker = $2`, service.ID, admin.ID).Scan(&made); err != nil {
		t.Fatal(err)
	}
	if made != 1 {
		t.Fatalf("%d tokens of the service account record the admin as their maker, want 1", made)
	}
}

// A legacy token is rotated by creating its replacement and retiring it: the replacement answers to whoever
// made the old one, so rotating does not wash a token clean of its maker.
func TestRotateToken_AReplacementAnswersToTheMakerOfTheTokenItReplaces(t *testing.T) {
	store := pgtest.New(t)
	ctx := credgen.Unchecked(context.Background())
	service := &domain.User{ID: "user-svc-auth", Username: "svc-auth", Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	if err := store.CreateUser(ctx, service); err != nil {
		t.Fatal(err)
	}
	old := &domain.AccessToken{TokenHash: "old-legacy", TokenPrefix: "x", UserID: service.ID, Name: "t", Scopes: auth.ScopeRead}
	if err := store.CreateToken(credgen.WithMadeBy(ctx, "user-admin"), old); err != nil {
		t.Fatal(err)
	}
	stored, err := store.FindByTokenHash(context.Background(), "old-legacy")
	if err != nil || stored == nil {
		t.Fatalf("read the old token: %v", err)
	}
	signedIn, err := store.FindUserByID(context.Background(), service.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := NewAuthHandler(store, store)
	_, fresh, _, err := h.reissueToken(auth.Stamp(context.Background(), signedIn), stored, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := tokenMakerOf(t, store, fresh.TokenHash); got != "user-admin" {
		t.Fatalf("the replacement records maker %q, want user-admin", got)
	}
}

// Rotating through a token the mover made keeps the mover as the maker, even when the token rotated was
// made by another admin: the undo of the mover takes the replacement.
func TestRotateToken_ARotationThroughATokenTheMoverMadeAnswersToTheMover(t *testing.T) {
	store := pgtest.New(t)
	ctx := credgen.Unchecked(context.Background())
	service := &domain.User{ID: "user-svc-auth", Username: "svc-auth", Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	if err := store.CreateUser(ctx, service); err != nil {
		t.Fatal(err)
	}
	old := &domain.AccessToken{TokenHash: "old-by-other", TokenPrefix: "x", UserID: service.ID, Name: "t", Scopes: auth.ScopeRead}
	if err := store.CreateToken(credgen.WithMadeBy(ctx, "user-other-admin"), old); err != nil {
		t.Fatal(err)
	}
	stored, err := store.FindByTokenHash(context.Background(), "old-by-other")
	if err != nil || stored == nil {
		t.Fatalf("read the old token: %v", err)
	}
	signedIn, err := store.FindUserByID(context.Background(), service.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := NewAuthHandler(store, store)
	viaMoverToken := credgen.WithMadeBy(auth.Stamp(context.Background(), signedIn), "user-mover")
	_, fresh, _, err := h.reissueToken(viaMoverToken, stored, 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := tokenMakerOf(t, store, fresh.TokenHash); got != "user-mover" {
		t.Fatalf("the replacement records maker %q, want user-mover", got)
	}
}

// A rotation that carries the old token's maker holds the old token: when it is already gone the rotation is refused
// and no replacement is left answering to that maker.
func TestRotateToken_ARotationOfATokenThatIsGoneIsRefused(t *testing.T) {
	store := pgtest.New(t)
	ctx := credgen.Unchecked(context.Background())
	service := &domain.User{ID: "user-svc-auth", Username: "svc-auth", Role: "platform_admin", Active: true, Kind: domain.UserKindService}
	if err := store.CreateUser(ctx, service); err != nil {
		t.Fatal(err)
	}
	old := &domain.AccessToken{TokenHash: "old-gone", TokenPrefix: "x", UserID: service.ID, Name: "t", Scopes: auth.ScopeRead}
	if err := store.CreateToken(credgen.WithMadeBy(ctx, "user-admin"), old); err != nil {
		t.Fatal(err)
	}
	stored, err := store.FindByTokenHash(context.Background(), "old-gone")
	if err != nil || stored == nil {
		t.Fatalf("read the old token: %v", err)
	}
	if err := store.DeleteToken(context.Background(), "old-gone"); err != nil {
		t.Fatal(err)
	}
	signedIn, err := store.FindUserByID(context.Background(), service.ID)
	if err != nil {
		t.Fatal(err)
	}
	h := NewAuthHandler(store, store)
	if _, _, _, err := h.reissueToken(auth.Stamp(context.Background(), signedIn), stored, 0); !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("rotating a token that is gone returned %v, want ErrStale", err)
	}
	var left int
	if err := store.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM access_tokens WHERE root_maker = 'user-admin'`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d tokens answer to the maker after a refused rotation (err %v)", left, err)
	}
}
