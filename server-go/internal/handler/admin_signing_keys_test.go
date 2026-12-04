package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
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
func (f *fakeKeyRing) MirrorLegacy() error    { return f.record("mirror-legacy") }
func (f *fakeKeyRing) Status() (vault.RingStatus, error) {
	return f.status, f.err
}

type memoryAudit struct {
	entries []domain.AuditEntry
	err     error
}

func (m *memoryAudit) LogAudit(_ context.Context, entry *domain.AuditEntry) error {
	m.entries = append(m.entries, *entry)
	return m.err
}

func signingKeysRouter(rot *fakeKeyRing, published func(context.Context, string) error) http.Handler {
	return signingKeysRouterAudited(rot, published, &memoryAudit{})
}

func signingKeysRouterAudited(rot *fakeKeyRing, published func(context.Context, string) error, audit auditWriter) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		NewAdminSigningKeysHandler(rot, published, audit).routes(r)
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
		vault.ErrPreviousStillLive, vault.ErrNoPrevious, vault.ErrRetireTooEarly, vault.ErrRingChanged, vault.ErrLegacyStale} {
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

// The audit row is written once the operation has run and before the follow-up status read, so a status
// failure cannot lose it; a refused attempt is audited too, with the reason.
func TestSigningKeysAuditTheOperationBeforeTheStatusReadAndRefusalsToo(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-now"}}}
	audit := &memoryAudit{}
	h := signingKeysRouterAudited(rot, nil, audit)
	if rec := postSigningKey(h, "retire", ""); rec.Code != http.StatusOK {
		t.Fatalf("code = %d", rec.Code)
	}
	rot.err = vault.ErrRetireTooEarly
	if rec := postSigningKey(h, "retire", ""); rec.Code != http.StatusConflict {
		t.Fatalf("code = %d", rec.Code)
	}
	if len(audit.entries) != 2 {
		t.Fatalf("entries = %+v", audit.entries)
	}
	ok, refused := audit.entries[0], audit.entries[1]
	if ok.Action != "signing_key.retire" || ok.Resource != "signing_key" || !strings.Contains(ok.Details, `"outcome":"done"`) {
		t.Errorf("ok entry = %+v", ok)
	}
	if refused.Action != "signing_key.retire" || !strings.Contains(refused.Details, `"outcome":"refused"`) || !strings.Contains(refused.Details, "retire") {
		t.Errorf("refused entry = %+v", refused)
	}
}

func TestSigningKeysAuditSurvivesAFailingStatusRead(t *testing.T) {
	rot := &statusFailsAfterDo{}
	audit := &memoryAudit{}
	h := signingKeysRouterAudited(&rot.fakeKeyRing, nil, audit)
	_ = h
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) { NewAdminSigningKeysHandler(rot, nil, audit).routes(r) })
	rec := postSigningKey(r, "retire", "")
	if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"done"`) {
		t.Fatalf("entries = %+v code=%d", audit.entries, rec.Code)
	}
}

type statusFailsAfterDo struct{ fakeKeyRing }

func (s *statusFailsAfterDo) Status() (vault.RingStatus, error) {
	return vault.RingStatus{}, errors.New("store down")
}

func TestSigningKeysEmergencyDeniedWithoutConfirmationIsAudited(t *testing.T) {
	audit := &memoryAudit{}
	h := signingKeysRouterAudited(&fakeKeyRing{}, nil, audit)
	postSigningKey(h, "emergency", `{}`)
	if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"refused"`) {
		t.Fatalf("entries = %+v", audit.entries)
	}
}

func TestSigningKeysMirrorLegacyRunsAndAHalfDoneRotationNamesTheRepair(t *testing.T) {
	rot := &fakeKeyRing{}
	h := signingKeysRouter(rot, nil)
	if rec := postSigningKey(h, "mirror-legacy", ""); rec.Code != http.StatusOK || len(rot.calls) != 1 || rot.calls[0] != "mirror-legacy" {
		t.Fatalf("code = %d calls=%v", rec.Code, rot.calls)
	}
	half := &fakeKeyRing{err: vault.ErrLegacyNotMirrored}
	rec := postSigningKey(signingKeysRouter(half, nil), "promote", "")
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "mirror-legacy") {
		t.Fatalf("code = %d body=%s", rec.Code, rec.Body)
	}
}

// Every auth pod must publish the key before a stage or promote goes on; the status lists what each serves.
func TestSigningKeysStatusListsWhatEachAuthPodServes(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-now"}}}
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := NewAdminSigningKeysHandler(rot, nil, &memoryAudit{})
		h.pods = func(context.Context) []AuthPodKeys {
			return []AuthPodKeys{{Pod: "10.0.0.1", Kids: []string{"kid-now"}}, {Pod: "10.0.0.2", Error: "unreachable"}}
		}
		h.routes(r)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/admin/signing-key/status", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, "10.0.0.1") || !strings.Contains(body, "unreachable") || !strings.Contains(body, "authPods") {
		t.Fatalf("code = %d body=%s", rec.Code, body)
	}
}

