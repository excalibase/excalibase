package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/go-chi/chi/v5"
)

const (
	handOverTestPath = "/stuck-account-deletions/u-leaver/orgs/org-1/hand-over"
	handOverTestBody = `{"toUserId":"u-colleague"}`
	innerDetail      = "pq: password authentication failed for db-7.internal"
)

type fakeStuckDeleter struct {
	*fakeAccountDeleter
	choice *accountdelete.HandOverChoice
	err    error
	calls  []string
}

func (f *fakeStuckDeleter) HandOverChoice(_ context.Context, userID, orgID string) (*accountdelete.HandOverChoice, error) {
	f.calls = append(f.calls, "choice "+userID+" "+orgID)
	return f.choice, f.err
}

func (f *fakeStuckDeleter) HandOverStuck(_ context.Context, staffID, userID, orgID, toUserID string) (*accountdelete.Transfer, error) {
	f.calls = append(f.calls, strings.Join([]string{"move", staffID, userID, orgID, toUserID}, " "))
	if f.err != nil {
		return nil, f.err
	}
	return &accountdelete.Transfer{OrgID: orgID, OrgName: "Team"}, nil
}

type handOverHarness struct {
	svc    *fakeStuckDeleter
	mails  *recordingTransfers
	audit  *recordingAudit
	router chi.Router
}

// newHandOverHarness mounts the hand over's routes; a nil user is a request nothing signed in.
func newHandOverHarness(user *domain.User) *handOverHarness {
	h := &handOverHarness{svc: &fakeStuckDeleter{fakeAccountDeleter: &fakeAccountDeleter{}}, mails: &recordingTransfers{}, audit: &recordingAudit{}}
	handler := NewAccountDeleteHandler(h.svc)
	handler.SetOwnership(&fakeOwnership{}, h.mails)
	handler.SetAuditLog(h.audit)
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user != nil {
				r = r.WithContext(auth.SetUser(r.Context(), user))
			}
			next.ServeHTTP(w, r)
		})
	})
	handler.StuckHandOverRoutes(router)
	h.router = router
	return h
}

func (h *handOverHarness) do(method, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(method, handOverTestPath, strings.NewReader(body)))
	return rec
}

func staffUser() *domain.User { return &domain.User{ID: "u-staff", Active: true} }

// handOverAnswer is the answer's text fields; a refusal also carries its status as a number.
func handOverAnswer(t *testing.T, rec *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	fields := map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &fields); err != nil {
		t.Fatalf("answer %q: %v", rec.Body.String(), err)
	}
	out := map[string]string{}
	for name, value := range fields {
		out[name], _ = value.(string)
	}
	return out
}

func TestStuckHandOver_EveryRefusalSaysWhyAndNothingInner(t *testing.T) {
	inner := errors.New(innerDetail)
	due := time.Date(2026, 12, 18, 23, 30, 0, 0, time.FixedZone("plus two", 2*3600))
	cases := []struct {
		name   string
		err    error
		status int
		says   string
	}{
		{"still scheduled", &accountdelete.StillScheduledError{Projects: []string{"billing", "shop"}, DueAt: due}, http.StatusConflict,
			"Nothing was handed over: still scheduled for deletion in the organization: “billing”, “shop”. The hand over does not undo that. " +
				"Hand over after the deletion, due by 18 December 2026, 21:30 UTC, or once another Owner of the organization has cancelled it."},
		{"full plan", &accountdelete.ProjectNotBackError{Project: "billing", Err: &accountdelete.PlanFullError{Reason: "Your plan allows 1 project"}}, http.StatusConflict,
			"Nothing was handed over: the project “billing” the deletion stopped cannot come back. Your plan allows 1 project. " +
				"Staff can change the organization's plan; an Owner or Admin in it can delete a project. Then hand over again."},
		{"to oneself", accountdelete.ErrHandOverToSelf, http.StatusConflict, "you cannot hand an organization to yourself; another member of staff has to do it"},
		{"ownership held", &accountdelete.OwnershipHeldError{Until: due}, http.StatusConflict,
			"The leaving account's password, email or two-step sign-in changed recently. The organization can be handed over from 18 December 2026, 21:30 UTC."},
		{"busy", accountdelete.ErrBusy, http.StatusConflict, "the deletion is being worked on right now; try again in a minute"},
		{"project not back", &accountdelete.ProjectNotBackError{Project: "billing", Err: errors.Join(accountdelete.ErrProjectsNotBack, inner)}, http.StatusConflict,
			"Nothing was handed over: the project “billing” could not be brought back yet. Try again in a few minutes."},
		{"not stuck", accountdelete.ErrNotStuck, http.StatusConflict, "this account's deletion is not stuck: its holder may still keep the account, or it has finished"},
		{"suspended", accountdelete.ErrOwnerSuspended, http.StatusConflict, "the leaving account is suspended; its organization cannot change hands while it is"},
		{"not eligible", accountdelete.ErrTargetNotEligible, http.StatusConflict, "ownership can only go to another active member of the organization"},
		{"no such org", accountdelete.ErrOrgNotFound, http.StatusNotFound, "organization not found"},
		{"not the leaver's org", accountdelete.ErrNotAccountableOwner, http.StatusNotFound, "organization not found"},
		{"anything else", inner, http.StatusInternalServerError, "the hand over failed"},
	}
	for _, c := range cases {
		for method, body := range map[string]string{http.MethodGet: "", http.MethodPost: handOverTestBody} {
			h := newHandOverHarness(staffUser())
			h.svc.err = c.err
			rec := h.do(method, body)
			if got := handOverAnswer(t, rec)["error"]; rec.Code != c.status || got != c.says {
				t.Errorf("%s %s: %d %q, want %d %q", method, c.name, rec.Code, got, c.status, c.says)
			}
			if strings.Contains(rec.Body.String(), "db-7") {
				t.Errorf("%s %s shows what is inside: %s", method, c.name, rec.Body.String())
			}
			if len(h.audit.entries) != 0 || len(h.mails.sent) != 0 {
				t.Errorf("%s %s was audited or mailed as done", method, c.name)
			}
		}
	}
}

