//go:build integration

package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/go-chi/chi/v5"
)

const (
	isolationOrg     = "org-isolation"
	isolationRoute   = "/api/admin/service-accounts"
	customerAccount  = "billing-bot"
	bootstrapSetupID = "bootstrap-token-0123456789abcdef0123456789abcdef"
)

type isolationFixture struct {
	store    *postgres.Store
	router   chi.Router
	customer *domain.ServiceAccount
	keyID    string
}

// newIsolationFixture makes a platform admin, a customer org and a customer service account with one key,
// and mounts the platform's service account routes as that admin.
func newIsolationFixture(t *testing.T, customerName string) *isolationFixture {
	t.Helper()
	store := pgstore.New(t)
	ctx := credgen.Unchecked(context.Background())
	admin := &domain.User{ID: "admin-iso", Username: testutil.FixtureToken("iso-admin"), Email: "admin-iso@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "platform_admin", Active: true, Kind: domain.UserKindHuman}
	owner := &domain.User{ID: "owner-iso", Username: testutil.FixtureToken("iso-owner"), Email: "owner-iso@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true, Kind: domain.UserKindHuman}
	for _, user := range []*domain.User{admin, owner} {
		if err := store.CreateUser(ctx, user); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateOrgWithOwner(ctx, &domain.Org{ID: isolationOrg, Name: "Isolation", Slug: "isolation", Tier: domain.Free, OwnerID: owner.ID}, 0); err != nil {
		t.Fatal(err)
	}
	account, err := store.CreateServiceAccount(ctx, storage.ServiceAccountDraft{OrgID: isolationOrg, Name: customerName})
	if err != nil {
		t.Fatal(err)
	}
	key, err := auth.GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateServiceAccountKey(ctx, storage.ServiceAccountKeyDraft{OrgID: isolationOrg, ServiceAccountID: account.ID, CreatedBy: owner.ID,
		KeyID: key.KeyID, SecretHash: auth.HashAccessKeySecret(key.Secret), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	handler := NewServiceAccountHandler(store, store, nil)
	router := chi.NewRouter()
	router.Route(isolationRoute, func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx := auth.SetToken(auth.SetUser(req.Context(), admin), &domain.AccessToken{Name: "iso-admin"})
				next.ServeHTTP(w, req.WithContext(ctx))
			})
		})
		handler.Routes(r)
	})
	return &isolationFixture{store: store, router: router, customer: account, keyID: key.KeyID}
}

func (f *isolationFixture) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	f.router.ServeHTTP(rec, req)
	return rec
}

func (f *isolationFixture) customerStillHasItsKey(t *testing.T) {
	t.Helper()
	accounts, err := f.store.ListServiceAccounts(credgen.Unchecked(context.Background()), isolationOrg)
	if err != nil || len(accounts) != 1 || accounts[0].ID != f.customer.ID {
		t.Fatalf("the customer's account changed: %+v, %v", accounts, err)
	}
	if keys, err := f.store.ListServiceAccountKeys(credgen.Unchecked(context.Background()), isolationOrg, f.customer.ID); err != nil || len(keys) != 1 || keys[0].KeyID != f.keyID || keys[0].IsRevoked() {
		t.Fatalf("the customer's key changed: %+v, %v", keys, err)
	}
}

func TestPlatformServiceAccountListOmitsCustomerAccounts(t *testing.T) {
	f := newIsolationFixture(t, customerAccount)
	if rec := f.do(http.MethodPost, isolationRoute+"/", `{"name":"svc-graphql"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create platform principal: %d %s", rec.Code, rec.Body.String())
	}

	rec := f.do(http.MethodGet, isolationRoute+"/", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}
	var listed []domain.User
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].Username != "svc-graphql" {
		t.Fatalf("the platform list holds %+v, want only svc-graphql", listed)
	}
	if strings.Contains(rec.Body.String(), customerAccount) || strings.Contains(rec.Body.String(), f.customer.ID) {
		t.Fatalf("the platform list names a customer account: %s", rec.Body.String())
	}
	if got := f.do(http.MethodGet, isolationRoute+"/"+customerAccount+"/tokens", ""); got.Code != http.StatusNotFound {
		t.Fatalf("the platform token list by a customer account's name answered %d", got.Code)
	}
	if got := f.do(http.MethodDelete, isolationRoute+"/"+customerAccount, ""); got.Code != http.StatusNotFound {
		t.Fatalf("a platform delete by a customer account's name answered %d", got.Code)
	}
	f.customerStillHasItsKey(t)
}

func TestCustomerServiceAccountNamedSvcBootstrapIsNotAdopted(t *testing.T) {
	f := newIsolationFixture(t, auth.BootstrapServiceName)
	ctx := credgen.Unchecked(context.Background())

	if err := auth.AdoptBootstrapServiceToken(ctx, f.store, f.store, bootstrapSetupID, []string{"service-tokens:manage:svc-auth", "vault:init"}); err != nil {
		t.Fatalf("adopt the bootstrap token: %v", err)
	}
	principal, err := f.store.FindUserByUsername(ctx, auth.BootstrapServiceName)
	if err != nil || principal == nil || !principal.IsService() {
		t.Fatalf("the platform's own principal: %+v, %v", principal, err)
	}
	if held, err := f.store.ListTokensByUser(ctx, principal.ID); err != nil || len(held) != 1 {
		t.Fatalf("the platform principal holds %d tokens, %v", len(held), err)
	}
	f.customerStillHasItsKey(t)

	rec := f.do(http.MethodPost, isolationRoute+"/", `{"name":"`+auth.BootstrapServiceName+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("the idempotent create answered %d %s", rec.Code, rec.Body.String())
	}
	var created domain.User
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID != principal.ID {
		t.Fatalf("the create answered %s, want the platform principal %s", rec.Body.String(), principal.ID)
	}
	f.customerStillHasItsKey(t)
}
