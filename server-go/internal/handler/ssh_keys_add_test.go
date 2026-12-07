package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/sshkeys"
)

const (
	sshKeyTestChallenge = "excalibase-ssh-key-add:v1:00:user-1:1796638200:SHA256:abc"
	sshKeyTestLine      = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPublicKeyBytesForTheHandlerTest laptop"
	sshKeyChallengePath = "/challenge"
	sshKeyCannotAdd     = "cannot add this key"
)

var sshKeyTestChallengeExpiry = time.Date(2026, 12, 7, 10, 10, 0, 0, time.UTC)

type fakeFreshAuth struct {
	err      error
	proofs   []FreshAuthProof
	users    []string
	byEmail  bool
	emailErr error
}

func (f *fakeFreshAuth) Reauthenticate(_ *http.Request, user *domain.User, proof FreshAuthProof) (bool, error) {
	f.users = append(f.users, user.ID)
	f.proofs = append(f.proofs, proof)
	return f.byEmail && f.err == nil, f.err
}

func (f *fakeFreshAuth) ConfirmsByEmail(context.Context, string) (bool, error) {
	return f.byEmail, f.emailErr
}

func (f *fakeFreshAuth) RefuseReauth(w http.ResponseWriter, _ error) {
	httpError(w, "fresh sign-in refused", http.StatusForbidden)
}

type sshKeyNotice struct {
	user  *domain.User
	key   *sshkeys.Key
	added bool
}

type recordingSSHKeyNotices struct {
	sent      []sshKeyNotice
	noMail    bool
	sendErr   error
	confirms  []sshKeyNotice
	confirmed []string
}

func (n *recordingSSHKeyNotices) CanConfirmByEmail() bool { return !n.noMail }

func (n *recordingSSHKeyNotices) SendConfirmation(_ context.Context, user *domain.User, key *sshkeys.Key, token string) error {
	if n.sendErr != nil {
		return n.sendErr
	}
	n.confirms = append(n.confirms, sshKeyNotice{user: user, key: key})
	n.confirmed = append(n.confirmed, token)
	return nil
}

func (n *recordingSSHKeyNotices) KeyChanged(user *domain.User, key *sshkeys.Key, added bool) {
	n.sent = append(n.sent, sshKeyNotice{user: user, key: key, added: added})
}

func (h *sshKeysHarness) post(path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/auth/ssh-keys"+path, strings.NewReader(body))
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func addBody(extra string) string {
	return fmt.Sprintf(`{"publicKey":%q,"name":"laptop","challenge":%q,"signature":"-----BEGIN SSH SIGNATURE-----","password":"pw-1","code":"654321","recoveryCode":"rc-1"%s}`,
		sshKeyTestLine, sshKeyTestChallenge, extra)
}

func TestSSHKeyChallenge_AnswersTheTextToSign(t *testing.T) {
	h := newSSHKeysHarness()
	rec := h.post(sshKeyChallengePath, fmt.Sprintf(`{"publicKey":%q}`, sshKeyTestLine))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if h.keys.challengedFor != [2]string{"user-1", sshKeyTestLine} {
		t.Fatalf("challenged for %v", h.keys.challengedFor)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"challenge": sshKeyTestChallenge, "namespace": "excalibase-ssh-key-add", "fingerprint": "SHA256:abc", "expiresAt": "2026-12-07T10:10:00Z"}
	for field, value := range want {
		if body[field] != value {
			t.Errorf("%s = %q, want %q", field, body[field], value)
		}
	}
	if len(h.fresh.proofs) != 0 {
		t.Fatal("asking for a challenge needs no password")
	}
}

func TestSSHKeyChallenge_Refusals(t *testing.T) {
	cases := map[string]struct {
		body   string
		err    error
		status int
		says   string
	}{
		"a key that cannot be registered": {`{"publicKey":"x"}`, fmt.Errorf("%w: %s", domain.ErrInvalidSSHKey, "not a public key"), http.StatusBadRequest, "not a public key"},
		"the hour budget":                 {`{"publicKey":"x"}`, fmt.Errorf("%w: %s", domain.ErrSSHKeyLimit, "too many keys added this hour"), http.StatusTooManyRequests, "too many keys added this hour"},
		"a store failure":                 {`{"publicKey":"x"}`, errors.New("pq: connection refused 10.0.0.5"), http.StatusInternalServerError, "could not be read or changed"},
		"not json":                        {`publicKey=x`, nil, http.StatusBadRequest, "invalid request"},
		"an unknown field":                {`{"publicKey":"x","userId":"user-2"}`, nil, http.StatusBadRequest, "invalid request"},
		"a body over the cap":             {`{"publicKey":"` + strings.Repeat("A", 70*1024) + `"}`, nil, http.StatusBadRequest, "invalid request"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newSSHKeysHarness()
			h.keys.challengeErr = tc.err
			rec := h.post(sshKeyChallengePath, tc.body)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.says) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "10.0.0.5") || strings.Contains(rec.Body.String(), "challenge\":") {
				t.Fatalf("leaked: %s", rec.Body)
			}
			if tc.err == nil && h.keys.challengedFor != ([2]string{}) {
				t.Fatal("a malformed request reached the service")
			}
		})
	}
}

