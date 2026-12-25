package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// overtakenSessions and overtakenChallenges refuse the save as the database does
// when the account was renewed after the sign-in read it.
type overtakenSessions struct{ *mockTokenStore }

func (overtakenSessions) CreateSessionToken(context.Context, *domain.AccessToken, domain.StudioSessionOrigin) error {
	return credgen.ErrStale
}

type overtakenChallenges struct{ *fakeMFAStore }

func (overtakenChallenges) CreateStudioMFAChallenge(context.Context, string, string, time.Time) error {
	return credgen.ErrStale
}

func TestAnOvertakenSignInAsksToSignInAgain(t *testing.T) {
	for name, attempt := range map[string]func(*testing.T, *mfaFixture) *httptest.ResponseRecorder{
		"password, saving the session": func(_ *testing.T, f *mfaFixture) *httptest.ResponseRecorder {
			f.h.auth.tokenStore = overtakenSessions{f.ts}
			return f.login("mfauser")
		},
		"password, starting the second step": func(t *testing.T, f *mfaFixture) *httptest.ResponseRecorder {
			f.enrol(t)
			f.h.store = overtakenChallenges{f.store}
			return f.login("mfauser")
		},
		"code, saving the session": func(t *testing.T, f *mfaFixture) *httptest.ResponseRecorder {
			_, recovery := f.enrol(t)
			token := f.passwordStep(t)
			f.h.auth.tokenStore = overtakenSessions{f.ts}
			return f.secondStep(token, "recoveryCode", recovery[0])
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := attempt(t, newMFAFixture(t))
			if w.Code != http.StatusUnauthorized || decodeMFABody(t, w)["error"] != staleSignIn {
				t.Fatalf("got %d %s", w.Code, w.Body.String())
			}
		})
	}
}
