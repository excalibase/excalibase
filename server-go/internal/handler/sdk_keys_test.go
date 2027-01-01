package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sdkkeys"
)

type fakeSDKKeys struct {
	created   []sdkkeys.CreateRequest
	revoked   []int64
	listErr   error
	revokeErr error
	createFn  func() (*sdkkeys.CreatedKey, error)
	calls     []string
}

func (f *fakeSDKKeys) List(_ context.Context, orgSlug, projectID string) ([]sdkkeys.Key, error) {
	f.calls = append(f.calls, "list "+orgSlug+"/"+projectID)
	if f.listErr != nil {
		return nil, f.listErr
	}
	return []sdkkeys.Key{
		{ID: 7, KeyPrefix: "abc", KeyType: "publishable", Name: "web"},
		{ID: 9, KeyPrefix: "sec", KeyType: "secret", Name: "server"},
	}, nil
}

func (f *fakeSDKKeys) Create(_ context.Context, orgSlug, projectID string, req sdkkeys.CreateRequest) (*sdkkeys.CreatedKey, error) {
	f.calls = append(f.calls, "create "+orgSlug+"/"+projectID)
	f.created = append(f.created, req)
	if f.createFn != nil {
		return f.createFn()
	}
	return &sdkkeys.CreatedKey{Key: sdkkeys.Key{ID: 8, KeyPrefix: "xyz", KeyType: req.KeyType, Name: req.Name}, Plaintext: "esk_sec_live_xyz"}, nil
}

func (f *fakeSDKKeys) Revoke(_ context.Context, orgSlug, projectID string, keyID int64) error {
	f.calls = append(f.calls, "revoke "+orgSlug+"/"+projectID)
	if f.revokeErr != nil {
		return f.revokeErr
	}
	f.revoked = append(f.revoked, keyID)
	return nil
}

type sdkKeyAudit struct {
	entries []*domain.AuditEntry
	err     error
}

func (a *sdkKeyAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	a.entries = append(a.entries, entry)
	return a.err
}

type sdkKeyOrgs struct{ orgs map[string]*domain.Org }

func (s sdkKeyOrgs) FindOrgByID(_ context.Context, id string) (*domain.Org, error) {
	return s.orgs[id], nil
}

func newSDKKeysRouter(keys SDKKeyManager) (chi.Router, *sdkKeyAudit) {
	return newSDKKeysRouterAs(keys, domain.OrgRoleAdmin)
}

func newSDKKeysRouterAs(keys SDKKeyManager, role string) (chi.Router, *sdkKeyAudit) {
	instances := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{
		"proj-a":      {ProjectID: "proj-a", OrgID: "org-1"},
		"proj-orphan": {ProjectID: "proj-orphan", OrgID: "org-gone"},
	}}
	audit := &sdkKeyAudit{}
	h := NewSDKKeysHandler(keys, instances, sdkKeyOrgs{orgs: map[string]*domain.Org{"org-1": {ID: "org-1", Slug: "acme"}}}, audit, &fakeSDKLedger{})
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), &domain.User{ID: "dev-1"})))
		})
	})
	r.Use(callerWithProjectRole(role))
	r.Route("/api/projects/{projectId}/sdk-keys", h.Routes)
	return r, audit
}

func TestSDKKeysCreateShowsTheKeyOnceAndAuditsOnlyItsPrefix(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, audit := newSDKKeysRouter(keys)

	w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"server","keyType":"secret"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Error("a response carrying a key must not be cached")
	}
	var created sdkkeys.CreatedKey
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.Plaintext != "esk_sec_live_xyz" || keys.calls[0] != "create acme/proj-a" {
		t.Fatalf("created %+v via %v", created, keys.calls)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "sdk_key.create" || audit.entries[0].UserID != "dev-1" ||
		strings.Contains(audit.entries[0].Details, "esk_") || !strings.Contains(audit.entries[0].Details, "xyz") {
		t.Fatalf("audit: %+v", audit.entries)
	}
}

