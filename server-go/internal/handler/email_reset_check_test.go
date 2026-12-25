package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	sqlmock "github.com/DATA-DOG/go-sqlmock"
	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// userByID answers FindUserByID from a fixed answer.
type userByID struct {
	user *domain.User
	err  error
}

func (u userByID) FindUserByEmail(context.Context, string) (*domain.User, error) { return nil, nil }
func (u userByID) FindUserByID(context.Context, string) (*domain.User, error) {
	return u.user, u.err
}
func (u userByID) ResetPasswordByLink(context.Context, storage.PasswordResetByLink) (int, error) {
	return 0, nil
}

func checkReset(t *testing.T, h *EmailTokensHandler, body string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.CheckReset(w, httptest.NewRequest(http.MethodPost, "/reset/check", strings.NewReader(body)))
	return w
}

func resetRow(expires time.Time, consumed any) *sqlmock.Rows {
	return sqlmock.NewRows([]string{"user_id", "expires_at", "consumed_at"}).
		AddRow("u1", expires.Format(time.RFC3339), consumed)
}

func TestCheckReset_AnswersFromTheStoredLink(t *testing.T) {
	live := time.Now().Add(time.Hour)
	cases := []struct {
		name  string
		rows  *sqlmock.Rows
		err   error
		user  *domain.User
		valid bool
	}{
		{"open link", resetRow(live, nil), nil, &domain.User{ID: "u1"}, true},
		{"unknown token", sqlmock.NewRows([]string{"user_id", "expires_at", "consumed_at"}), nil, nil, false},
		{"used link", resetRow(live, time.Now().Format(time.RFC3339)), nil, &domain.User{ID: "u1"}, false},
		{"expired link", resetRow(time.Now().Add(-time.Minute), nil), nil, &domain.User{ID: "u1"}, false},
		{"account gone", resetRow(live, nil), nil, nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			db, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			mock.ExpectQuery(`SELECT user_id, expires_at, consumed_at FROM password_resets`).WillReturnRows(tc.rows)
			h := NewEmailTokensHandler(db, nil, userByID{user: tc.user}, "https://app", "App")
			w := checkReset(t, h, `{"token":"abc"}`)
			want := `{"valid":false}`
			if tc.valid {
				want = `{"valid":true}`
			}
			if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want {
				t.Fatalf("got %d %s, want 200 %s", w.Code, w.Body.String(), want)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Error(err)
			}
		})
	}
}

// A check only reads: it never writes, so it cannot use a link up.
func TestCheckReset_NeverWrites(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	mock.ExpectQuery(`SELECT`).WillReturnRows(resetRow(time.Now().Add(time.Hour), nil))
	h := NewEmailTokensHandler(db, nil, userByID{user: &domain.User{ID: "u1"}}, "https://app", "App")
	checkReset(t, h, `{"token":"abc"}`)
	// sqlmock fails any statement that was not expected, such as an UPDATE.
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Error(err)
	}
}

func TestCheckReset_RequiresAToken(t *testing.T) {
	h := NewEmailTokensHandler(nil, nil, nil, "https://app", "App")
	for _, body := range []string{``, `{}`, `{"token":""}`, `not json`} {
		if w := checkReset(t, h, body); w.Code != http.StatusBadRequest {
			t.Errorf("body %q: got %d, want 400", body, w.Code)
		}
	}
}

// A store that cannot answer is not "expired": Studio keeps the form.
func TestCheckReset_AStoreErrorIsNotAnExpiredLink(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	mock.ExpectQuery(`SELECT`).WillReturnError(errors.New("connection reset"))
	h := NewEmailTokensHandler(db, nil, userByID{}, "https://app", "App")
	w := checkReset(t, h, `{"token":"abc"}`)
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "connection reset") {
		t.Fatalf("got %d %s, want 500 without the cause", w.Code, w.Body.String())
	}
}

func TestCheckReset_AUserLookupErrorIsNotAnExpiredLink(t *testing.T) {
	db, mock, _ := sqlmock.New()
	defer db.Close()
	mock.ExpectQuery(`SELECT`).WillReturnRows(resetRow(time.Now().Add(time.Hour), nil))
	h := NewEmailTokensHandler(db, nil, userByID{err: errors.New("down")}, "https://app", "App")
	if w := checkReset(t, h, `{"token":"abc"}`); w.Code != http.StatusInternalServerError {
		t.Fatalf("got %d, want 500", w.Code)
	}
}

// The check is limited like the other link routes, per client.
func TestCheckResetIsLimitedPerClient(t *testing.T) {
	r, _ := mailRouter(&countingUsers{lookups: map[string]int{}}, true)
	last := 0
	for i := 0; i < 40; i++ {
		last = postFromIP(r, "/reset/check", "203.0.113.9", `{}`)
	}
	if last != http.StatusTooManyRequests {
		t.Errorf("forty checks from one client, last answered %d, want 429", last)
	}
}

func TestCheckResetIsMountedPublic(t *testing.T) {
	h := NewEmailTokensHandler(nil, nil, nil, "https://app", "App")
	r := chi.NewRouter()
	h.Routes(r)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/reset/check", strings.NewReader(`{}`)))
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d, want 400 from the handler (route mounted, no auth gate)", w.Code)
	}
}
