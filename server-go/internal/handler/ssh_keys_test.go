package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/go-chi/chi/v5"
)

const sshKeyTestID = "sshk_0123456789abcdef0123456789abcdef"

type fakeSSHKeys struct {
	keys      []*sshkeys.Key
	listErr   error
	revokeErr error
	listedFor string
	revoked   [2]string

	challengeErr  error
	challengedFor [2]string
	addErr        error
	added         []sshkeys.AddRequest
	checkErr      error
	pendingAdds   []sshkeys.AddRequest
	confirmed     [][2]string
	checked       []sshkeys.AddRequest
}

func (f *fakeSSHKeys) AddPending(_ context.Context, req sshkeys.AddRequest) (*sshkeys.Key, string, error) {
	f.pendingAdds = append(f.pendingAdds, req)
	if f.addErr != nil {
		return nil, "", f.addErr
	}
	return &sshkeys.Key{ID: sshKeyTestID, UserID: req.UserID, Name: req.Name, Algorithm: "ssh-ed25519", Fingerprint: "SHA256:abc", PublicKey: "AAAAsecretblob"}, sshKeyTestToken, nil
}

func (f *fakeSSHKeys) Confirm(_ context.Context, userID, token string) (*sshkeys.Key, error) {
	f.confirmed = append(f.confirmed, [2]string{userID, token})
	if f.addErr != nil {
		return nil, f.addErr
	}
	return &sshkeys.Key{ID: sshKeyTestID, UserID: userID, Name: "laptop", Algorithm: "ssh-ed25519", Fingerprint: "SHA256:abc", PublicKey: "AAAAsecretblob"}, nil
}

func (f *fakeSSHKeys) CheckAdd(req sshkeys.AddRequest) error {
	f.checked = append(f.checked, req)
	return f.checkErr
}

func (f *fakeSSHKeys) NewChallenge(_ context.Context, userID, publicKey string) (*sshkeys.Challenge, error) {
	f.challengedFor = [2]string{userID, publicKey}
	if f.challengeErr != nil {
		return nil, f.challengeErr
	}
	return &sshkeys.Challenge{Text: sshKeyTestChallenge, Fingerprint: "SHA256:abc", ExpiresAt: sshKeyTestChallengeExpiry}, nil
}

func (f *fakeSSHKeys) Add(_ context.Context, req sshkeys.AddRequest) (*sshkeys.Key, error) {
	f.added = append(f.added, req)
	if f.addErr != nil {
		return nil, f.addErr
	}
	return &sshkeys.Key{ID: sshKeyTestID, UserID: req.UserID, Name: req.Name, Algorithm: "ssh-ed25519", Fingerprint: "SHA256:abc",
		PublicKey: "AAAAsecretblob", CreatedAt: sshKeyTestChallengeExpiry, ExpiresAt: req.ExpiresAt}, nil
}

func (f *fakeSSHKeys) List(_ context.Context, userID string) ([]*sshkeys.Key, error) {
	f.listedFor = userID
	return f.keys, f.listErr
}

func (f *fakeSSHKeys) Revoke(_ context.Context, userID, id string) (*sshkeys.Key, error) {
	f.revoked = [2]string{userID, id}
	if f.revokeErr != nil {
		return nil, f.revokeErr
	}
	return &sshkeys.Key{ID: id, UserID: userID, Name: "laptop", Algorithm: "ssh-ed25519", Fingerprint: "SHA256:abc", PublicKey: "AAAAsecretblob"}, nil
}

type sshKeysHarness struct {
	keys    *fakeSSHKeys
	audit   *recordingAudit
	router  chi.Router
	user    *domain.User
	fresh   *fakeFreshAuth
	notices *recordingSSHKeyNotices
	handler *SSHKeysHandler
}

func newSSHKeysHarness() *sshKeysHarness {
	h := &sshKeysHarness{keys: &fakeSSHKeys{}, audit: &recordingAudit{}, fresh: &fakeFreshAuth{}, notices: &recordingSSHKeyNotices{},
		user: &domain.User{ID: "user-1", Email: "dev@example.test", Active: true}}
	sshHandler := NewSSHKeysHandler(h.keys)
	sshHandler.SetAuditLog(h.audit)
	sshHandler.SetFreshAuth(h.fresh)
	sshHandler.SetNotifier(h.notices)
	h.handler = sshHandler
	router := chi.NewRouter()
	router.Route("/api/auth/ssh-keys", func(r chi.Router) {
		r.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if h.user != nil {
					req = req.WithContext(auth.SetUser(req.Context(), h.user))
				}
				next.ServeHTTP(w, req)
			})
		})
		sshHandler.Routes(r)
	})
	h.router = router
	return h
}