func TestSDKKeysCreateValidatesTheRequest(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouter(keys)
	for _, body := range []string{`not json`, `{"name":"x","keyType":"admin"}`, `{"name":"` + strings.Repeat("n", 101) + `","keyType":"secret"}`} {
		if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", body, w.Code)
		}
	}
	if len(keys.created) != 0 {
		t.Fatal("an invalid request reached auth")
	}
}

// The name limit counts characters, as Studio does, not bytes.
func TestSDKKeysNameLengthCountsCharacters(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouter(keys)
	accented := `{"name":"` + strings.Repeat("é", 100) + `","keyType":"secret"}`
	if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", accented); w.Code != http.StatusCreated {
		t.Errorf("100 accented characters: got %d %s, want 201", w.Code, w.Body.String())
	}
	tooLong := `{"name":"` + strings.Repeat("é", 101) + `","keyType":"secret"}`
	if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", tooLong); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "100 characters") {
		t.Errorf("101 accented characters: got %d %s, want 400 naming the limit", w.Code, w.Body.String())
	}
}

func TestSDKKeysListAndRevoke(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, audit := newSDKKeysRouter(keys)

	w := doRequest(r, "GET", "/api/projects/proj-a/sdk-keys/", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"keyPrefix":"abc"`) || strings.Contains(w.Body.String(), "plaintext") {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/7", ""); w.Code != http.StatusNoContent {
		t.Fatalf("revoke: %d %s", w.Code, w.Body.String())
	}
	if len(keys.revoked) != 1 || keys.revoked[0] != 7 || audit.entries[0].Action != "sdk_key.revoke" {
		t.Fatalf("revoked %v audit %+v", keys.revoked, audit.entries)
	}
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/abc", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("bad id: %d", w.Code)
	}
}

func TestSDKKeysUnknownProjectOrOrgIsRefused(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouter(keys)
	if w := doRequest(r, "GET", "/api/projects/proj-missing/sdk-keys/", ""); w.Code != http.StatusNotFound {
		t.Errorf("unknown project: %d", w.Code)
	}
	if w := doRequest(r, "POST", "/api/projects/proj-missing/sdk-keys/", `{"keyType":"secret"}`); w.Code != http.StatusNotFound {
		t.Errorf("create in an unknown project: %d", w.Code)
	}
	if w := doRequest(r, "DELETE", "/api/projects/proj-missing/sdk-keys/7", ""); w.Code != http.StatusNotFound {
		t.Errorf("revoke in an unknown project: %d", w.Code)
	}
	if w := doRequest(r, "GET", "/api/projects/proj-orphan/sdk-keys/", ""); w.Code != http.StatusInternalServerError {
		t.Errorf("project without an org: %d", w.Code)
	}
	if len(keys.calls) != 0 {
		t.Fatal("auth was called for a project that could not be resolved")
	}
}

func TestSDKKeysMapsAuthFailures(t *testing.T) {
	cases := map[error]int{
		sdkkeys.ErrAuthUnavailable: http.StatusServiceUnavailable,
		&sdkkeys.RefusedError{Status: http.StatusBadRequest, Message: "bad"}: http.StatusBadRequest,
		&sdkkeys.RefusedError{Status: http.StatusForbidden, Message: "no"}:   http.StatusServiceUnavailable,
		errors.New("boom"): http.StatusInternalServerError,
	}
	for cause, want := range cases {
		r, _ := newSDKKeysRouter(&fakeSDKKeys{listErr: cause})
		if w := doRequest(r, "GET", "/api/projects/proj-a/sdk-keys/", ""); w.Code != want {
			t.Errorf("%v: got %d, want %d", cause, w.Code, want)
		}
	}
}

func TestSDKKeysWithoutAuthConfiguredIs503(t *testing.T) {
	r, _ := newSDKKeysRouter(nil)
	if w := doRequest(r, "GET", "/api/projects/proj-a/sdk-keys/", ""); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}

func TestSDKKeysFailedChangesAreNotAudited(t *testing.T) {
	keys := &fakeSDKKeys{
		createFn:  func() (*sdkkeys.CreatedKey, error) { return nil, sdkkeys.ErrAuthUnavailable },
		revokeErr: &sdkkeys.RefusedError{Status: http.StatusNotFound, Message: "no such key"},
	}
	r, audit := newSDKKeysRouter(keys)

	if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"web","keyType":"publishable"}`); w.Code != http.StatusServiceUnavailable {
		t.Errorf("create: got %d, want 503", w.Code)
	}
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/7", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("revoke: got %d, want 503", w.Code)
	}
	if len(audit.entries) != 0 {
		t.Fatalf("a failed change was audited: %+v", audit.entries)
	}
}