func TestStuckHandOver_ShowsWhoCanTakeTheOrg(t *testing.T) {
	h := newHandOverHarness(staffUser())
	h.svc.choice = &accountdelete.HandOverChoice{OrgName: "Team", Plan: "free",
		People: []accountdelete.HandOverTaker{{UserID: "u-colleague", Email: "c@example.test", Role: "admin"}}}
	rec := h.do(http.MethodGet, "")
	want := `{"orgName":"Team","plan":"free","people":[{"userId":"u-colleague","email":"c@example.test","role":"admin"}]}`
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != want {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	if len(h.svc.calls) != 1 || h.svc.calls[0] != "choice u-leaver org-1" {
		t.Fatalf("asked %v", h.svc.calls)
	}
}

func TestStuckHandOver_MovesAuditsAndMails(t *testing.T) {
	h := newHandOverHarness(staffUser())
	rec := h.do(http.MethodPost, handOverTestBody)
	got := handOverAnswer(t, rec)
	if rec.Code != http.StatusOK || got["status"] != "transferred" || got["orgId"] != "org-1" || got["ownerId"] != "u-colleague" {
		t.Fatalf("%d %v", rec.Code, got)
	}
	if len(h.svc.calls) != 1 || h.svc.calls[0] != "move u-staff u-leaver org-1 u-colleague" {
		t.Fatalf("asked %v", h.svc.calls)
	}
	if len(h.audit.entries) != 1 || h.audit.entries[0].UserID != "u-staff" || h.audit.entries[0].ResourceID != "org-1" ||
		h.audit.entries[0].Details != `{"by":"staff","from":"u-leaver","to":"u-colleague"}` {
		t.Fatalf("audit %+v", h.audit.entries)
	}
	if len(h.mails.sent) != 1 || h.mails.sent[0].OrgID != "org-1" {
		t.Fatalf("mails %+v", h.mails.sent)
	}
}

func TestStuckHandOver_RefusesNoUserAndBadBodies(t *testing.T) {
	h := newHandOverHarness(nil)
	if rec := h.do(http.MethodPost, handOverTestBody); rec.Code != http.StatusUnauthorized || len(h.svc.calls) != 0 {
		t.Fatalf("no user: %d %v", rec.Code, h.svc.calls)
	}
	for name, body := range map[string]string{
		"empty":           "",
		"not JSON":        "u-colleague",
		"cut off":         `{"toUserId":"u-col`,
		"wrong type":      `{"toUserId":7}`,
		"an unknown word": `{"toUserId":"u-colleague","force":true}`,
		"huge":            `{"toUserId":"` + strings.Repeat("a", 9*1024) + `"}`,
		"nobody named":    `{}`,
		"an empty name":   `{"toUserId":""}`,
	} {
		h := newHandOverHarness(staffUser())
		if rec := h.do(http.MethodPost, body); rec.Code != http.StatusBadRequest || len(h.svc.calls) != 0 {
			t.Errorf("%s: %d %v", name, rec.Code, h.svc.calls)
		}
	}
}

func TestStuckHandOver_WithoutAServiceThatHandsOverThereIsNoRoute(t *testing.T) {
	router := chi.NewRouter()
	NewAccountDeleteHandler(&fakeAccountDeleter{}).StuckHandOverRoutes(router)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, handOverTestPath, nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%d", rec.Code)
	}
}
