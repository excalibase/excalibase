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
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	"github.com/excalibase/provisioning-poc/internal/totp"
	"github.com/go-chi/chi/v5"
)

const (
	mfaUserID     = "u-mfa"
	mfaAdminID    = "u-admin"
	mfaEnrollPath = "/api/auth/mfa/enroll"
	mfaConfirm    = "/api/auth/mfa/enroll/confirm"
	mfaDisable    = "/api/auth/mfa/disable"
	mfaStepPath   = "/api/auth/login/mfa"
	mfaStatus     = "/api/auth/mfa"
)

// fakeMFAStore is the in-memory StudioMFAStore; it follows the Postgres store's rules.
type fakeMFAStore struct {
	mu         sync.Mutex
	factors    map[string]*domain.StudioMFA
	codes      map[string]map[string]bool // user -> hash -> used
	challenges map[string]*fakeChallenge
	failNext   error
	onConfirm  func() // runs inside ConfirmStudioMFA: a stand-in for a token minted meanwhile
}

type fakeChallenge struct {
	user     string
	expires  time.Time
	consumed bool
	attempts int
}

func newFakeMFAStore() *fakeMFAStore {
	return &fakeMFAStore{factors: map[string]*domain.StudioMFA{}, codes: map[string]map[string]bool{}, challenges: map[string]*fakeChallenge{}}
}

func (s *fakeMFAStore) fail() error {
	err := s.failNext
	s.failNext = nil
	return err
}

func (s *fakeMFAStore) StudioMFA(_ context.Context, id string) (*domain.StudioMFA, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fail(); err != nil {
		return nil, err
	}
	if m := s.factors[id]; m != nil {
		copied := *m
		return &copied, nil
	}
	return nil, nil
}

func (s *fakeMFAStore) BeginStudioMFA(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.factors[id]; m != nil && m.Enrolled() {
		return storage.ErrStudioMFAEnrolled
	}
	s.factors[id] = &domain.StudioMFA{UserID: id}
	return nil
}

func (s *fakeMFAStore) ConfirmStudioMFA(_ context.Context, id string, step int64, hashes []string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.factors[id]
	if m == nil || m.Enrolled() {
		return storage.ErrStudioMFANotPending
	}
	if s.onConfirm != nil {
		s.onConfirm()
	}
	m.EnrolledAt, m.LastStep, m.Failures, m.LockedUntil = &now, step, 0, nil
	s.codes[id] = map[string]bool{}
	for _, hash := range hashes {
		s.codes[id][hash] = false
	}
	return nil
}

func (s *fakeMFAStore) RemoveStudioMFA(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.factors, id)
	delete(s.codes, id)
	for token, c := range s.challenges {
		if c.user == id {
			delete(s.challenges, token)
		}
	}
	return nil
}

func (s *fakeMFAStore) UseStudioMFAStep(_ context.Context, id string, step int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.factors[id]
	if m == nil || m.LastStep >= step {
		return false, nil
	}
	m.LastStep = step
	return true, nil
}

func (s *fakeMFAStore) UseStudioRecoveryCode(_ context.Context, id, hash string, _ time.Time) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	used, ok := s.codes[id][hash]
	if !ok || used {
		return false, nil
	}
	s.codes[id][hash] = true
	return true, nil
}

func (s *fakeMFAStore) ReserveStudioMFAAttempt(_ context.Context, id string, now time.Time, limit int, lock time.Duration) (*domain.StudioMFA, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.factors[id]
	if m == nil {
		return nil, nil
	}
	if m.LockedAt(now) {
		return nil, storage.ErrStudioMFALocked
	}
	if m.LockedUntil != nil {
		m.Failures, m.LockedUntil = 0, nil
	}
	m.Failures++
	if m.Failures >= limit {
		until := now.Add(lock)
		m.LockedUntil = &until
	}
	copied := *m
	return &copied, nil
}

