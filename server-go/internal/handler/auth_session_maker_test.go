package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// makerRecordingStore remembers who the request's context says a session answers to.
type makerRecordingStore struct {
	*mockTokenStore
	maker string
}

func (s *makerRecordingStore) CreateSessionToken(ctx context.Context, t *domain.AccessToken, origin domain.StudioSessionOrigin) error {
	s.maker = credgen.MakerOf(ctx, t.UserID)
	return s.mockTokenStore.CreateSessionToken(ctx, t, origin)
}

// Sign-in runs behind the auth middleware, which reads whatever cookie the browser holds: a stale cookie of
// another account (and a token it was made with) is on the request. The session answers to nobody but the
// account that signed in.
func TestStartSession_AStaleCookieOfAnotherAccountIsNotTheSessionsMaker(t *testing.T) {
	signedIn := &domain.User{ID: "user-u", Username: "u", Active: true, Role: "user"}
	stale := &domain.User{ID: "user-x", Username: "x", Active: true, Role: "user"}
	for name, tc := range map[string]struct {
		request func(ctx context.Context) context.Context
	}{
		"the other account's stamp": {func(ctx context.Context) context.Context { return auth.Stamp(ctx, stale) }},
		"the maker of the other account's token": {func(ctx context.Context) context.Context {
			return credgen.WithMadeBy(auth.Stamp(ctx, stale), "admin-a")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			store := &makerRecordingStore{mockTokenStore: newMockTokenStore()}
			h := NewAuthHandler(newMockUserStore(), store)
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
			req = req.WithContext(tc.request(req.Context()))
			if _, _, err := h.startSession(req, httptest.NewRecorder(), signedIn, "login"); err != nil {
				t.Fatal(err)
			}
			if store.maker != "" {
				t.Fatalf("the session answers to %q, want nobody", store.maker)
			}
		})
	}
}
