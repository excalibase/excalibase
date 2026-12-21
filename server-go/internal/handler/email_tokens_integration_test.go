//go:build integration

package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/go-chi/chi/v5"
)

// capturingSender records the last message so tests can pull the click token
// out of the verify/reset URL (the raw token is never returned in the API
// response — it only travels by email).
// Concurrent registrations send through one sender, so access is locked.
type capturingSender struct {
	mu     sync.Mutex
	latest email.Message
}

func (c *capturingSender) Send(_ context.Context, m email.Message) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.latest = m
	return "msg-test-1", nil
}

func (c *capturingSender) message() email.Message {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.latest
}

// tokenFromURL extracts the ?token=... value from the most recent message body.
func tokenFromURL(body string) string {
	i := strings.Index(body, "token=")
	if i < 0 {
		return ""
	}
	rest := body[i+len("token="):]
	// Token ends at the next quote, whitespace, or angle bracket.
	for j := 0; j < len(rest); j++ {
		c := rest[j]
		if c == '"' || c == '\'' || c == ' ' || c == '<' || c == '\n' || c == '&' {
			return rest[:j]
		}
	}
	return rest
}

func TestEmailTokens_VerifyFlow(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.runInBackground = func(f func()) { f() }

	user := &domain.User{ID: "user-verify", Username: testutil.FixturePassword("vuser"), Email: "v@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// SendVerify (authenticated).
	req := httptest.NewRequest("POST", "/verify/send", nil)
	req = req.WithContext(auth.SetUser(req.Context(), user))
	w := httptest.NewRecorder()
	h.SendVerify(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("SendVerify: %d body=%s", w.Code, w.Body.String())
	}
	token := tokenFromURL(sender.message().HTMLBody)
	if token == "" {
		t.Fatalf("no token in verify email body: %s", sender.message().HTMLBody)
	}

	// ConfirmVerify with the captured token.
	body := `{"token":"` + token + `"}`
	req = httptest.NewRequest("POST", "/verify/confirm", strings.NewReader(body))
	w = httptest.NewRecorder()
	h.ConfirmVerify(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ConfirmVerify: %d body=%s", w.Code, w.Body.String())
	}
	var resp map[string]string
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp["status"] != "verified" || resp["userId"] != user.ID {
		t.Errorf("unexpected confirm response: %+v", resp)
	}
	if stored, _ := store.FindUserByID(credgen.Unchecked(context.Background()), user.ID); stored == nil || stored.EmailVerifiedAt == nil {
		t.Error("confirming the link did not verify the account")
	}

	// Re-confirming the same token is rejected (consumed).
	req = httptest.NewRequest("POST", "/verify/confirm", strings.NewReader(body))
	w = httptest.NewRecorder()
	h.ConfirmVerify(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("second confirm should 400 (consumed), got %d", w.Code)
	}
}

func TestEmailTokens_ResetFlow(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.runInBackground = func(f func()) { f() }
	h.SetSessionStore(store)

	// Seed a user with a known password.
	origHash := testutil.FixtureVerifiableHash(testutil.FixturePassword("old"))
	user := &domain.User{ID: "user-reset", Username: testutil.FixturePassword("ruser"), Email: "r@example.com", PasswordHash: origHash, Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// SendReset for the known email.
	req := httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"r@example.com"}`))
	w := httptest.NewRecorder()
	h.SendReset(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("SendReset: %d body=%s", w.Code, w.Body.String())
	}
	token := tokenFromURL(sender.message().HTMLBody)
	if token == "" {
		t.Fatalf("no token in reset email body: %s", sender.message().HTMLBody)
	}
	if !strings.Contains(sender.message().TextBody, "https://app.example.com/reset-password?token=") {
		t.Fatalf("reset link is not a Studio link: %s", sender.message().TextBody)
	}
	if !strings.Contains(sender.message().TextBody, "Expires in 60 minutes") {
		t.Fatalf("mail does not state the link lifetime Studio shows: %s", sender.message().TextBody)
	}

	// ConfirmReset with a new password.
	req = httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+token+`","newPassword":"Brand-new-pass9"}`))
	w = httptest.NewRecorder()
	h.ConfirmReset(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("ConfirmReset: %d body=%s", w.Code, w.Body.String())
	}

	// The stored password hash should now verify the new password.
	updated, _ := store.FindUserByID(credgen.Unchecked(context.Background()), user.ID)
	if updated == nil || !auth.CheckPassword("Brand-new-pass9", updated.PasswordHash) {
		t.Errorf("password not updated to new value")
	}
	// The link reached the account's mailbox, which proves the address.
	if updated == nil || updated.EmailVerifiedAt == nil {
		t.Errorf("a completed reset did not verify the address")
	}
}

// An address typed in another case still reaches the account, and the mail and
// the confirm answer name the username to sign in with.
func TestEmailTokens_ResetIgnoresAddressCaseAndNamesTheUsername(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.runInBackground = func(f func()) { f() }
	h.SetSessionStore(store)
	user := &domain.User{ID: "user-fold", Username: "dev-3fa9c1", Email: "Dev@Fold.example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	w := httptest.NewRecorder()
	h.SendReset(w, httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"dev@fold.example.com"}`)))
	mail := sender.message()
	token := tokenFromURL(mail.HTMLBody)
	if token == "" {
		t.Fatalf("no reset mail for the address in another case")
	}
	if len(mail.To) != 1 || mail.To[0] != user.Email {
		t.Errorf("mail sent to %v, want the stored address %s", mail.To, user.Email)
	}
	if !strings.Contains(mail.TextBody, user.Username) {
		t.Errorf("reset mail does not name the username: %s", mail.TextBody)
	}

	w = httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+token+`","newPassword":"Brand-new-pass9"}`)))
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil || w.Code != http.StatusOK {
		t.Fatalf("ConfirmReset: %d %s", w.Code, w.Body.String())
	}
	if resp["username"] != user.Username {
		t.Errorf("confirm answer username = %v, want %s", resp["username"], user.Username)
	}
}

func TestEmailTokens_ResendVerifyIgnoresAddressCase(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-resend-fold", Username: "resend-fold", Email: "Pat@Fold.example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	w := httptest.NewRecorder()
	h.ResendVerify(w, httptest.NewRequest("POST", "/verify/resend", strings.NewReader(`{"email":"PAT@fold.example.com"}`)))
	if tokenFromURL(sender.message().HTMLBody) == "" {
		t.Fatal("no verification mail for the address in another case")
	}
}

func TestEmailTokens_SendReset_UnknownEmailStill200(t *testing.T) {
	store := pgtest.New(t)
	h := NewEmailTokensHandler(store.DB(), email.NewNoopSender(), store, "https://app", "App")
	req := httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"nobody@example.com"}`))
	w := httptest.NewRecorder()
	h.SendReset(w, req)
	// Always 200 to avoid disclosing whether an email is registered.
	if w.Code != http.StatusOK {
		t.Errorf("unknown email should still 200, got %d", w.Code)
	}
}

func TestEmailTokens_Routes_Mountable(t *testing.T) {
	store := pgtest.New(t)
	h := NewEmailTokensHandler(store.DB(), email.NewNoopSender(), store, "https://app", "App")
	r := chi.NewRouter()
	h.Routes(r) // exercises Routes wiring
}

// Two confirms that both passed the lookup before either consumed the link:
// only the first claim may win, or one emailed link sets two passwords.
func TestEmailTokens_ResetLinkIsClaimedOnce(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-claim", Username: testutil.FixturePassword("cuser"), Email: "c@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"c@example.com"}`)))
	hash := hashToken(tokenFromURL(sender.message().HTMLBody))

	ok, err := h.claimReset(credgen.Unchecked(context.Background()), hash)
	if err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	if ok, err := h.claimReset(credgen.Unchecked(context.Background()), hash); ok || err != nil {
		t.Fatalf("second claim: ok=%v err=%v, want a plain refusal", ok, err)
	}
}