func TestSSHKeyAdd_ProvesTheCallerAgainThenRegistersTheKey(t *testing.T) {
	h := newSSHKeysHarness()
	rec := h.post("/", addBody(`,"expiresAt":"2027-01-01T00:00:00Z"`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if len(h.fresh.proofs) != 1 || h.fresh.users[0] != "user-1" || h.fresh.proofs[0] != (FreshAuthProof{Password: "pw-1", Code: "654321", RecoveryCode: "rc-1"}) {
		t.Fatalf("fresh sign-in = %+v for %v", h.fresh.proofs, h.fresh.users)
	}
	if len(h.keys.added) != 1 {
		t.Fatalf("adds = %d", len(h.keys.added))
	}
	got := h.keys.added[0]
	wantExpiry := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if got.UserID != "user-1" || got.PublicKey != sshKeyTestLine || got.Name != "laptop" || got.Challenge != sshKeyTestChallenge ||
		got.Signature != "-----BEGIN SSH SIGNATURE-----" || got.NoExpiry || got.ExpiresAt == nil || !got.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("request = %+v", got)
	}
	var view map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view["id"] != sshKeyTestID || view["fingerprint"] != "SHA256:abc" || view["name"] != "laptop" {
		t.Fatalf("view = %v", view)
	}
	for _, secret := range []string{"AAAAsecretblob", "publicKey", "pw-1", "654321", sshKeyTestChallenge} {
		if strings.Contains(rec.Body.String(), secret) {
			t.Fatalf("%q in the answer: %s", secret, rec.Body)
		}
	}
}

func TestSSHKeyAdd_IsAuditedByFingerprintAndMailed(t *testing.T) {
	h := newSSHKeysHarness()
	if rec := h.post("/", addBody("")); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if len(h.audit.entries) != 1 {
		t.Fatalf("audit entries = %d", len(h.audit.entries))
	}
	entry := h.audit.entries[0]
	if entry.Action != "ssh_key.add" || entry.Resource != "ssh_key" || entry.ResourceID != sshKeyTestID || entry.UserID != "user-1" ||
		!strings.Contains(entry.Details, "SHA256:abc") || strings.Contains(entry.Details, "AAAAsecretblob") || strings.Contains(entry.Details, "laptop") {
		t.Fatalf("entry = %+v", entry)
	}
	if len(h.notices.sent) != 1 || !h.notices.sent[0].added || h.notices.sent[0].user.ID != "user-1" || h.notices.sent[0].key.ID != sshKeyTestID {
		t.Fatalf("the account was not told about the new key: %+v", h.notices.sent)
	}
}

func TestSSHKeyAdd_PassesNoExpiryOn(t *testing.T) {
	h := newSSHKeysHarness()
	if rec := h.post("/", addBody(`,"noExpiry":true`)); rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if got := h.keys.added[0]; !got.NoExpiry || got.ExpiresAt != nil {
		t.Fatalf("request = %+v", got)
	}
}

// Without a fresh password (and code) nothing about the key is looked at, so a
// stolen session learns nothing and adds nothing.
func TestSSHKeyAdd_WithoutAFreshSignInNothingReachesTheService(t *testing.T) {
	h := newSSHKeysHarness()
	h.fresh.err = errors.New("wrong password")
	rec := h.post("/", addBody(""))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "fresh sign-in refused") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(h.keys.added) != 0 || len(h.audit.entries) != 0 || len(h.notices.sent) != 0 {
		t.Fatal("the add went on after a refused fresh sign-in")
	}
}

func TestSSHKeyAdd_FailsClosedWhenFreshSignInIsNotWired(t *testing.T) {
	h := newSSHKeysHarness()
	h.handler.SetFreshAuth(nil)
	rec := h.post("/", addBody(""))
	if rec.Code != http.StatusServiceUnavailable || len(h.keys.added) != 0 {
		t.Fatalf("got %d %s, adds %d", rec.Code, rec.Body, len(h.keys.added))
	}
}

