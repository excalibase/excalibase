package handler

import (
	"context"
	"encoding/json"
	"errors"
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

const endedSignIn = "8f14e45f-ceea-467f-a0f6-3a1b2c4d5e6f"

func endSessions(t *testing.T, store *revokedRows, body string) (*httptest.ResponseRecorder, *revokedkeys.List) {
	t.Helper()
	list := revokedkeys.New(store, time.Hour)
	rec := httptest.NewRecorder()
	EndSessions(list)(rec, httptest.NewRequest(http.MethodPost, "/api/ended-sessions", strings.NewReader(body)))
	return rec, list
}

func endBody(project string, ids []string, expiresAt time.Time) string {
	body, _ := json.Marshal(map[string]any{"projectId": project, "sessionIds": ids, "expiresAt": expiresAt.Format(time.RFC3339)})
	return string(body)
}

func TestEndSessionsListsThemAndAnswers204(t *testing.T) {
	store := &revokedRows{}
	soon := time.Now().Add(20 * time.Minute)
	rec, list := endSessions(t, store, endBody("p1", []string{strings.ToUpper(endedSignIn), endedSignIn}, soon))
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(store.ended) != 1 || store.ended[0].SessionID != endedSignIn || !list.SessionEnded("p1", endedSignIn) {
		t.Fatalf("rows %+v", store.ended)
	}
}

func TestEndSessionsCapsAFarExpiry(t *testing.T) {
	store := &revokedRows{}
	rec, _ := endSessions(t, store, endBody("p1", []string{endedSignIn}, time.Now().Add(1000*time.Hour)))
	if rec.Code != http.StatusNoContent || len(store.ended) != 1 {
		t.Fatalf("%d %+v", rec.Code, store.ended)
	}
	if ahead := time.Until(store.ended[0].ExpiresAt); ahead > maxEndedFor || ahead < maxEndedFor-time.Minute {
		t.Fatalf("kept for %v", ahead)
	}
}

func TestEndSessionsWithNothingToListWritesNothing(t *testing.T) {
	store := &revokedRows{endedErr: errors.New("never asked")}
	rec, _ := endSessions(t, store, endBody("p1", []string{}, time.Now().Add(time.Hour)))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestEndSessionsThatCannotBeWrittenAnswers503(t *testing.T) {
	store := &revokedRows{endedErr: errors.New("pq: could not extend file: No space left on device")}
	rec, list := endSessions(t, store, endBody("p1", []string{endedSignIn}, time.Now().Add(time.Hour)))
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "space") || list.SessionEnded("p1", endedSignIn) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestEndSessionsRefusesBrokenInput(t *testing.T) {
	later := time.Now().Add(time.Hour)
	good := []string{endedSignIn}
	tooMany := make([]string, maxEndedSessions+1)
	for i := range tooMany {
		tooMany[i] = endedSignIn
	}
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"empty":                {"", 400},
		"not json":             {"{", 400},
		"two documents":        {endBody("p1", good, later) + "{}", 400},
		"no project":           {endBody("", good, later), 400},
		"odd project":          {endBody("p1\x00", good, later), 400},
		"long project":         {endBody(strings.Repeat("p", 65), good, later), 400},
		"no ids field":         {`{"projectId":"p1","expiresAt":"` + later.Format(time.RFC3339) + `"}`, 400},
		"not a uuid":           {endBody("p1", []string{endedSignIn, "7"}, later), 400},
		"uuid without hyphens": {endBody("p1", []string{strings.ReplaceAll(endedSignIn, "-", "")}, later), 400},
		"too many ids":         {endBody("p1", tooMany, later), 400},
		"no expiry":            {`{"projectId":"p1","sessionIds":[]}`, 400},
		"odd expiry":           {`{"projectId":"p1","sessionIds":[],"expiresAt":"tomorrow"}`, 400},
		"past expiry":          {endBody("p1", good, time.Now().Add(-time.Minute)), 400},
		"huge body":            {`{"projectId":"` + strings.Repeat("p", maxEndedSessionsBody) + `"}`, 413},
	} {
		store := &revokedRows{}
		if rec, _ := endSessions(t, store, tc.body); rec.Code != tc.want || len(store.ended) != 0 {
			t.Errorf("%s: %d %s, %d rows", name, rec.Code, rec.Body, len(store.ended))
		}
	}
}

func TestTheListCarriesTheSessionsBesideTheKeys(t *testing.T) {
	store := &revokedRows{
		rows:  []domain.RevokedAPIKey{{ProjectID: "p1", KeyID: 4, RevokedAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}},
		ended: []domain.EndedSession{{ProjectID: "p1", SessionID: endedSignIn, ExpiresAt: time.Now().Add(time.Hour)}},
	}
	serve := RevokedKeys(revokedkeys.New(store, time.Hour))
	read := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		serve(rec, httptest.NewRequest(http.MethodGet, "/api/revoked-api-keys", nil))
		return rec
	}
	rec := read()
	// The previous engine reads "keys" alone and every row of it: no session may be in there.
	var old struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &old); err != nil || len(old.Keys) != 1 || old.Keys[0]["revokedAt"] != "2026-12-24T10:00:00Z" {
		t.Fatalf("the old shape: %v %s", err, rec.Body)
	}
	if !strings.HasSuffix(rec.Body.String(), `,"sessions":["`+endedSignIn+`"]}`) {
		t.Fatalf("%s", rec.Body)
	}
	before := rec.Header().Get("ETag")
	store.ended = nil
	if read().Header().Get("ETag") == before {
		t.Fatal("the version does not change with the sessions")
	}
	store.endedErr = errors.New("down")
	if failed := read(); failed.Code != http.StatusServiceUnavailable {
		t.Fatalf("half a list is never served: %d %s", failed.Code, failed.Body)
	}
}

// Functions and end-user storage verify through VerifyEndUser.
func TestFunctionsAndStorageRefuseAnEndedSession(t *testing.T) {
	v, priv := setupVaultWithSigningKey(t)
	h := NewFunctionHandler(nil, nil, nil, nil, nil, "")
	h.SetVault(v)
	h.SetAudienceRequirement(true, "excalibase:")
	list := revokedkeys.New(&revokedRows{}, time.Hour)
	if err := list.EndSessions(context.Background(), appProject, []string{endedSignIn}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	h.SetRevokedKeys(list)
	verify := func(extra jwt.MapClaims) error {
		claims := jwt.MapClaims{
			"projectId": appProject, "role": "user", "aud": []string{"excalibase:" + appProject},
			"iat": float64(time.Now().Unix()), "exp": float64(time.Now().Add(time.Hour).Unix()),
		}
		maps.Copy(claims, extra)
		_, err := h.VerifyEndUser(signES256(t, priv, claims), appProject)
		return err
	}
	for name, id := range map[string]string{"as listed": endedSignIn, "other case": strings.ToUpper(endedSignIn)} {
		var coded *codedJWTError
		if err := verify(jwt.MapClaims{"session_id": id}); !errors.As(err, &coded) || coded.Code() != errCodeSessionEnded {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, claims := range map[string]jwt.MapClaims{
		"a new sign-in":          {"session_id": "0c9a9a1e-1111-4222-8333-444455556666"},
		"a token without the id": {},
		"an odd claim":           {"session_id": 7},
		"not a uuid":             {"session_id": "abc"},
	} {
		if err := verify(claims); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func (s *listStore) RecordEndedSessions(context.Context, string, []string, time.Time, time.Time) error {
	return nil
}
func (s *listStore) EndedSessions(context.Context, time.Time) ([]domain.EndedSession, error) {
	return nil, nil
}