// Once a password is reset, every other link mailed to the account is void,
// so an older link someone else saw cannot reset it again.
func TestEmailTokens_ResetVoidsTheAccountsOtherLinks(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.SetSessionStore(store)
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-void", Username: testutil.FixturePassword("vduser"), Email: "void@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	other := &domain.User{ID: "user-keep", Username: testutil.FixturePassword("kduser"), Email: "keep@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	for _, u := range []*domain.User{user, other} {
		if err := store.CreateUser(credgen.Unchecked(context.Background()), u); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
	}
	mailLink := func(address string) string {
		h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"`+address+`"}`)))
		return tokenFromURL(sender.message().HTMLBody)
	}
	confirm := func(token string) int {
		w := httptest.NewRecorder()
		h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
			strings.NewReader(`{"token":"`+token+`","newPassword":"Brand-new-pass9"}`)))
		return w.Code
	}
	older := mailLink("void@example.com")
	newer := mailLink("void@example.com")
	othersLink := mailLink("keep@example.com")

	if code := confirm(newer); code != http.StatusOK {
		t.Fatalf("newer link: got %d", code)
	}
	if code := confirm(older); code != http.StatusBadRequest {
		t.Fatalf("older link after a reset: got %d, want 400", code)
	}
	if code := confirm(othersLink); code != http.StatusOK {
		t.Fatalf("another account's link was voided: got %d", code)
	}
}

// Registered or not, the caller sees the same answer; only a registered
// address is mailed.
func TestEmailTokens_ResetSendAnswersAlikeForEveryAddress(t *testing.T) {
	store := pgtest.New(t)
	sender := &recordingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-alike", Username: testutil.FixturePassword("auser"), Email: "a@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	send := func(address string) (int, string) {
		w := httptest.NewRecorder()
		h.SendReset(w, httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"`+address+`"}`)))
		return w.Code, w.Body.String()
	}
	knownCode, knownBody := send("a@example.com")
	unknownCode, unknownBody := send("nobody@example.com")
	if knownCode != unknownCode || knownBody != unknownBody {
		t.Fatalf("answers differ: %d %q vs %d %q", knownCode, knownBody, unknownCode, unknownBody)
	}
	if len(sender.sent) != 1 || sender.sent[0].To[0] != "a@example.com" {
		t.Fatalf("mail sent: %+v", sender.sent)
	}
}