func (s *fakeMFAStore) ClearStudioMFAFailures(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if m := s.factors[id]; m != nil {
		m.Failures, m.LockedUntil = 0, nil
	}
	return nil
}

func (s *fakeMFAStore) CreateStudioMFAChallenge(_ context.Context, hash, id string, expires time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.challenges[hash] = &fakeChallenge{user: id, expires: expires}
	return nil
}

func (s *fakeMFAStore) live(hash string, now time.Time) *fakeChallenge {
	if c := s.challenges[hash]; c != nil && !c.consumed && now.Before(c.expires) {
		return c
	}
	return nil
}

func (s *fakeMFAStore) StudioMFAChallengeUser(_ context.Context, hash string, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.live(hash, now); c != nil {
		return c.user, nil
	}
	return "", storage.ErrStudioMFAChallengeInvalid
}

func (s *fakeMFAStore) ReserveStudioMFAChallengeAttempt(_ context.Context, hash string, now time.Time, limit int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.live(hash, now)
	if c == nil || c.attempts >= limit {
		return "", storage.ErrStudioMFAChallengeInvalid
	}
	c.attempts++
	return c.user, nil
}

func (s *fakeMFAStore) ConsumeStudioMFAChallenge(_ context.Context, hash string, now time.Time) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.live(hash, now)
	if c == nil {
		return "", storage.ErrStudioMFAChallengeInvalid
	}
	c.consumed = true
	return c.user, nil
}

type fakeMFAVault struct {
	mu     sync.Mutex
	data   map[string]map[string]string
	sealed bool
}

func (v *fakeMFAVault) Get(path string) (map[string]string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sealed {
		return nil, errors.New("sealed")
	}
	if d, ok := v.data[path]; ok {
		return d, nil
	}
	return nil, errors.New("not found")
}

func (v *fakeMFAVault) Put(path string, d map[string]string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sealed {
		return errors.New("sealed")
	}
	v.data[path] = d
	return nil
}

func (v *fakeMFAVault) Delete(path string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.data, path)
	return nil
}

type mfaFixture struct {
	r        chi.Router
	h        *StudioMFAHandler
	store    *fakeMFAStore
	vault    *fakeMFAVault
	us       *mockUserStore
	ts       *mockTokenStore
	audit    *mockAudit
	password string
	clock    time.Time
	session  string // a session token for the account
}

func newMFAFixture(t *testing.T) *mfaFixture {
	t.Helper()
	f := &mfaFixture{
		store: newFakeMFAStore(), vault: &fakeMFAVault{data: map[string]map[string]string{}},
		us: newMockUserStore(), ts: newMockTokenStore(), audit: &mockAudit{},
		password: testutil.FixturePassword("mfa-user"), clock: time.Unix(1_700_000_000, 0),
	}
	now := time.Now()
	f.us.users[mfaUserID] = &domain.User{ID: mfaUserID, Username: "mfauser", Email: "mfa@example.test", Role: "user", Active: true,
		PasswordHash: testutil.FixtureVerifiableHash(f.password), EmailVerifiedAt: &now, CreatedAt: &now}
	f.us.users[mfaAdminID] = &domain.User{ID: mfaAdminID, Username: "boss", Email: "boss@example.test", Role: "platform_admin", Active: true,
		PasswordHash: testutil.FixtureVerifiableHash(f.password), EmailVerifiedAt: &now, CreatedAt: &now}

	authH := NewAuthHandler(f.us, f.ts)
	authH.SetAuditLog(f.audit)
	f.h = NewStudioMFAHandler(f.store, f.vault, authH)
	f.h.now = func() time.Time { return f.clock }
	authH.SetStudioMFA(f.h)

	f.r = chi.NewRouter()
	f.r.Use(auth.ExtractAuth(&storeLookup{us: f.us, ts: f.ts}))
	f.r.Route("/api/auth", func(r chi.Router) {
		r.Post("/login", authH.Login)
		r.Post("/login/mfa", f.h.CompleteLogin)
		r.With(auth.RequireAuth, auth.RequireSessionCredential).Route("/mfa", func(r chi.Router) {
			r.Get("/", f.h.Status)
			r.Post("/enroll", f.h.Enroll)
			r.Post("/enroll/confirm", f.h.ConfirmEnrollment)
			r.Post("/disable", f.h.Disable)
		})
		r.With(auth.RequireAuth, auth.RequireSessionCredential).Post("/users/{userId}/mfa/reset", f.h.AdminReset)
	})
	f.session = f.signIn(t, "mfauser")
	return f
}

