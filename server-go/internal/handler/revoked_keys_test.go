package handler

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/revokedkeys"
)

type revokedRows struct {
	rows []domain.RevokedAPIKey
	err  error

	ended    []domain.EndedSession
	endedErr error
}

func (s *revokedRows) RecordRevokedAPIKey(context.Context, domain.RevokedAPIKey) (bool, error) {
	return s.err == nil, s.err
}
func (s *revokedRows) RemoveRevokedAPIKey(context.Context, domain.RevokedAPIKey) error { return s.err }
func (s *revokedRows) RevokedAPIKeys(context.Context, time.Time) ([]domain.RevokedAPIKey, error) {
	return s.rows, s.err
}
func (s *revokedRows) SweepRevokedAPIKeys(context.Context, time.Time) error { return nil }

func TestRevokedKeysAnswersTheListAndNothingWhenUnchanged(t *testing.T) {
	store := &revokedRows{rows: []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}}}
	serve := RevokedKeys(revokedkeys.New(store, time.Hour))
	read := func(version string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/revoked-api-keys", nil)
		req.Header.Set("If-None-Match", version)
		rec := httptest.NewRecorder()
		serve(rec, req)
		return rec
	}
	first := read("")
	want := `{"keys":[{"projectId":"p1","keyId":4,"revokedAt":"2026-12-24T10:00:00Z"}],"sessions":[]}`
	if first.Code != http.StatusOK || first.Body.String() != want {
		t.Fatalf("%d %s", first.Code, first.Body)
	}
	version := first.Header().Get("ETag")
	if again := read(version); again.Code != http.StatusNotModified || again.Body.Len() != 0 {
		t.Fatalf("unchanged: %d %s", again.Code, again.Body)
	}
	store.rows = []domain.RevokedAPIKey{}
	if changed := read(version); changed.Code != http.StatusOK || changed.Body.String() != `{"keys":[],"sessions":[]}` {
		t.Fatalf("changed: %d %s", changed.Code, changed.Body)
	}
	store.err = errors.New("down")
	if failed := read(version); failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("unreadable is never an empty list: %d", failed.Code)
	}
}

// A revoked API key's token invokes no function and reaches no file (EXC-1221).
func TestFunctionHandler_RefusesARevokedKeysToken(t *testing.T) {
	v, priv := setupVaultWithSigningKey(t)
	h := NewFunctionHandler(nil, nil, nil, nil, nil, "")
	h.SetVault(v)
	h.SetAudienceRequirement(true, "excalibase:")
	list := revokedkeys.New(&revokedRows{rows: []domain.RevokedAPIKey{{ProjectID: appProject, KeyID: 4, RevokedAt: time.Now()}}}, time.Hour)
	if err := list.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.SetRevokedKeys(list)
	token := func(extra jwt.MapClaims) string {
		claims := jwt.MapClaims{
			"projectId": appProject, "role": "anon", "aud": []string{"excalibase:" + appProject},
			"iat": float64(time.Now().Unix()), "exp": float64(time.Now().Add(time.Hour).Unix()),
		}
		maps.Copy(claims, extra)
		return signES256(t, priv, claims)
	}

	_, err := h.VerifyEndUser(token(jwt.MapClaims{"keyId": float64(4)}), appProject)
	var coded *codedJWTError
	if !errors.As(err, &coded) || coded.Code() != errCodeKeyRevoked {
		t.Fatalf("a revoked key's token: %v", err)
	}
	for name, claims := range map[string]jwt.MapClaims{"another key": {"keyId": float64(5)}, "a signed-in user": {"userId": float64(7)}} {
		if _, err := h.VerifyEndUser(token(claims), appProject); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestARevokeThatIsNotListedSaysSo(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSDKKeyError(rec, revokedkeys.ErrNotListed)
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "press Revoke again") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestARevokeThatDidNotStartSaysNothingChanged(t *testing.T) {
	rec := httptest.NewRecorder()
	writeSDKKeyError(rec, fmt.Errorf("%w: down", revokedkeys.ErrNotListed))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "nothing changed") {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func (s *revokedRows) RecordEndedSessions(_ context.Context, projectID string, ids []string, expiresAt, _ time.Time) error {
	if s.endedErr != nil {
		return s.endedErr
	}
	for _, id := range ids {
		s.ended = append(s.ended, domain.EndedSession{ProjectID: projectID, SessionID: id, ExpiresAt: expiresAt})
	}
	return nil
}
func (s *revokedRows) EndedSessions(context.Context, time.Time) ([]domain.EndedSession, error) {
	return s.ended, s.endedErr
}