func TestSSHKeyAdd_AMalformedBodySpendsNoPasswordGuess(t *testing.T) {
	for name, body := range map[string]string{
		"not json":         `name=laptop`,
		"an unknown field": `{"publicKey":"x","userId":"user-2"}`,
		"over the cap":     `{"signature":"` + strings.Repeat("A", 70*1024) + `"}`,
		"a bad expiry":     `{"publicKey":"x","expiresAt":"next year"}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newSSHKeysHarness()
			rec := h.post("/", body)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d %s", rec.Code, rec.Body)
			}
			if len(h.fresh.proofs) != 0 || len(h.keys.added) != 0 {
				t.Fatal("a malformed body reached the password check or the service")
			}
		})
	}
}

// A typo in the name or expiry is answered before the password and the code
// are looked at, so it never spends a one-time code.
func TestSSHKeyAdd_ABadNameOrExpiryIsRefusedBeforeTheFreshSignIn(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.checkErr = fmt.Errorf("%w: %s", domain.ErrInvalidSSHKey, "name must be 1 to 64 characters")
	rec := h.post("/", addBody(`,"noExpiry":true`))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "name must be 1 to 64 characters") {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(h.keys.checked) != 1 || h.keys.checked[0].Name != "laptop" || !h.keys.checked[0].NoExpiry {
		t.Fatalf("checked = %+v", h.keys.checked)
	}
	if len(h.fresh.proofs) != 0 || len(h.keys.added) != 0 || len(h.audit.entries) != 0 {
		t.Fatal("a typo reached the password check, the service or the audit log")
	}
}

// A refused proof is worth a trace: who tried and from where, and nothing of the key.
func TestSSHKeyAdd_ARefusedProofIsAuditedWithoutKeyData(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.addErr = sshkeys.ErrCannotAdd
	if rec := h.post("/", addBody("")); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d", rec.Code)
	}
	if len(h.audit.entries) != 1 {
		t.Fatalf("audit entries = %d", len(h.audit.entries))
	}
	entry := h.audit.entries[0]
	if entry.Action != "ssh_key.add_refused" || entry.Resource != "ssh_key" || entry.UserID != "user-1" || entry.IPAddress != "203.0.113.9" {
		t.Fatalf("entry = %+v", entry)
	}
	if entry.ResourceID != "" || entry.Details != "" {
		t.Fatalf("key data in the refusal's audit entry: %+v", entry)
	}
	if len(h.notices.sent) != 0 {
		t.Fatal("a refused add was mailed as done")
	}
}

func TestSSHKeyAdd_Refusals(t *testing.T) {
	cases := map[string]struct {
		err    error
		status int
		says   string
	}{
		"the uniform key refusal": {sshkeys.ErrCannotAdd, http.StatusBadRequest, sshKeyCannotAdd},
		"a bad name":              {fmt.Errorf("%w: %s", domain.ErrInvalidSSHKey, "name must be 1 to 64 characters"), http.StatusBadRequest, "invalid ssh key: name must be 1 to 64 characters"},
		"a key limit":             {fmt.Errorf("%w: %s", domain.ErrSSHKeyLimit, "too many active keys"), http.StatusTooManyRequests, "ssh key limit reached: too many active keys"},
		"a store failure":         {errors.New("pq: connection refused 10.0.0.5"), http.StatusInternalServerError, "the SSH keys could not be read or changed"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newSSHKeysHarness()
			h.keys.addErr = tc.err
			rec := h.post("/", addBody(""))
			var answer struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil || rec.Code != tc.status || answer.Error != tc.says {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			wantAudit := map[bool]int{true: 1, false: 0}[tc.err == sshkeys.ErrCannotAdd]
			if len(h.notices.sent) != 0 || len(h.audit.entries) != wantAudit {
				t.Fatalf("a refused add was mailed, or audited %d times, want %d", len(h.audit.entries), wantAudit)
			}
		})
	}
}

func TestSSHKeyAddRoutes_RefuseAnUnauthenticatedCaller(t *testing.T) {
	h := newSSHKeysHarness()
	h.user = nil
	for _, path := range []string{sshKeyChallengePath, "/"} {
		if rec := h.post(path, addBody("")); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s = %d", path, rec.Code)
		}
	}
	if len(h.fresh.proofs) != 0 || len(h.keys.added) != 0 || h.keys.challengedFor != ([2]string{}) {
		t.Fatal("something ran without a user")
	}
}