// signIn makes a session token the way the password step does, for accounts without MFA on.
func (f *mfaFixture) signIn(t *testing.T, username string) string {
	t.Helper()
	w := f.login(username)
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	token, _ := body["token"].(string)
	if w.Code != http.StatusOK || token == "" {
		t.Fatalf("sign in %s: %d %s", username, w.Code, w.Body.String())
	}
	return token
}

func (f *mfaFixture) login(username string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, routeLogin, strings.NewReader(`{"username":"`+username+`","password":"`+f.password+`"}`))
	req.Header.Set(ReturnSessionTokenHeader, "true")
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func (f *mfaFixture) call(method, path, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(ReturnSessionTokenHeader, "true")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

// withPassword is the JSON body of an enrolment call: the account password, and the code when there is one.
func (f *mfaFixture) withPassword(code string) string {
	if code == "" {
		return `{"password":"` + f.password + `"}`
	}
	return `{"password":"` + f.password + `","code":"` + code + `"}`
}

func decodeMFABody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	return out
}

// enrol runs enrol and confirm for the account and returns its secret and recovery codes.
func (f *mfaFixture) enrol(t *testing.T) (string, []string) {
	t.Helper()
	w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	if w.Code != http.StatusOK {
		t.Fatalf("enrol: %d %s", w.Code, w.Body.String())
	}
	secret := decodeMFABody(t, w)["secret"].(string)
	code, _ := totp.Code(secret, f.clock)
	w = f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword(code))
	if w.Code != http.StatusOK {
		t.Fatalf("confirm: %d %s", w.Code, w.Body.String())
	}
	var codes []string
	for _, c := range decodeMFABody(t, w)["recoveryCodes"].([]any) {
		codes = append(codes, c.(string))
	}
	f.clock = f.clock.Add(90 * time.Second)
	return secret, codes
}

func (f *mfaFixture) passwordStep(t *testing.T) string {
	t.Helper()
	w := f.login("mfauser")
	body := decodeMFABody(t, w)
	token, _ := body["mfaToken"].(string)
	if w.Code != http.StatusOK || body["mfaRequired"] != true || token == "" {
		t.Fatalf("password step: %d %s", w.Code, w.Body.String())
	}
	if _, leaked := body["token"]; leaked || strings.Contains(w.Header().Get("Set-Cookie"), "session") {
		t.Fatalf("the password alone must not open a session: %s %v", w.Body.String(), w.Header())
	}
	return token
}

func (f *mfaFixture) secondStep(token, field, value string) *httptest.ResponseRecorder {
	return f.call(http.MethodPost, mfaStepPath, "", `{"mfaToken":"`+token+`","`+field+`":"`+value+`"}`)
}

func TestStudioMFAOffByDefaultLoginIsUnchanged(t *testing.T) {
	f := newMFAFixture(t)
	if w := f.call(http.MethodGet, mfaStatus, f.session, ""); decodeMFABody(t, w)["enabled"] != false {
		t.Fatalf("no account is enrolled by default: %s", w.Body.String())
	}
	if f.signIn(t, "boss") == "" {
		t.Fatal("sign-in without MFA must still work")
	}
}

func TestStudioMFAHalfFinishedEnrolmentDoesNotChangeLogin(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	if w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword("")); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	f.signIn(t, "mfauser")
}