func TestSDKKeysRevokeRefusesANonPositiveID(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouter(keys)
	for _, id := range []string{"0", "-3"} {
		if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/"+id, ""); w.Code != http.StatusBadRequest {
			t.Errorf("id %s: got %d, want 400", id, w.Code)
		}
	}
	if len(keys.calls) != 0 {
		t.Fatalf("auth was called: %v", keys.calls)
	}
}

func TestSDKKeysChangeStandsWhenTheAuditWriteFails(t *testing.T) {
	r, audit := newSDKKeysRouter(&fakeSDKKeys{})
	audit.err = errors.New("audit store down")
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/7", ""); w.Code != http.StatusNoContent {
		t.Fatalf("got %d, want 204", w.Code)
	}
	if len(audit.entries) != 1 {
		t.Fatalf("audit attempts = %d", len(audit.entries))
	}
}

func TestSDKKeysWithoutAnAuditWriterOrSignedInUser(t *testing.T) {
	instances := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"proj-a": {ProjectID: "proj-a", OrgID: "org-1"}}}
	orgs := sdkKeyOrgs{orgs: map[string]*domain.Org{"org-1": {ID: "org-1", Slug: "acme"}}}
	audit := &sdkKeyAudit{}
	for _, writer := range []auditWriter{nil, audit} {
		r := chi.NewRouter()
		r.Route("/api/projects/{projectId}/sdk-keys", NewSDKKeysHandler(&fakeSDKKeys{}, instances, orgs, writer, &fakeSDKLedger{}).Routes)
		if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/7", ""); w.Code != http.StatusNoContent {
			t.Fatalf("got %d, want 204", w.Code)
		}
	}
	if len(audit.entries) != 1 || audit.entries[0].UserID != "" {
		t.Fatalf("audit: %+v", audit.entries)
	}
}

// EXC-761: a secret (service-role) key is a credential above a Developer, so a
// Developer's request for one is refused before auth is ever called; a
// publishable key, which grants nothing, is still theirs to make.
func TestSDKKeysSecretKeyIsRefusedBelowAdmin(t *testing.T) {
	for _, role := range []string{domain.OrgRoleViewer, domain.OrgRoleDeveloper, ""} {
		t.Run("role="+role, func(t *testing.T) {
			keys := &fakeSDKKeys{}
			r, audit := newSDKKeysRouterAs(keys, role)
			w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"server","keyType":"secret"}`)
			if w.Code != http.StatusForbidden {
				t.Fatalf("got %d %s, want 403", w.Code, w.Body.String())
			}
			if len(keys.created) != 0 || len(audit.entries) != 0 {
				t.Fatal("a refused request reached auth or the audit log")
			}
		})
	}
}

func TestSDKKeysPublishableKeyStaysWithDevelopers(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouterAs(keys, domain.OrgRoleDeveloper)
	if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"web","keyType":"publishable"}`); w.Code != http.StatusCreated {
		t.Fatalf("got %d %s, want 201", w.Code, w.Body.String())
	}
}

// EXC-761: revoking a service-role key is as much an Admin act as making one;
// a Developer may still revoke a publishable key.
func TestSDKKeysRevokingASecretKeyNeedsAdmin(t *testing.T) {
	keys := &fakeSDKKeys{}
	r, _ := newSDKKeysRouterAs(keys, domain.OrgRoleDeveloper)

	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/9", ""); w.Code != http.StatusForbidden {
		t.Fatalf("secret key: got %d %s, want 403", w.Code, w.Body.String())
	}
	if len(keys.revoked) != 0 {
		t.Fatal("a refused revoke reached auth")
	}
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/7", ""); w.Code != http.StatusNoContent {
		t.Fatalf("publishable key: got %d %s, want 204", w.Code, w.Body.String())
	}
	admin, _ := newSDKKeysRouterAs(keys, domain.OrgRoleAdmin)
	if w := doRequest(admin, "DELETE", "/api/projects/proj-a/sdk-keys/9", ""); w.Code != http.StatusNoContent {
		t.Fatalf("admin secret key: got %d, want 204", w.Code)
	}
}