// A provider failure for a registered address must not surface as a
// different answer than an unregistered one gets.
func TestEmailTokens_ResetSendHidesAProviderFailure(t *testing.T) {
	store := pgtest.New(t)
	sender := &recordingSender{err: errors.New("provider down")}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-down", Username: testutil.FixturePassword("duser"), Email: "d@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	w := httptest.NewRecorder()
	h.SendReset(w, httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"d@example.com"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d: a failed send for a registered address answers differently", w.Code)
	}
}

func seedToken(t *testing.T, store interface {
	CreateToken(context.Context, *domain.AccessToken) error
}, userID, hash, scopes string) {
	t.Helper()
	now := time.Now()
	later := now.Add(time.Hour)
	if err := store.CreateToken(credgen.Unchecked(context.Background()), &domain.AccessToken{
		TokenHash: hash, TokenPrefix: hash[:8], UserID: userID, Name: scopes,
		Scopes: scopes, CreatedAt: &now, ExpiresAt: &later,
	}); err != nil {
		t.Fatalf("seed token: %v", err)
	}
}

// A reset is the remedy for a stolen account: every session and every access
// token that existed before it, the attacker's included, must stop working.
func TestEmailTokens_ResetEndsEverySessionAndRevokesEveryAccessToken(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.SetSessionStore(store)
	h.runInBackground = func(f func()) { f() }

	victim := &domain.User{ID: "user-victim", Username: testutil.FixturePassword("victim"), Email: "victim@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	other := &domain.User{ID: "user-other", Username: testutil.FixturePassword("other"), Email: "other@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	for _, u := range []*domain.User{victim, other} {
		if err := store.CreateUser(credgen.Unchecked(context.Background()), u); err != nil {
			t.Fatalf("CreateUser: %v", err)
		}
	}
	seedToken(t, store, victim.ID, "hash-victim-session-a", "session")
	seedToken(t, store, victim.ID, "hash-victim-session-b", "session")
	seedToken(t, store, victim.ID, "hash-victim-ci-token", "read,write")
	seedToken(t, store, victim.ID, "hash-victim-legacy-token", "")
	seedToken(t, store, other.ID, "hash-other-session-1", "session")
	seedToken(t, store, other.ID, "hash-other-ci-token", "read")

	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"victim@example.com"}`)))
	token := tokenFromURL(sender.message().HTMLBody)
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+token+`","newPassword":"Brand-new-pass9"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("ConfirmReset: %d %s", w.Code, w.Body.String())
	}
	var answer struct {
		Status              string `json:"status"`
		AccessTokensRevoked int    `json:"accessTokensRevoked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode answer: %v", err)
	}
	if answer.Status != "reset" || answer.AccessTokensRevoked != 2 {
		t.Errorf("answer = %+v, want status reset and 2 access tokens revoked", answer)
	}

	for _, hash := range []string{"hash-victim-session-a", "hash-victim-session-b", "hash-victim-ci-token", "hash-victim-legacy-token"} {
		if tok, _ := store.FindByTokenHash(credgen.Unchecked(context.Background()), hash); tok != nil {
			t.Errorf("token %s survived the reset", hash)
		}
	}
	for _, hash := range []string{"hash-other-session-1", "hash-other-ci-token"} {
		if tok, _ := store.FindByTokenHash(credgen.Unchecked(context.Background()), hash); tok == nil {
			t.Errorf("another account's token %s was revoked", hash)
		}
	}
}

// Without a place to revoke sessions the reset must refuse, not succeed while
// leaving them alive.
func TestEmailTokens_ResetRefusesWithoutASessionStore(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-nostore", Username: testutil.FixturePassword("nostore"), Email: "n@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"n@example.com"}`)))
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+tokenFromURL(sender.message().HTMLBody)+`","newPassword":"Brand-new-pass9"}`)))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", w.Code)
	}
	if updated, _ := store.FindUserByID(credgen.Unchecked(context.Background()), user.ID); updated.PasswordHash != user.PasswordHash {
		t.Error("the password changed although sessions could not be ended")
	}
}