func TestStudioMFAEnrolSealsTheSecretAndNeverEchoesItAgain(t *testing.T) {
	f := newMFAFixture(t)
	w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	body := decodeMFABody(t, w)
	secret, _ := body["secret"].(string)
	uri, _ := body["otpauthUri"].(string)
	if secret == "" || !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "secret="+secret) {
		t.Fatalf("enrol answer: %s", w.Body.String())
	}
	if got := f.vault.data["studio-mfa/"+mfaUserID]["secret"]; got != secret {
		t.Fatalf("the secret must be in the vault, got %q", got)
	}
	if w := f.call(http.MethodGet, mfaStatus, f.session, ""); strings.Contains(w.Body.String(), secret) {
		t.Fatal("status must never carry the secret")
	}
}

func TestStudioMFAConfirmNeedsTheRightCodeAndShowsRecoveryCodesOnceHashed(t *testing.T) {
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	if len(codes) != 10 {
		t.Fatalf("want 10 recovery codes, got %d", len(codes))
	}
	for _, code := range codes {
		if _, stored := f.store.codes[mfaUserID][code]; stored {
			t.Fatal("a recovery code must be stored hashed, never as shown")
		}
		if _, hashed := f.store.codes[mfaUserID][hashRecovery(mfaUserID, code)]; !hashed {
			t.Fatalf("the slow hash of %q is not stored", code)
		}
		if _, fast := f.store.codes[mfaUserID][auth.HashToken(code)]; fast {
			t.Fatal("a recovery code must not be stored under a fast unsalted hash")
		}
	}
	again, _ := totp.Code(secret, f.clock)
	if w := f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword(again)); w.Code != http.StatusConflict {
		t.Fatalf("confirming twice must be refused before any code is read: %d", w.Code)
	}
}

func TestStudioMFAConfirmWithWrongCodeLeavesItPending(t *testing.T) {
	f := newMFAFixture(t)
	f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword(""))
	w := f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword("000000"))
	if w.Code != http.StatusBadRequest || strings.Contains(w.Body.String(), "secret") {
		t.Fatalf("wrong confirm code: %d %s", w.Code, w.Body.String())
	}
	if m := f.store.factors[mfaUserID]; m.Enrolled() {
		t.Fatal("a wrong code must not turn MFA on")
	}
	if w := f.call(http.MethodPost, mfaConfirm, f.session, `not json`); w.Code != http.StatusBadRequest {
		t.Fatalf("malformed body: %d", w.Code)
	}
}

func TestStudioMFAConfirmWithoutEnrolRefused(t *testing.T) {
	f := newMFAFixture(t)
	if w := f.call(http.MethodPost, mfaConfirm, f.session, f.withPassword("123456")); w.Code != http.StatusConflict {
		t.Fatalf("got %d", w.Code)
	}
}

func TestStudioMFAEnrolOnEnrolledAccountRefused(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	if w := f.call(http.MethodPost, mfaEnrollPath, f.session, f.withPassword("")); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("re-enrol: %d %s", w.Code, w.Body.String())
	}
}

func TestStudioMFALoginNeedsTheSecondStep(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	token := f.passwordStep(t)
	code, _ := totp.Code(secret, f.clock)
	w := f.secondStep(token, "code", code)
	body := decodeMFABody(t, w)
	if w.Code != http.StatusOK || body["token"] == nil || !strings.Contains(w.Header().Get("Set-Cookie"), "HttpOnly") {
		t.Fatalf("second step: %d %s", w.Code, w.Body.String())
	}
	if len(f.ts.tokens) < 2 {
		t.Fatal("a session must exist after the second step")
	}
}

func TestStudioMFAInterimTokenIsSingleUse(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	token := f.passwordStep(t)
	code, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(token, "code", code); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	f.clock = f.clock.Add(31 * time.Second)
	next, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(token, "code", next); w.Code != http.StatusUnauthorized {
		t.Fatalf("a spent interim token must not work again, got %d", w.Code)
	}
}

