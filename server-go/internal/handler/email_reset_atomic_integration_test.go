//go:build integration

package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// mailedReset is an account with a session and a reset link in its mail.
type mailedReset struct {
	store   *postgres.Store
	handler *EmailTokensHandler
	user    *domain.User
	token   string
}

func newMailedReset(t *testing.T) mailedReset {
	t.Helper()
	store := pgtest.New(t)
	sender := &capturingSender{}
	h := NewEmailTokensHandler(store.DB(), sender, store, "https://app.example.com", "Excalibase")
	h.SetVerifier(NewEmailVerifier(store, sender, "https://app.example.com", "Excalibase"))
	h.runInBackground = func(f func()) { f() }
	user := &domain.User{ID: "user-atomic", Username: testutil.FixturePassword("atomic"), Email: "a@example.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(credgen.Unchecked(context.Background()), user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	h.SendReset(httptest.NewRecorder(), httptest.NewRequest("POST", "/reset/send", strings.NewReader(`{"email":"a@example.com"}`)))
	return mailedReset{store: store, handler: h, user: user, token: tokenFromURL(sender.message().HTMLBody)}
}

func (m mailedReset) confirm() *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	m.handler.ConfirmReset(w, httptest.NewRequest("POST", "/reset/confirm",
		strings.NewReader(`{"token":"`+m.token+`","newPassword":"Brand-new-pass9"}`)))
	return w
}

func (m mailedReset) account(t *testing.T) *domain.User {
	t.Helper()
	user, err := m.store.FindUserByID(context.Background(), m.user.ID)
	if err != nil || user == nil {
		t.Fatalf("find the user: %v", err)
	}
	return user
}

func (m mailedReset) passwordHash(t *testing.T) string {
	t.Helper()
	return m.account(t).PasswordHash
}

func (m mailedReset) tokens(t *testing.T) int {
	t.Helper()
	tokens, err := m.store.ListTokensByUser(context.Background(), m.user.ID)
	if err != nil {
		t.Fatal(err)
	}
	return len(tokens)
}

func (m mailedReset) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := m.store.DB().ExecContext(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// refuse makes the database turn down one write until the returned call.
func (m mailedReset) refuse(t *testing.T, on string) (allow func()) {
	t.Helper()
	m.exec(t, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	m.exec(t, `CREATE TRIGGER refuse BEFORE `+on+` FOR EACH ROW EXECUTE FUNCTION refuse()`)
	return func() { m.exec(t, `DROP FUNCTION refuse() CASCADE`) }
}

// failedReset confirms while a write is refused: the user is told to try again,
// in our own words, and nothing changed.
func (m mailedReset) failedReset(t *testing.T) {
	t.Helper()
	w := m.confirm()
	body := w.Body.String()
	if w.Code != http.StatusInternalServerError || !strings.Contains(body, "try again") {
		t.Fatalf("failing reset: %d %s", w.Code, body)
	}
	if strings.Contains(body, "refused") || strings.Contains(body, "pq") {
		t.Fatalf("the answer carries the database's text: %s", body)
	}
	if m.passwordHash(t) != m.user.PasswordHash {
		t.Fatal("the password changed although the reset failed")
	}
}

// Whatever part of the change fails, nothing of it happens and the link still works.
func TestEmailTokens_AResetThatFailsLeavesTheLinkUsable(t *testing.T) {
	for name, on := range map[string]string{
		"saving the password": "UPDATE ON users",
		"ending the sessions": "DELETE ON access_tokens",
	} {
		t.Run(name, func(t *testing.T) {
			m := newMailedReset(t)
			seedToken(t, m.store, m.user.ID, "hash-atomic-session", "session")
			allow := m.refuse(t, on)
			m.failedReset(t)
			allow()

			if w := m.confirm(); w.Code != http.StatusOK {
				t.Fatalf("the same link afterwards: %d %s", w.Code, w.Body.String())
			}
			if m.passwordHash(t) == m.user.PasswordHash {
				t.Fatal("the password did not change")
			}
			if w := m.confirm(); w.Code != http.StatusBadRequest {
				t.Fatalf("a second use: %d %s", w.Code, w.Body.String())
			}
		})
	}
}

// Of two uses at once one wins; the other waits for it and gets nothing.
func TestEmailTokens_ASecondUseWaitsForTheFirstAndGetsNothing(t *testing.T) {
	m := newMailedReset(t)
	m.exec(t, `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.5); RETURN NEW; END $$`)
	m.exec(t, `CREATE TRIGGER slow BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION slow()`)
	codes := make(chan int, 2)
	for range 2 {
		go func() { codes <- m.confirm().Code }()
	}
	first, second := <-codes, <-codes
	if first+second != http.StatusOK+http.StatusBadRequest {
		t.Fatalf("got %d and %d, want one 200 and one 400", first, second)
	}
}

// A sign-in with the old password can be waiting on the account while the reset
// commits; it then saves no session.
func TestEmailTokens_ASessionSavedWhileTheResetRanDoesNotStay(t *testing.T) {
	m := newMailedReset(t)
	before := m.account(t)
	m.exec(t, `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(1); RETURN NEW; END $$`)
	m.exec(t, `CREATE TRIGGER slow BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION slow()`)
	done := make(chan int, 1)
	go func() { done <- m.confirm().Code }()
	waitForSleep(t, m.store)
	now := time.Now()
	later := now.Add(time.Hour)
	err := m.store.CreateSessionToken(auth.Stamp(context.Background(), before), &domain.AccessToken{
		TokenHash: "hash-late-session", TokenPrefix: "hash-lat", UserID: m.user.ID, Name: "login",
		Scopes: auth.ScopeSession, CreatedAt: &now, ExpiresAt: &later,
	}, domain.StudioSessionOrigin{Method: "login"})
	if code := <-done; code != http.StatusOK {
		t.Fatalf("reset: %d", code)
	}
	if !errors.Is(err, credgen.ErrStale) {
		t.Fatalf("saving the session: %v, want it refused", err)
	}
	if n := m.tokens(t); n != 0 {
		t.Fatalf("%d sessions left", n)
	}
}

// waitForSleep returns once a statement is asleep in the trigger.
func waitForSleep(t *testing.T, store *postgres.Store) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var asleep bool
		if err := store.DB().QueryRowContext(context.Background(),
			`SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event = 'PgSleep')`).Scan(&asleep); err != nil {
			t.Fatal(err)
		}
		if asleep {
			return
		}
	}
	t.Fatal("the reset never reached the update")
}