// A key that cannot be looked up is not revoked on a Developer's word.
func TestSDKKeysRevokeFailsClosedWhenTheKeyTypeIsUnknown(t *testing.T) {
	keys := &fakeSDKKeys{listErr: errors.New("auth down")}
	r, _ := newSDKKeysRouterAs(keys, domain.OrgRoleDeveloper)
	if w := doRequest(r, "DELETE", "/api/projects/proj-a/sdk-keys/9", ""); w.Code == http.StatusNoContent {
		t.Fatalf("revoked without knowing the key's type: %d", w.Code)
	}
	if len(keys.revoked) != 0 {
		t.Fatal("the revoke reached auth")
	}
}

type fakeSDKLedger struct {
	made []domain.SDKKeyMade
	err  error
}

func (l *fakeSDKLedger) RecordSDKKeyMade(_ context.Context, made domain.SDKKeyMade) error {
	if l.err != nil {
		return l.err
	}
	l.made = append(l.made, made)
	return nil
}

// newSDKKeysRouterWithLedger is newSDKKeysRouter with the ledger the create writes to.
func newSDKKeysRouterWithLedger(keys SDKKeyManager, ledger SDKKeyLedger) chi.Router {
	instances := &inMemoryInstanceStore{insts: map[string]*domain.DatabaseInstance{"proj-a": {ProjectID: "proj-a", OrgID: "org-1"}}}
	h := NewSDKKeysHandler(keys, instances, sdkKeyOrgs{orgs: map[string]*domain.Org{"org-1": {ID: "org-1", Slug: "acme"}}}, &sdkKeyAudit{}, ledger)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), &domain.User{ID: "dev-1"})))
		})
	})
	r.Use(callerWithProjectRole(domain.OrgRoleAdmin))
	r.Route("/api/projects/{projectId}/sdk-keys", h.Routes)
	return r
}

// excalibase-auth keeps no maker, so the create keeps one here for an undo of a change of address (EXC-988).
func TestSDKKeysCreateRecordsWhoMadeTheKey(t *testing.T) {
	ledger := &fakeSDKLedger{}
	r := newSDKKeysRouterWithLedger(&fakeSDKKeys{}, ledger)
	if w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"server","keyType":"secret"}`); w.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	want := domain.SDKKeyMade{ProjectID: "proj-a", OrgSlug: "acme", KeyID: 8, CreatedBy: "dev-1"}
	if len(ledger.made) != 1 || ledger.made[0] != want {
		t.Fatalf("ledger = %+v, want %+v", ledger.made, want)
	}
}

// A key whose maker cannot be recorded is revoked at once and never shown: an undo could not find it.
func TestSDKKeysCreateRevokesAKeyItCouldNotRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code int
	}{
		{"undone since the request signed in", credgen.ErrStale, http.StatusUnauthorized},
		{"ledger down", errors.New("db down"), http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := &fakeSDKKeys{}
			r := newSDKKeysRouterWithLedger(keys, &fakeSDKLedger{err: tc.err})
			w := doRequest(r, "POST", "/api/projects/proj-a/sdk-keys/", `{"name":"server","keyType":"secret"}`)
			if w.Code != tc.code || strings.Contains(w.Body.String(), "esk_") {
				t.Fatalf("got %d %s, want %d without the key", w.Code, w.Body.String(), tc.code)
			}
			if len(keys.revoked) != 1 || keys.revoked[0] != 8 {
				t.Fatalf("the unrecorded key was not revoked: %v", keys.revoked)
			}
		})
	}
}
