package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

type fakeReviews struct {
	listed    string
	untriaged bool
	limit     int
	dismissed []dismissCall
	err       error
	rows      []behaviour.Review
}

type dismissCall struct {
	ids           []int64
	actor, reason string
	muteDays      int
}

// ListReviews answers like the store: at most limit rows, and the count of every match.
func (f *fakeReviews) ListReviews(_ context.Context, status string, untriaged bool, limit int) ([]behaviour.Review, int, error) {
	f.listed, f.untriaged, f.limit = status, untriaged, limit
	rows := f.rows
	if limit > 0 && len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, len(f.rows), f.err
}

func (f *fakeReviews) DismissReviews(_ context.Context, ids []int64, actor, reason string, _ time.Time, muteDays int) error {
	f.dismissed = append(f.dismissed, dismissCall{ids, actor, reason, muteDays})
	return f.err
}

type fakeAudit struct{ entries []*domain.AuditEntry }

func (f *fakeAudit) LogAudit(_ context.Context, e *domain.AuditEntry) error {
	f.entries = append(f.entries, e)
	return nil
}

const (
	reviewsPath = "/api/admin/behaviour/reviews"
	dismissPath = reviewsPath + "/dismiss"
	adminRole   = "platform_admin"
)

func behaviourRouter(role, scopes string, reviews *fakeReviews, audit *fakeAudit) http.Handler {
	return behaviourRouterFor(&domain.AccessToken{Scopes: scopes}, role, reviews, audit)
}

func behaviourRouterFor(token *domain.AccessToken, role string, reviews *fakeReviews, audit *fakeAudit) http.Handler {
	h := NewAdminBehaviourHandler(reviews, audit, 14)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: role, Active: true})
			ctx = auth.SetToken(ctx, token)
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/admin/behaviour", func(r chi.Router) { h.Routes(r) })
	return r
}

func behaviourDo(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func TestAdminBehaviour_OnlyAPlatformAdminSessionGetsIn(t *testing.T) {
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		router := behaviourRouter(role, auth.ScopeSession, &fakeReviews{}, &fakeAudit{})
		if w := behaviourDo(router, http.MethodGet, reviewsPath, ""); w.Code != http.StatusForbidden {
			t.Errorf("list as %s = %d, want 403", role, w.Code)
		}
		if w := behaviourDo(router, http.MethodPost, dismissPath, `{"ids":[1],"reason":"checked, fine"}`); w.Code != http.StatusForbidden {
			t.Errorf("dismiss as %s = %d, want 403", role, w.Code)
		}
	}
}

// The list names owners by address, so only a signed-in session reads it until a real read-only capability exists.
func TestAdminBehaviour_NoTokenMayListOrDismiss(t *testing.T) {
	reviews, audit := &fakeReviews{}, &fakeAudit{}
	tokens := map[string]*domain.AccessToken{
		"read only":   {Scopes: auth.ScopeRead},
		"read, write": {Scopes: "read,write"},
		"legacy":      {},
		"bound":       {Scopes: auth.ScopeRead, ProjectID: "p1"},
	}
	for name, token := range tokens {
		router := behaviourRouterFor(token, adminRole, reviews, audit)
		if w := behaviourDo(router, http.MethodGet, reviewsPath, ""); w.Code != http.StatusForbidden {
			t.Errorf("%s: list = %d, want 403", name, w.Code)
		}
		if w := behaviourDo(router, http.MethodPost, dismissPath, `{"ids":[7],"reason":"checked, fine"}`); w.Code != http.StatusForbidden {
			t.Errorf("%s: dismiss = %d, want 403", name, w.Code)
		}
	}
	if len(reviews.dismissed) != 0 || len(audit.entries) != 0 || reviews.listed != "" {
		t.Fatal("nothing was read or dismissed")
	}
}

func TestAdminBehaviour_UntriagedFilterAndTheTriageNoteSlot(t *testing.T) {
	note := "looks like a CDN"
	reviews := &fakeReviews{rows: []behaviour.Review{{ID: 1, Status: "open", TriageNote: &note}, {ID: 2, Status: "open"}}}
	router := behaviourRouter(adminRole, auth.ScopeSession, reviews, &fakeAudit{})
	w := behaviourDo(router, http.MethodGet, reviewsPath+"?untriaged=true", "")
	if w.Code != http.StatusOK || !reviews.untriaged {
		t.Fatalf("%d untriaged=%v", w.Code, reviews.untriaged)
	}
	if !strings.Contains(w.Body.String(), `"triageNote":"looks like a CDN"`) || !strings.Contains(w.Body.String(), `"triageNote":null`) {
		t.Errorf("the row carries a nullable triage note: %s", w.Body.String())
	}
	behaviourDo(router, http.MethodGet, reviewsPath, "")
	if reviews.untriaged {
		t.Error("untriaged is off unless asked for")
	}
	if w := behaviourDo(router, http.MethodGet, reviewsPath+"?untriaged=maybe", ""); w.Code != http.StatusBadRequest {
		t.Errorf("a bad flag = %d, want 400", w.Code)
	}
}