func TestSigningKeysEveryChangeSignalsAuthAndASignalFailureDoesNotUndoIt(t *testing.T) {
	for _, op := range []string{"stage", "promote", "retire", "mirror-legacy"} {
		rot := &fakeKeyRing{status: vault.RingStatus{Staged: &vault.KeyStatus{KID: "kid-next"}}}
		signals := 0
		r := chi.NewRouter()
		r.Route("/api/admin/signing-key", func(r chi.Router) {
			NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}).WithNotify(func(context.Context) error { signals++; return errors.New("bus down") }).routes(r)
		})
		if rec := postSigningKey(r, op, ""); rec.Code != http.StatusOK || signals != 1 {
			t.Errorf("%s: code = %d signals = %d", op, rec.Code, signals)
		}
	}
	rot := &fakeKeyRing{}
	signals := 0
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}).WithNotify(func(context.Context) error { signals++; return nil }).routes(r)
	})
	postSigningKey(r, "emergency", `{"confirm":"expire-access-tokens"}`)
	rot.err = vault.ErrRetireTooEarly
	postSigningKey(r, "retire", "")
	if signals != 1 {
		t.Fatalf("signals = %d: an emergency signals, a refused retire does not", signals)
	}
}

// After an emergency or a retire, a pod still serving a key the ring no longer holds is a pod that trusts a
// retired key: the status names it so the operator sees it instead of assuming the signal arrived.
func TestSigningKeysStatusFlagsPodsStillServingAKeyTheRingNoLongerHolds(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := NewAdminSigningKeysHandler(rot, nil, &memoryAudit{})
		h.pods = func(context.Context) []AuthPodKeys {
			return []AuthPodKeys{{Pod: "10.0.0.1", Kids: []string{"kid-new"}}, {Pod: "10.0.0.2", Kids: []string{"kid-new", "kid-old"}}}
		}
		h.routes(r)
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/signing-key/status", nil))
	var body struct {
		Warnings []string      `json:"warnings"`
		AuthPods []AuthPodKeys `json:"authPods"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Warnings) != 1 || !strings.Contains(body.Warnings[0], "10.0.0.2") || !strings.Contains(body.Warnings[0], "kid-old") {
		t.Fatalf("warnings = %v", body.Warnings)
	}
	if len(body.AuthPods[0].Unexpected) != 0 || len(body.AuthPods[1].Unexpected) != 1 {
		t.Fatalf("pods = %+v", body.AuthPods)
	}
}

func TestSigningKeysAnEmergencyAnswersWithTheWarningWhenAPodStillServesTheOldKey(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := fastSettle(NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}))
		h.pods = func(context.Context) []AuthPodKeys {
			return []AuthPodKeys{{Pod: "10.0.0.2", Kids: []string{"kid-old"}}}
		}
		h.routes(r)
	})
	rec := postSigningKey(r, "emergency", `{"confirm":"expire-access-tokens"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kid-old") || !strings.Contains(rec.Body.String(), "warnings") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
}

// The ring is rotated even when only the legacy mirror failed: auth must still be told, and the audit says so.
func TestSigningKeysAHalfDoneRotationStillSignalsAndAuditsDone(t *testing.T) {
	rot := &fakeKeyRing{err: vault.ErrLegacyNotMirrored}
	audit := &memoryAudit{}
	signals := 0
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		NewAdminSigningKeysHandler(rot, nil, audit).WithNotify(func(context.Context) error { signals++; return nil }).routes(r)
	})
	rec := postSigningKey(r, "emergency", `{"confirm":"expire-access-tokens"}`)
	if rec.Code != http.StatusInternalServerError || !strings.Contains(rec.Body.String(), "mirror-legacy") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if signals != 1 {
		t.Fatalf("signals = %d, want 1", signals)
	}
	if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"done"`) || !strings.Contains(audit.entries[0].Details, "legacy") {
		t.Fatalf("audit = %+v", audit.entries)
	}
}

type cancelAwareAudit struct{ cancelled bool }

func (c *cancelAwareAudit) LogAudit(ctx context.Context, _ *domain.AuditEntry) error {
	c.cancelled = ctx.Err() != nil
	return nil
}

// A client that hangs up after the change must not cancel the audit row.
func TestSigningKeysAuditSurvivesAnAbandonedRequest(t *testing.T) {
	audit := &cancelAwareAudit{}
	h := NewAdminSigningKeysHandler(&fakeKeyRing{}, nil, audit)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/x", nil).WithContext(ctx)
	h.record(req, "retire", "done", "")
	if audit.cancelled {
		t.Fatal("the audit write saw the cancelled request context")
	}
}

func fastSettle(h *AdminSigningKeysHandler) *AdminSigningKeysHandler {
	h.settleFor, h.settleEvery = 200*time.Millisecond, time.Millisecond
	return h
}

// After an emergency the pods reload within about a second: the answer waits for them and warns only if one
// still serves the dropped key when the deadline passes.
func TestSigningKeysAnEmergencyWaitsForAPodThatReloadsOnTheSecondPollAndThenDoesNotWarn(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	var polls atomic.Int32
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := fastSettle(NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}))
		h.pods = func(context.Context) []AuthPodKeys {
			if polls.Add(1) < 2 {
				return []AuthPodKeys{{Pod: "10.0.0.2", Kids: []string{"kid-old", "kid-new"}}}
			}
			return []AuthPodKeys{{Pod: "10.0.0.2", Kids: []string{"kid-new"}}}
		}
		h.routes(r)
	})
	rec := postSigningKey(r, "emergency", `{"confirm":"expire-access-tokens"}`)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "warnings") || strings.Contains(rec.Body.String(), "unexpected") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if polls.Load() != 2 {
		t.Fatalf("polls = %d, want 2", polls.Load())
	}
}

func TestSigningKeysAnEmergencyWarnsWhenAPodNeverDropsTheOldKeyBeforeTheDeadline(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	var polls atomic.Int32
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := fastSettle(NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}))
		h.pods = func(context.Context) []AuthPodKeys {
			polls.Add(1)
			return []AuthPodKeys{{Pod: "10.0.0.2", Kids: []string{"kid-old", "kid-new"}}}
		}
		h.routes(r)
	})
	rec := postSigningKey(r, "emergency", `{"confirm":"expire-access-tokens"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "kid-old") || !strings.Contains(rec.Body.String(), "warnings") {
		t.Fatalf("code=%d body=%s", rec.Code, rec.Body)
	}
	if polls.Load() < 3 {
		t.Fatalf("polls = %d: it must keep polling until the deadline", polls.Load())
	}
}