func TestStudioMFAInterimTokenExpires(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	token := f.passwordStep(t)
	f.clock = f.clock.Add(studioMFAChallengeTTL + time.Second)
	code, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(token, "code", code); w.Code != http.StatusUnauthorized {
		t.Fatalf("expired token: %d", w.Code)
	}
}

func TestStudioMFAUnknownTokenAndBadBodyAreRefusedAlike(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	expired := f.secondStep("no-such-token", "code", "123456")
	if expired.Code != http.StatusUnauthorized {
		t.Fatalf("unknown token: %d", expired.Code)
	}
	if w := f.call(http.MethodPost, mfaStepPath, "", `nope`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", w.Code)
	}
	if w := f.call(http.MethodPost, mfaStepPath, "", `{"code":"123456"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token at all: %d", w.Code)
	}
}

func TestStudioMFAReplayedCodeIsRefused(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	code, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", code); w.Code != http.StatusOK {
		t.Fatal(w.Body.String())
	}
	if w := f.secondStep(f.passwordStep(t), "code", code); w.Code != http.StatusUnauthorized {
		t.Fatalf("the same code twice: %d", w.Code)
	}
}

func TestStudioMFAWrongCodeAnswersNothingUseful(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	w := f.secondStep(f.passwordStep(t), "code", "000000")
	if w.Code != http.StatusUnauthorized || strings.Contains(w.Body.String(), secret) || strings.Contains(strings.ToLower(w.Body.String()), "lock") {
		t.Fatalf("wrong code: %d %s", w.Code, w.Body.String())
	}
}

func TestStudioMFALocksAfterRepeatedFailuresAndRecovers(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	for i := 0; i < studioMFAMaxFailures; i++ {
		if w := f.secondStep(f.passwordStep(t), "code", "000000"); w.Code != http.StatusUnauthorized {
			t.Fatalf("failure %d: %d", i, w.Code)
		}
	}
	good, _ := totp.Code(secret, f.clock)
	w := f.secondStep(f.passwordStep(t), "code", good)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("locked: %d %v", w.Code, w.Header())
	}
	f.clock = f.clock.Add(studioMFALockFor + time.Second)
	good, _ = totp.Code(secret, f.clock)
	if w := f.secondStep(f.passwordStep(t), "code", good); w.Code != http.StatusOK {
		t.Fatalf("after the lock runs out: %d %s", w.Code, w.Body.String())
	}
}

func TestStudioMFAInterimTokenBurnsAfterFewWrongCodes(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	token := f.passwordStep(t)
	for i := 0; i < studioMFAMaxAttempts; i++ {
		f.secondStep(token, "code", "000000")
	}
	good, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(token, "code", good); w.Code != http.StatusUnauthorized {
		t.Fatalf("a burnt token must refuse even the right code: %d", w.Code)
	}
}

func TestStudioMFARecoveryCodeSignsInOnce(t *testing.T) {
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", strings.ToLower(codes[0])); w.Code != http.StatusOK {
		t.Fatalf("recovery code: %d %s", w.Code, w.Body.String())
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[0]); w.Code != http.StatusUnauthorized {
		t.Fatalf("a spent recovery code: %d", w.Code)
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[1]); w.Code != http.StatusOK {
		t.Fatalf("another recovery code: %d", w.Code)
	}
}

func TestStudioMFASealedVaultFailsClosedButRecoveryCodesStillWork(t *testing.T) {
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	f.vault.sealed = true
	code, _ := totp.Code(secret, f.clock)
	w := f.secondStep(f.passwordStep(t), "code", code)
	if w.Code != http.StatusServiceUnavailable || strings.Contains(w.Body.String(), secret) {
		t.Fatalf("sealed vault: %d %s", w.Code, w.Body.String())
	}
	if w := f.secondStep(f.passwordStep(t), "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("an admin must still reach the unseal screen with a recovery code: %d", w.Code)
	}
}

func TestStudioMFASealedVaultDoesNotBurnTheInterimTokenOrCountAsGuesses(t *testing.T) {
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	f.vault.sealed = true
	token := f.passwordStep(t)
	for i := 0; i < studioMFAMaxAttempts+1; i++ {
		if w := f.secondStep(token, "code", "123456"); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("try %d: %d", i, w.Code)
		}
	}
	if f.store.factors[mfaUserID].Failures != 0 {
		t.Fatal("a vault that cannot answer is no wrong guess")
	}
	if w := f.secondStep(token, "recoveryCode", codes[0]); w.Code != http.StatusOK {
		t.Fatalf("the same token still takes a recovery code: %d", w.Code)
	}
}

func TestStudioMFAStoreFailureOnLoginFailsClosed(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	f.store.failNext = errors.New("db down")
	w := f.login("mfauser")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "db down") || strings.Contains(w.Header().Get("Set-Cookie"), "session") {
		t.Fatalf("a store error must not let the password open a session: %d %s", w.Code, w.Body.String())
	}
}

func TestStudioMFASecondStepRefusesAccountSuspendedMeanwhile(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	token := f.passwordStep(t)
	f.us.users[mfaUserID].Active = false
	code, _ := totp.Code(secret, f.clock)
	if w := f.secondStep(token, "code", code); w.Code != http.StatusUnauthorized {
		t.Fatalf("suspended between steps: %d", w.Code)
	}
}

func TestStudioMFAInterimTokenCookieWorksForOAuth(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	w := httptest.NewRecorder()
	token, required, err := f.h.Challenge(context.Background(), w, mfaUserID)
	if err != nil || !required || token == "" {
		t.Fatalf("challenge: %q %v %v", token, required, err)
	}
	cookie := w.Result().Cookies()
	if len(cookie) != 1 || !cookie[0].HttpOnly || cookie[0].Value != token {
		t.Fatalf("the cookie carries the interim token httpOnly: %+v", cookie)
	}
	code, _ := totp.Code(secret, f.clock)
	req := httptest.NewRequest(http.MethodPost, mfaStepPath, strings.NewReader(`{"code":"`+code+`"}`))
	req.AddCookie(cookie[0])
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("second step by cookie: %d %s", rec.Code, rec.Body.String())
	}
}

func TestStudioMFAChallengeForAccountWithoutMFAIsNotRequired(t *testing.T) {
	f := newMFAFixture(t)
	if token, required, err := f.h.Challenge(context.Background(), httptest.NewRecorder(), mfaUserID); err != nil || required || token != "" {
		t.Fatalf("got %q %v %v", token, required, err)
	}
}

func TestStudioMFADisableNeedsACurrentOrRecoveryCode(t *testing.T) {
	f := newMFAFixture(t)
	secret, codes := f.enrol(t)
	if w := f.call(http.MethodPost, mfaDisable, f.session, `{}`); w.Code != http.StatusBadRequest {
		t.Fatalf("no code: %d", w.Code)
	}
	// 400, not 401: Studio answers a 401 by signing the person out, and a typo is no reason to.
	if w := f.call(http.MethodPost, mfaDisable, f.session, `{"code":"000000"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("wrong code: %d", w.Code)
	}
	if !f.store.factors[mfaUserID].Enrolled() {
		t.Fatal("a wrong code must not disable")
	}
	code, _ := totp.Code(secret, f.clock)
	if w := f.call(http.MethodPost, mfaDisable, f.session, `{"code":"`+code+`"}`); w.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", w.Code, w.Body.String())
	}
	if f.store.factors[mfaUserID] != nil || len(f.vault.data) != 0 {
		t.Fatal("disable must drop the factor and the sealed secret")
	}
	f.signIn(t, "mfauser")
	_ = codes
	if len(f.audit.entries) == 0 || f.audit.entries[len(f.audit.entries)-1].Action != auditActionStudioMFADisable {
		t.Fatalf("disable must be audited: %+v", f.audit.entries)
	}
}