func TestAdminBehaviour_ListsOpenReviewsByDefaultAndPassesTheStatus(t *testing.T) {
	reviews := &fakeReviews{rows: []behaviour.Review{{
		ID: 7, Subject: behaviour.Subject{OwnerID: "u1", AppName: "relay", ProjectName: "Lab", Tier: "free"},
		Signal: "relay_symmetry", Status: "open", Peak: 80, OwnerEmail: "owner@example.test",
		FirstSeen: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Evidence: map[string]float64{"ratio": 1},
	}}}
	router := behaviourRouter(adminRole, auth.ScopeSession, reviews, &fakeAudit{})
	w := behaviourDo(router, http.MethodGet, reviewsPath, "")
	if w.Code != http.StatusOK || reviews.listed != "open" {
		t.Fatalf("code %d, status read %q", w.Code, reviews.listed)
	}
	for _, want := range []string{`"id":7`, `"appName":"relay"`, `"ownerEmail":"owner@example.test"`, `"signal":"relay_symmetry"`, `"level":"review"`, `"total":1`, `"firstSeen":"2026-12-01T10:00:00Z"`} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("body lacks %s: %s", want, w.Body.String())
		}
	}
	if w := behaviourDo(router, http.MethodGet, reviewsPath+"?status=dismissed", ""); w.Code != http.StatusOK || reviews.listed != "dismissed" {
		t.Errorf("status passthrough: %d %q", w.Code, reviews.listed)
	}
	if w := behaviourDo(router, http.MethodGet, reviewsPath+"?status=bogus", ""); w.Code != http.StatusBadRequest {
		t.Errorf("unknown status = %d, want 400", w.Code)
	}
}

func TestAdminBehaviour_AnEmptyListIsAnArrayNotNull(t *testing.T) {
	router := behaviourRouter(adminRole, auth.ScopeSession, &fakeReviews{}, &fakeAudit{})
	if body := behaviourDo(router, http.MethodGet, reviewsPath, "").Body.String(); !strings.Contains(body, `"items":[]`) {
		t.Errorf("body = %s", body)
	}
}

func TestAdminBehaviour_DismissNeedsAReasonAndIdsAndWritesAnAuditRowEach(t *testing.T) {
	reviews, audit := &fakeReviews{}, &fakeAudit{}
	router := behaviourRouter(adminRole, auth.ScopeSession, reviews, audit)
	for name, body := range map[string]string{
		"blank reason": `{"ids":[7],"reason":"  "}`,
		"long reason":  `{"ids":[7],"reason":"` + strings.Repeat("a", 501) + `"}`,
		"no ids":       `{"ids":[],"reason":"fine"}`,
		"bad id":       `{"ids":[0],"reason":"fine"}`,
		"too many ids": `{"ids":[` + strings.TrimSuffix(strings.Repeat("1,", maxDismissIDs+1), ",") + `],"reason":"fine"}`,
	} {
		if w := behaviourDo(router, http.MethodPost, dismissPath, body); w.Code != http.StatusBadRequest {
			t.Fatalf("%s = %d, want 400", name, w.Code)
		}
	}
	if len(reviews.dismissed) != 0 || len(audit.entries) != 0 {
		t.Fatal("a refused request must change nothing")
	}
	w := behaviourDo(router, http.MethodPost, dismissPath, `{"ids":[7,8,7],"reason":"customer runs a CDN, checked"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", w.Code, w.Body.String())
	}
	got := reviews.dismissed
	if len(got) != 1 || !reflect.DeepEqual(got[0], dismissCall{[]int64{7, 8}, "boss", "customer runs a CDN, checked", 14}) {
		t.Fatalf("dismissed = %+v; want one call with the ids once each", got)
	}
	if len(audit.entries) != 2 || audit.entries[0].Action != "behaviour.review.dismiss" || audit.entries[0].ResourceID != "7" ||
		audit.entries[1].ResourceID != "8" || audit.entries[0].UserID != "boss" {
		t.Fatalf("audit = %+v; want one row per review", audit.entries)
	}
}

func TestAdminBehaviour_DismissOfAClosedReviewIs404AndWritesNoAudit(t *testing.T) {
	reviews, audit := &fakeReviews{err: behaviour.ErrReviewNotOpen}, &fakeAudit{}
	router := behaviourRouter(adminRole, auth.ScopeSession, reviews, audit)
	if w := behaviourDo(router, http.MethodPost, dismissPath, `{"ids":[7,8],"reason":"fine"}`); w.Code != http.StatusNotFound {
		t.Fatalf("code = %d", w.Code)
	}
	if len(audit.entries) != 0 {
		t.Fatal("nothing was dismissed, so nothing is audited")
	}
}

func TestAdminBehaviour_AStoreFailureIsABare500(t *testing.T) {
	router := behaviourRouter(adminRole, auth.ScopeSession, &fakeReviews{err: errors.New("pq: secret detail")}, &fakeAudit{})
	w := behaviourDo(router, http.MethodGet, reviewsPath, "")
	if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "secret detail") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
}

type fakeRunStates struct {
	state behaviour.RunState
	err   error
}

func (f fakeRunStates) LatestRunState(context.Context) (behaviour.RunState, error) {
	return f.state, f.err
}

func detectionOf(t *testing.T, router http.Handler) map[string]any {
	t.Helper()
	w := behaviourDo(router, http.MethodGet, reviewsPath, "")
	var body struct {
		Detection map[string]any `json:"detection"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Detection == nil {
		t.Fatalf("no detection in %s (%v)", w.Body.String(), err)
	}
	return body.Detection
}

func behaviourRouterWithDetection(on bool, runs RunStates) http.Handler {
	h := NewAdminBehaviourHandler(&fakeReviews{}, &fakeAudit{}, 14).WithDetection(runs, on, 15*time.Minute, func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC) })
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: adminRole, Active: true})
			next.ServeHTTP(w, req.WithContext(auth.SetToken(ctx, &domain.AccessToken{Scopes: auth.ScopeSession})))
		})
	})
	r.Route("/api/admin/behaviour", func(r chi.Router) { h.Routes(r) })
	return r
}

