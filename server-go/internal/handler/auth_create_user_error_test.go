package handler

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// An admin-made account that meets a unique constraint is told in words, never in the database's own (EXC-1069, B55).
func TestAuthCreateUser_ADuplicateAccountIsAConflictInWords(t *testing.T) {
	us := newMockUserStore()
	us.failSave, us.saveErr = true, fmt.Errorf("create user: %w", storage.ErrUserExists)
	r := setupAuthRouter(t, us, newMockTokenStore())
	w := doRequest(r, "POST", routeAuthUsers,
		fmt.Sprintf(`{"username":"dup","email":"dup@example.com","password":%q,"role":"platform_viewer"}`, testutil.FixturePassword("dup-user")))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "username or email already in use") {
		t.Fatalf("status %d %s, want 409 in words", w.Code, w.Body.String())
	}
}

// The control: any other store failure is ours: a plain 500, with none of the store's text.
func TestAuthCreateUser_AnyOtherFailureIsAPlain500WithNoStoreText(t *testing.T) {
	us := newMockUserStore()
	us.failSave, us.saveErr = true, errors.New(`pq: duplicate key value violates unique constraint "users_username_key" at 10.42.3.7:5432 (relation "users")`)
	r := setupAuthRouter(t, us, newMockTokenStore())
	w := doRequest(r, "POST", routeAuthUsers,
		fmt.Sprintf(`{"username":"dup","email":"dup@example.com","password":%q,"role":"platform_viewer"}`, testutil.FixturePassword("dup-user")))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("status %d %s, want 500", w.Code, w.Body.String())
	}
	for _, leaked := range []string{"constraint", "users_username_key", "pq", "relation", "10.42.3.7", "duplicate key"} {
		if strings.Contains(w.Body.String(), leaked) {
			t.Fatalf("%q reached the caller: %s", leaked, w.Body.String())
		}
	}
}