func (h *sshKeysHarness) do(method, path string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/auth/ssh-keys"+path, nil)
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func TestSSHKeysList_ReturnsTheCallersKeysWithoutKeyMaterial(t *testing.T) {
	h := newSSHKeysHarness()
	used := time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC)
	h.keys.keys = []*sshkeys.Key{{ID: sshKeyTestID, UserID: "user-1", Name: "laptop", Algorithm: "ssh-ed25519",
		PublicKey: "AAAAsecretblob", Fingerprint: "SHA256:abc", CreatedAt: used, LastUsedAt: &used, LastUsedIP: "198.51.100.4"}}
	rec := h.do(http.MethodGet, "/")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if h.keys.listedFor != "user-1" {
		t.Fatalf("listed for %q", h.keys.listedFor)
	}
	var body struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Keys) != 1 {
		t.Fatalf("body = %s %v", rec.Body, err)
	}
	entry := body.Keys[0]
	if entry["id"] != sshKeyTestID || entry["fingerprint"] != "SHA256:abc" || entry["algorithm"] != "ssh-ed25519" || entry["lastUsedIp"] != "198.51.100.4" {
		t.Fatalf("entry = %v", entry)
	}
	if strings.Contains(rec.Body.String(), "AAAAsecretblob") || strings.Contains(rec.Body.String(), "publicKey") {
		t.Fatalf("key material in the answer: %s", rec.Body)
	}
}

func TestSSHKeysList_EmptyIsAnEmptyArray(t *testing.T) {
	h := newSSHKeysHarness()
	rec := h.do(http.MethodGet, "/")
	if strings.TrimSpace(rec.Body.String()) != `{"keys":[]}` {
		t.Fatalf("body = %s", rec.Body)
	}
}

func TestSSHKeysRoutes_RefuseAnUnauthenticatedCaller(t *testing.T) {
	h := newSSHKeysHarness()
	h.user = nil
	for _, call := range [][2]string{{http.MethodGet, "/"}, {http.MethodDelete, "/" + sshKeyTestID}} {
		if rec := h.do(call[0], call[1]); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s = %d", call[0], call[1], rec.Code)
		}
	}
	if h.keys.listedFor != "" || h.keys.revoked != ([2]string{}) {
		t.Fatal("the service was called without a user")
	}
}

func TestSSHKeysRevoke_EndsTheCallersOwnKeyAndAudits(t *testing.T) {
	h := newSSHKeysHarness()
	rec := h.do(http.MethodDelete, "/"+sshKeyTestID)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if h.keys.revoked != [2]string{"user-1", sshKeyTestID} {
		t.Fatalf("revoked %v", h.keys.revoked)
	}
	if len(h.audit.entries) != 1 {
		t.Fatalf("audit entries = %d", len(h.audit.entries))
	}
	if len(h.notices.sent) != 1 || h.notices.sent[0].added || h.notices.sent[0].user.ID != "user-1" || h.notices.sent[0].key.ID != sshKeyTestID {
		t.Fatalf("the account was not told about the revoke: %+v", h.notices.sent)
	}
	entry := h.audit.entries[0]
	if entry.Action != "ssh_key.revoke" || entry.Resource != "ssh_key" || entry.ResourceID != sshKeyTestID || entry.UserID != "user-1" {
		t.Fatalf("entry = %+v", entry)
	}
	if !strings.Contains(entry.Details, "SHA256:abc") || strings.Contains(entry.Details, "AAAAsecretblob") {
		t.Fatalf("details = %s", entry.Details)
	}
}

func TestSSHKeysRevoke_RefusesAMalformedID(t *testing.T) {
	h := newSSHKeysHarness()
	for _, id := range []string{"x", "sshk_zz", "SSHK_0123456789abcdef0123456789abcdef"} {
		if rec := h.do(http.MethodDelete, "/"+id); rec.Code != http.StatusBadRequest {
			t.Errorf("%q = %d", id, rec.Code)
		}
	}
	if h.keys.revoked != ([2]string{}) {
		t.Fatal("the service was called with a malformed id")
	}
}

func TestSSHKeysRevoke_AnotherUsersKeyIsNotFound(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.revokeErr = sshkeys.ErrNotFound
	rec := h.do(http.MethodDelete, "/"+sshKeyTestID)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(h.audit.entries) != 0 || len(h.notices.sent) != 0 {
		t.Fatal("a refused revoke was audited or mailed as done")
	}
}

func TestSSHKeys_FailuresAreOpaque(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.listErr = errors.New("pq: password authentication failed for user platform")
	h.keys.revokeErr = errors.New("pq: connection refused 10.0.0.5")
	for _, call := range [][2]string{{http.MethodGet, "/"}, {http.MethodDelete, "/" + sshKeyTestID}} {
		rec := h.do(call[0], call[1])
		if rec.Code != http.StatusInternalServerError {
			t.Errorf("%s = %d", call[0], rec.Code)
		}
		if strings.Contains(rec.Body.String(), "pq:") || strings.Contains(rec.Body.String(), "10.0.0.5") {
			t.Errorf("internal detail leaked: %s", rec.Body)
		}
	}
}