func TestAdminBehaviour_DetectionOffIsSaidAsOff(t *testing.T) {
	if got := detectionOf(t, behaviourRouterWithDetection(false, fakeRunStates{})); got["state"] != "off" {
		t.Fatalf("detection = %v", got)
	}
}

func TestAdminBehaviour_DetectionNeverReadsAsOkWhenItCannotBeRead(t *testing.T) {
	if got := detectionOf(t, behaviourRouterWithDetection(true, fakeRunStates{err: errors.New("db")})); got["state"] != "unknown" {
		t.Fatalf("a ledger that cannot be read is unknown, never ok: %v", got)
	}
	if got := detectionOf(t, behaviourRouterWithDetection(true, nil)); got["state"] != "unknown" {
		t.Fatalf("no ledger wired is unknown: %v", got)
	}
}

func TestAdminBehaviour_DetectionShowsBlindAndUnmeasured(t *testing.T) {
	at := time.Date(2026, 12, 2, 9, 58, 0, 0, time.UTC)
	since := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	failed := detectionOf(t, behaviourRouterWithDetection(true, fakeRunStates{state: behaviour.RunState{
		Latest: &behaviour.Run{StartedAt: at, Outcome: behaviour.RunFailed, Stage: behaviour.StageHistory, Error: "pq: password=hunter2"}, FailingSince: &since}}))
	if failed["state"] != "blind" || failed["stage"] != "history" || failed["since"] != "2026-12-02T08:00:00Z" {
		t.Fatalf("failed = %v", failed)
	}
	if _, leaked := failed["error"]; leaked {
		t.Fatal("the driver's error text stays in the ledger and the log")
	}
	partial := detectionOf(t, behaviourRouterWithDetection(true, fakeRunStates{state: behaviour.RunState{
		Latest: &behaviour.Run{StartedAt: at, Outcome: behaviour.RunOK, UnmeasuredCount: 2,
			Unmeasured: []behaviour.Unmeasured{{ProjectID: "p", AppID: "a", AppName: "web", OwnerID: "u"}}}}}))
	if partial["state"] != "partial" || partial["unmeasured"] != float64(2) {
		t.Fatalf("partial = %v", partial)
	}
	apps, _ := partial["unmeasuredApps"].([]any)
	if len(apps) != 1 {
		t.Fatalf("the banner names the unmeasured apps: %v", partial)
	}
}

func TestAdminBehaviour_TheListIsCappedButTheTotalIsWhole(t *testing.T) {
	rows := make([]behaviour.Review, maxReviewsListed+3)
	for i := range rows {
		rows[i] = behaviour.Review{ID: int64(i + 1), Status: "open"}
	}
	reviews := &fakeReviews{rows: rows}
	router := behaviourRouter(adminRole, auth.ScopeSession, reviews, &fakeAudit{})
	var body struct {
		Items []map[string]any `json:"items"`
		Total int              `json:"total"`
	}
	if err := json.Unmarshal(behaviourDo(router, http.MethodGet, reviewsPath, "").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Items) != maxReviewsListed || body.Total != maxReviewsListed+3 {
		t.Fatalf("listed %d of %d", len(body.Items), body.Total)
	}
	if reviews.limit != maxReviewsListed {
		t.Fatalf("the store was asked for %d rows; the limit belongs in the SQL", reviews.limit)
	}
}

func TestAdminBehaviour_TheListSaysHowLongADismissalMutes(t *testing.T) {
	router := behaviourRouter(adminRole, auth.ScopeSession, &fakeReviews{}, &fakeAudit{})
	var body struct {
		MuteDays int `json:"muteDays"`
	}
	if err := json.Unmarshal(behaviourDo(router, http.MethodGet, reviewsPath, "").Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.MuteDays != 14 {
		t.Fatalf("muteDays = %d; the dialog must read it, not hardcode two weeks", body.MuteDays)
	}
}