// failingSessions stands in for a token store that errors on list or delete.
type failingSessions struct {
	sessionTokens
	failList bool
}

func (f failingSessions) ListTokensByUser(ctx context.Context, userID string) ([]*domain.AccessToken, error) {
	if f.failList {
		return nil, errors.New("list failed")
	}
	return f.sessionTokens.ListTokensByUser(ctx, userID)
}

func (f failingSessions) DeleteToken(context.Context, string) error {
	return errors.New("delete failed")
}

// When sessions cannot be ended the reset must not report success, or the
// owner believes a stolen session is gone while it still works.
func TestEmailTokens_ResetReportsSessionsThatCouldNotBeEnded(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failList bool
	}{{"list fails", true}, {"delete fails", false}} {
		t.Run(tc.name, func(t *testing.T) {
			store := pgtest.New(t)
			sender := &capturingSender{}
			h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
			h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
			h.SetSessionStore(failingSessions{sessionTokens: store, failList: tc.failList})
			h.runInBackground = func(f func()) { f() }
			user := &domain.User{ID: "user-stuck", Username: testutil.FixturePassword("stuck"), Email: "s@example.com",
				PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
			if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
				t.Fatalf("CreateUser: %v", err)
			}
			seedToken(t, store, user.ID, "hash-stuck-session", "session")

			h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"s@example.com"}`)))
			w := httptest.NewRecorder()
			h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
				strings.NewReader(`{"token":"`+tokenFromURL(sender.message().HTMLBody)+`","newPassword":"Brand-new-pass9"}`)))
			if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "could not be signed out") {
				t.Fatalf("got %d %s, want 500 naming the sessions", w.Code, w.Body.String())
			}
		})
	}
}

// recordingTokens deletes through the real store, remembers the order, and
// fails on the hash named in failOn.
type recordingTokens struct {
	sessionTokens
	failOn  string
	deleted *[]string
}

func (r recordingTokens) DeleteToken(ctx context.Context, hash string) error {
	if hash == r.failOn {
		return errors.New("delete failed")
	}
	*r.deleted = append(*r.deleted, hash)
	return r.sessionTokens.DeleteToken(ctx, hash)
}

func resetWithTokens(t *testing.T, failOn string) (*httptest.ResponseRecorder, []string) {
	t.Helper()
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	var deleted []string
	h.SetSessionStore(recordingTokens{sessionTokens: store, failOn: failOn, deleted: &deleted})
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-order", Username: testutil.FixturePassword("order"), Email: "o@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	seedToken(t, store, user.ID, "hash-order-ci-token", "read")
	seedToken(t, store, user.ID, "hash-order-session", "session")

	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"o@example.com"}`)))
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+tokenFromURL(sender.message().HTMLBody)+`","newPassword":"Brand-new-pass9"}`)))
	return w, deleted
}

// Sessions end before access tokens are revoked, so a token failure never
// leaves a live session behind.
func TestEmailTokens_ResetEndsSessionsBeforeRevokingAccessTokens(t *testing.T) {
	w, deleted := resetWithTokens(t, "")
	if w.Code != http.StatusOK {
		t.Fatalf("ConfirmReset: %d %s", w.Code, w.Body.String())
	}
	if want := []string{"hash-order-session", "hash-order-ci-token"}; strings.Join(deleted, ",") != strings.Join(want, ",") {
		t.Errorf("deleted %v, want %v", deleted, want)
	}
}