func TestStudioMFADisableByRecoveryCode(t *testing.T) {
	f := newMFAFixture(t)
	_, codes := f.enrol(t)
	if w := f.call(http.MethodPost, mfaDisable, f.session, `{"recoveryCode":"`+codes[3]+`"}`); w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

func TestStudioMFADisableWhenNotEnrolledIsRefused(t *testing.T) {
	f := newMFAFixture(t)
	if w := f.call(http.MethodPost, mfaDisable, f.session, `{"code":"123456"}`); w.Code != http.StatusConflict {
		t.Fatalf("%d", w.Code)
	}
}

func TestStudioMFAManagementNeedsASessionNotAnAccessToken(t *testing.T) {
	f := newMFAFixture(t)
	secret, _ := f.enrol(t)
	pat := testutil.FixtureToken("pat")
	now := time.Now()
	f.ts.tokens[auth.HashToken(pat)] = &domain.AccessToken{TokenHash: auth.HashToken(pat), UserID: mfaUserID, Scopes: "write", CreatedAt: &now}
	code, _ := totp.Code(secret, f.clock)
	for _, path := range []string{mfaEnrollPath, mfaConfirm, mfaDisable} {
		if w := f.call(http.MethodPost, path, pat, `{"code":"`+code+`"}`); w.Code != http.StatusForbidden {
			t.Fatalf("%s with an API token: %d", path, w.Code)
		}
	}
	if w := f.call(http.MethodGet, mfaStatus, pat, ""); w.Code != http.StatusForbidden {
		t.Fatalf("status with an API token: %d", w.Code)
	}
	if w := f.call(http.MethodPost, mfaDisable, "", `{}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d", w.Code)
	}
	if !f.store.factors[mfaUserID].Enrolled() {
		t.Fatal("nothing may have changed")
	}
}

func TestStudioMFAAdminResetClearsAnotherAccountAndIsAudited(t *testing.T) {
	cheapPasswords(t)
	f := newMFAFixture(t)
	f.enrol(t)
	admin := f.signIn(t, "boss")
	w := f.call(http.MethodPost, "/api/auth/users/"+mfaUserID+"/mfa/reset", admin, "")
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	if f.store.factors[mfaUserID] != nil || len(f.vault.data) != 0 {
		t.Fatal("reset must drop the factor and the sealed secret")
	}
	last := f.audit.entries[len(f.audit.entries)-1]
	if last.Action != auditActionStudioMFAReset || last.UserID != mfaAdminID || last.ResourceID != mfaUserID {
		t.Fatalf("audit entry: %+v", last)
	}
	f.signIn(t, "mfauser")
}

func TestStudioMFAAdminResetRefusesSelfAndUnknown(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	if w := f.call(http.MethodPost, "/api/auth/users/"+mfaUserID+"/mfa/reset", f.session, ""); w.Code != http.StatusForbidden {
		t.Fatalf("self reset must go through disable: %d", w.Code)
	}
	if !f.store.factors[mfaUserID].Enrolled() {
		t.Fatal("self reset must change nothing")
	}
	admin := f.signIn(t, "boss")
	if w := f.call(http.MethodPost, "/api/auth/users/nobody/mfa/reset", admin, ""); w.Code != http.StatusNotFound {
		t.Fatalf("unknown account: %d", w.Code)
	}
}

func TestStudioMFADeleteAccountDropsTheSealedSecret(t *testing.T) {
	f := newMFAFixture(t)
	f.enrol(t)
	if err := f.h.Forget(context.Background(), mfaUserID); err != nil {
		t.Fatal(err)
	}
	if f.store.factors[mfaUserID] != nil || len(f.vault.data) != 0 {
		t.Fatal("forget must drop everything")
	}
}
