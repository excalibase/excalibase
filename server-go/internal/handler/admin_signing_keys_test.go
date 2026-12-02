package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/pkg/vault"
)

type fakeKeyRing struct {
	calls  []string
	err    error
	status vault.RingStatus
}

func (f *fakeKeyRing) record(op string) error { f.calls = append(f.calls, op); return f.err }
func (f *fakeKeyRing) Stage() error           { return f.record("stage") }
func (f *fakeKeyRing) Promote() error         { return f.record("promote") }
func (f *fakeKeyRing) Retire() error          { return f.record("retire") }
func (f *fakeKeyRing) Emergency() error       { return f.record("emergency") }
func (f *fakeKeyRing) Status() (vault.RingStatus, error) {
	return f.status, f.err
}

func signingKeysRouter(rot *fakeKeyRing, published func(context.Context, string) error) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		NewAdminSigningKeysHandler(rot, published).routes(r)
	})
	return r
}

func postSigningKey(h http.Handler, op, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/admin/signing-key/"+op, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestSigningKeysStageRunsAfterTheCurrentKeyIsPublishedByAuth(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-now"}}}
	var asked []string
	h := signingKeysRouter(rot, func(_ context.Context, kid string) error { asked = append(asked, kid); return nil })
	if rec := postSigningKey(h, "stage", ""); rec.Code != http.StatusOK {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body)
	}
	if len(asked) != 1 || asked[0] != "kid-now" || len(rot.calls) != 1 {
		t.Fatalf("asked=%v calls=%v", asked, rot.calls)
	}
}

func TestSigningKeysStageRefusedWhileAuthDoesNotServeTheCurrentKid(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-now"}}}
	h := signingKeysRouter(rot, func(context.Context, string) error { return errors.New("not served") })
	if rec := postSigningKey(h, "stage", ""); rec.Code != http.StatusConflict {
		t.Fatalf("code = %d", rec.Code)
	}
	if len(rot.calls) != 0 {
		t.Fatalf("stage must not run: %v", rot.calls)
	}
}

func TestSigningKeysPromoteNeedsAuthToServeTheStagedKid(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Staged: &vault.KeyStatus{KID: "kid-next"}}}
	h := signingKeysRouter(rot, func(_ context.Context, kid string) error {
		if kid != "kid-next" {
			t.Errorf("checked %q", kid)
		}
		return errors.New("not served")
	})
	if rec := postSigningKey(h, "promote", ""); rec.Code != http.StatusConflict || len(rot.calls) != 0 {
		t.Fatalf("code = %d calls=%v", rec.Code, rot.calls)
	}
}

func TestSigningKeysEmergencyNeedsTheConfirmation(t *testing.T) {
	rot := &fakeKeyRing{}
	h := signingKeysRouter(rot, nil)
	if rec := postSigningKey(h, "emergency", `{}`); rec.Code != http.StatusBadRequest || len(rot.calls) != 0 {
		t.Fatalf("code = %d calls=%v", rec.Code, rot.calls)
	}
	if rec := postSigningKey(h, "emergency", `{"confirm":"expire-access-tokens"}`); rec.Code != http.StatusOK || len(rot.calls) != 1 {
		t.Fatalf("code = %d calls=%v", rec.Code, rot.calls)
	}
}

func TestSigningKeysRefusalsAreConflictsNotServerErrors(t *testing.T) {
	for _, refusal := range []error{vault.ErrAlreadyStaged, vault.ErrNothingStaged, vault.ErrPublishWindowOpen,
		vault.ErrPreviousStillLive, vault.ErrNoPrevious, vault.ErrRetireTooEarly, vault.ErrRingChanged} {
		rot := &fakeKeyRing{err: refusal}
		h := signingKeysRouter(rot, nil)
		op := "retire"
		if rec := postSigningKey(h, op, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), refusal.Error()) {
			t.Errorf("%v: code = %d body=%s", refusal, rec.Code, rec.Body)
		}
	}
}

func TestSigningKeysAnUnknownFailureHidesItsDetail(t *testing.T) {
	rot := &fakeKeyRing{err: errors.New("pq: password for 10.0.0.5 failed")}
	rec := postSigningKey(signingKeysRouter(rot, nil), "retire", "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "10.0.0.5") {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body)
	}
}

func TestSigningKeysStatusCarriesKidsOnly(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-now"}}}
	req := httptest.NewRequest(http.MethodGet, "/api/admin/signing-key/status", nil)
	rec := httptest.NewRecorder()
	signingKeysRouter(rot, nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kid-now") || strings.Contains(rec.Body.String(), "PRIVATE") {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body)
	}
}

func TestSigningKeysPromoteWithNothingStagedIsAConflictNotAPanic(t *testing.T) {
	rot := &fakeKeyRing{}
	h := signingKeysRouter(rot, func(context.Context, string) error { return nil })
	if rec := postSigningKey(h, "promote", ""); rec.Code != http.StatusConflict || len(rot.calls) != 0 {
		t.Fatalf("code = %d calls=%v", rec.Code, rot.calls)
	}
}