// When an access token cannot be revoked the reset must not report success,
// or the owner believes a stolen script token is dead while it still works.
func TestEmailTokens_ResetReportsAccessTokensThatCouldNotBeRevoked(t *testing.T) {
	w, _ := resetWithTokens(t, "hash-order-ci-token")
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "access tokens could not be revoked") {
		t.Fatalf("got %d %s, want 500 naming the access tokens", w.Code, w.Body.String())
	}
}

// passwordUpdateFails is the real user store with a password update that fails.
type passwordUpdateFails struct{ emailTokenUsers }

func (passwordUpdateFails) UpdateUserPassword(context.Context, string, string) error {
	return errors.New("pq: could not connect to server at 10.42.0.7:5432")
}

// EXC-555: a reset that fails on our side tells the user to retry, never the driver's text.
func TestEmailTokens_ResetThatCannotSaveThePasswordSaysTryAgain(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, passwordUpdateFails{store}, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.SetSessionStore(store)
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-stall", Username: testutil.FixturePassword("stall"), Email: "stall@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"stall@example.com"}`)))
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+tokenFromURL(sender.message().HTMLBody)+`","newPassword":"Brand-new-pass9"}`)))
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "try again") {
		t.Fatalf("got %d %s, want 500 telling the user to try again", w.Code, w.Body.String())
	}
	for _, leak := range []string{"pq", "10.42.0.7", "update password"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("answer %s leaks %q", w.Body.String(), leak)
		}
	}
}

// A reset refused for load leaves its link usable: the password is hashed
// before the link is spent.
func TestEmailTokens_ResetRefusedForLoadKeepsTheLink(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.SetSessionStore(store)
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-busy", Username: testutil.FixturePassword("busy"), Email: "b@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"b@example.com"}`)))
	body := `{"token":"` + tokenFromURL(sender.message().HTMLBody) + `","newPassword":"Brand-new-pass9"}`

	restore := auth.ConfigurePasswordGate(0, time.Millisecond)
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm", strings.NewReader(body)))
	restore()
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("full gate: got %d %s, want 503 with Retry-After", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm", strings.NewReader(body)))
	if w.Code != http.StatusOK {
		t.Fatalf("retry after the load: got %d %s, want 200", w.Code, w.Body.String())
	}
}

// Asking about a link does not use it up; once the reset is done, or for a
// token nobody sent, the answer is the same "not valid".
func TestEmailTokens_ResetCheckReadsWithoutSpendingTheLink(t *testing.T) {
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.runInBackground = func(f func()) { f() }
	h.SetSessionStore(store)
	user := &domain.User{ID: "user-check", Username: testutil.FixturePassword("chk"), Email: "chk@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"chk@example.com"}`)))
	token := tokenFromURL(sender.message().HTMLBody)

	check := func(tok string) string {
		w := httptest.NewRecorder()
		h.CheckReset(w, httptest.NewRequest("POST", "/reset/check", strings.NewReader(`{"token":"`+tok+`"}`)))
		if w.Code != http.StatusOK {
			t.Fatalf("check: %d %s", w.Code, w.Body.String())
		}
		return strings.TrimSpace(w.Body.String())
	}
	if got := check(token); got != `{"valid":true}` {
		t.Fatalf("fresh link: %s", got)
	}
	if got := check(token); got != `{"valid":true}` {
		t.Fatalf("a second check must still find the link open: %s", got)
	}
	if got := check("made-up-token"); got != `{"valid":false}` {
		t.Fatalf("made-up token: %s", got)
	}
	w := httptest.NewRecorder()
	h.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+token+`","newPassword":"Brand-new-pass9"}`)))
	if w.Code != http.StatusOK {
		t.Fatalf("the link was used up by the checks: %d %s", w.Code, w.Body.String())
	}
	if got := check(token); got != `{"valid":false}` {
		t.Fatalf("used link: %s", got)
	}
	// An expired link.
	if _, err := store.DB().Exec(`UPDATE password_resets SET consumed_at = NULL, expires_at = $1`,
		time.Now().Add(-time.Minute).Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	if got := check(token); got != `{"valid":false}` {
		t.Fatalf("expired link: %s", got)
	}
}