// A plain status read is one look, never a wait.
func TestSigningKeysStatusDoesNotWait(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	var polls atomic.Int32
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := fastSettle(NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}))
		h.pods = func(context.Context) []AuthPodKeys {
			polls.Add(1)
			return []AuthPodKeys{{Pod: "p", Kids: []string{"kid-old"}}}
		}
		h.routes(r)
	})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/signing-key/status", nil))
	if polls.Load() != 1 || !strings.Contains(rec.Body.String(), "warnings") {
		t.Fatalf("polls=%d body=%s", polls.Load(), rec.Body)
	}
}

func TestSigningKeysARetireWaitsForPodsToDropThePreviousKeyToo(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	var polls atomic.Int32
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		h := fastSettle(NewAdminSigningKeysHandler(rot, nil, &memoryAudit{}))
		h.pods = func(context.Context) []AuthPodKeys {
			if polls.Add(1) < 2 {
				return []AuthPodKeys{{Pod: "p", Kids: []string{"kid-new", "kid-previous"}}}
			}
			return []AuthPodKeys{{Pod: "p", Kids: []string{"kid-new"}}}
		}
		h.routes(r)
	})
	rec := postSigningKey(r, "retire", "")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "warnings") || polls.Load() != 2 {
		t.Fatalf("code=%d polls=%d body=%s", rec.Code, polls.Load(), rec.Body)
	}
}

// A client that hangs up stops the wait: the polling must not run out the full deadline for nobody.
func TestSigningKeysTheWaitStopsWhenTheRequestIsCancelled(t *testing.T) {
	rot := &fakeKeyRing{status: vault.RingStatus{Current: vault.KeyStatus{KID: "kid-new"}}}
	h := NewAdminSigningKeysHandler(rot, nil, &memoryAudit{})
	h.settleFor, h.settleEvery = time.Minute, time.Minute
	var polls atomic.Int32
	firstPoll := make(chan struct{})
	var once sync.Once
	h.pods = func(context.Context) []AuthPodKeys {
		polls.Add(1)
		once.Do(func() { close(firstPoll) })
		return []AuthPodKeys{{Pod: "p", Kids: []string{"kid-old"}}}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { <-firstPoll; cancel() }()
	started := time.Now()
	h.settledPods(ctx, rot.status)
	if time.Since(started) > 5*time.Second || polls.Load() < 1 {
		t.Fatalf("waited %v with %d polls: the wait must end at the cancel", time.Since(started), polls.Load())
	}
}

// A retire refused because the legacy leaves hold another key changed nothing: no "done" audit, no signal.
func TestSigningKeysARetireRefusedForAStaleLegacyCopyIsNotAnnouncedAsDone(t *testing.T) {
	signals := 0
	audit := &memoryAudit{}
	rot := &fakeKeyRing{err: vault.ErrLegacyStale}
	r := chi.NewRouter()
	r.Route("/api/admin/signing-key", func(r chi.Router) {
		NewAdminSigningKeysHandler(rot, nil, audit).WithNotify(func(context.Context) error { signals++; return nil }).routes(r)
	})
	if rec := postSigningKey(r, "retire", ""); rec.Code != http.StatusConflict {
		t.Fatalf("code = %d", rec.Code)
	}
	if signals != 0 {
		t.Fatalf("signals = %d, a refusal must not signal", signals)
	}
	for _, entry := range audit.entries {
		if strings.Contains(fmt.Sprint(entry), sigKeyDone) {
			t.Fatalf("a refusal was audited as done: %v", entry)
		}
	}
}
