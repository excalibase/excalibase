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
	deleteTestUser   = "user-1"
	deleteTestEmail  = "dev@example.test"
	deletePath       = "/api/auth/account/delete"
	deleteBody       = `{"password":"pw-1","code":"123456","confirm":"Dev@Example.test"}`
	transferTestPath = "/api/orgs/org-1/transfer-ownership"
)

var deleteTestDue = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

type fakeAccountDeleter struct {
	holdings   *accountdelete.Holdings
	err        error
	requests   []string
	confirms   []string
	started    []string
	cancelled  []string
	cancelErr  error
	confirmErr error
	// requestedNow and startedNow are the delete-now choice each request and mailed start carried.
	requestedNow []bool
	startedNow   []bool
	// The delete-now route during the grace: pendingErr answers the token lookup, nowErr the deletion itself.
	pendingErr error
	nowErr     error
	nowMailed  []string
	nowByToken []string
	nowByLink  []string
}

func (f *fakeAccountDeleter) Preview(context.Context, string) (*accountdelete.Holdings, error) {
	return f.holdings, f.err
}

func (f *fakeAccountDeleter) Request(_ context.Context, userID string, deleteNow bool) (*accountdelete.Outcome, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.requests = append(f.requests, userID)
	f.requestedNow = append(f.requestedNow, deleteNow)
	return &accountdelete.Outcome{DueAt: deleteTestDue, DeleteNow: deleteNow}, nil
}

func (f *fakeAccountDeleter) StartConfirm(_ context.Context, user *domain.User, deleteNow bool) error {
	f.started = append(f.started, user.ID)
	f.startedNow = append(f.startedNow, deleteNow)
	return f.err
}

func (f *fakeAccountDeleter) Confirm(_ context.Context, userID, token string) (*accountdelete.Outcome, error) {
	if f.confirmErr != nil {
		return nil, f.confirmErr
	}
	f.confirms = append(f.confirms, userID+":"+token)
	return &accountdelete.Outcome{DueAt: deleteTestDue}, nil
}

func (f *fakeAccountDeleter) Cancel(_ context.Context, token string) (*accountdelete.Cancelled, error) {
	if f.cancelErr != nil {
		return nil, f.cancelErr
	}
	f.cancelled = append(f.cancelled, token)
	return &accountdelete.Cancelled{UserID: deleteTestUser}, nil
}

type fakeOwnership struct {
	err   error
	calls []string
}

func (f *fakeOwnership) TransferOwnership(_ context.Context, orgID, from, to string) (*accountdelete.Transfer, error) {
	if f.err != nil {
		return nil, f.err
	}
	f.calls = append(f.calls, orgID+":"+from+"->"+to)
	return &accountdelete.Transfer{OrgID: orgID, OrgName: "Team", FromEmail: deleteTestEmail, ToEmail: "bob@example.test"}, nil
}

type recordingTransfers struct{ sent []*accountdelete.Transfer }

func (r *recordingTransfers) OwnershipTransferred(t *accountdelete.Transfer) {
	r.sent = append(r.sent, t)
}

type accountDeleteHarness struct {
	svc       *fakeAccountDeleter
	fresh     *fakeFreshAuth
	ownership *fakeOwnership
	mails     *recordingTransfers
	audit     *recordingAudit
	router    chi.Router
	handler   *AccountDeleteHandler
}

func newAccountDeleteHarness() *accountDeleteHarness {
	h := &accountDeleteHarness{svc: &fakeAccountDeleter{holdings: &accountdelete.Holdings{}}, fresh: &fakeFreshAuth{},
		ownership: &fakeOwnership{}, mails: &recordingTransfers{}, audit: &recordingAudit{}}
	handler := NewAccountDeleteHandler(h.svc)
	handler.SetFreshAuth(h.fresh)
	handler.SetOwnership(h.ownership, h.mails)
	handler.SetAuditLog(h.audit)
	h.handler = handler
	h.rebuild()
	return h
}

// rebuild mounts the handler's routes again, after a setting changed.
func (h *accountDeleteHarness) rebuild() {
	handler := h.handler
	user := &domain.User{ID: deleteTestUser, Email: deleteTestEmail, Active: true}
	signedIn := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.SetUser(r.Context(), user)))
		})
	}
	router := chi.NewRouter()
	router.Route("/api/auth/account", func(r chi.Router) {
		handler.CancelRoute(r)
		r.With(signedIn).Group(handler.SelfRoutes)
	})
	router.With(signedIn).Post("/api/orgs/{orgId}/transfer-ownership", handler.TransferOwnership)
	h.router = router
}

func (h *accountDeleteHarness) do(method, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func TestAccountDelete_PreviewListsWhatGoesAndWhatBlocks(t *testing.T) {
	h := newAccountDeleteHarness()
	h.svc.holdings = &accountdelete.Holdings{
		Orgs:        []accountdelete.Org{{ID: "org-solo", Name: "Mine"}, {ID: "org-team", Name: "Team", OtherMembers: 2}},
		Projects:    []accountdelete.Project{{ID: "proj-1", OrgID: "org-solo"}},
		Unscheduled: []accountdelete.Project{{ID: "prj-empty", OrgID: "org-solo"}},
		Keys:        []accountdelete.Key{{Kind: accountdelete.KeyS3, ID: "s3-1", OrgID: "org-team", AccessKeyID: "EXS3SECRETNAME"}},
	}
	rec := h.do(http.MethodGet, "/api/auth/account/deletion-preview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var view struct {
		SoloOrgs   []accountdelete.Org     `json:"soloOrgs"`
		SharedOrgs []accountdelete.Org     `json:"sharedOrgs"`
		Projects   []accountdelete.Project `json:"projects"`
		TeamKeys   []accountdelete.Key     `json:"teamKeys"`
		CanDelete  bool                    `json:"canDelete"`
		GraceDays  int                     `json:"graceDays"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.SoloOrgs) != 1 || len(view.SharedOrgs) != 1 || len(view.Projects) != 1 || len(view.TeamKeys) != 1 || view.CanDelete || view.GraceDays != 7 {
		t.Fatalf("view %+v", view)
	}
	if strings.Contains(rec.Body.String(), "EXS3SECRETNAME") {
		t.Fatal("the preview named an S3 key's vault id")
	}
	if !strings.Contains(rec.Body.String(), `"unscheduledProjects":[{"id":"prj-empty"`) {
		t.Fatalf("the preview does not name the project that blocks the deletion: %s", rec.Body)
	}
}

func TestAccountDelete_RequestNeedsTheTypedAddressBeforeTheProof(t *testing.T) {
	h := newAccountDeleteHarness()
	rec := h.do(http.MethodPost, deletePath, `{"password":"pw-1","confirm":"other@example.test"}`)
	if rec.Code != http.StatusBadRequest || len(h.fresh.users) != 0 || len(h.svc.requests) != 0 {
		t.Fatalf("status %d, reauth %v, requests %v", rec.Code, h.fresh.users, h.svc.requests)
	}
}

func TestAccountDelete_RequestNeedsAFreshProof(t *testing.T) {
	h := newAccountDeleteHarness()
	h.fresh.err = errors.New("wrong password")
	rec := h.do(http.MethodPost, deletePath, deleteBody)
	if rec.Code != http.StatusForbidden || len(h.svc.requests) != 0 {
		t.Fatalf("status %d, requests %v", rec.Code, h.svc.requests)
	}
	if h.fresh.proofs[0].Password != "pw-1" || h.fresh.proofs[0].Code != "123456" {
		t.Fatalf("proof %+v", h.fresh.proofs[0])
	}
}

func TestAccountDelete_RequestRecordsTheDeletion(t *testing.T) {
	h := newAccountDeleteHarness()
	rec := h.do(http.MethodPost, deletePath, deleteBody)
	if rec.Code != http.StatusAccepted || len(h.svc.requests) != 1 || h.svc.requests[0] != deleteTestUser {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"status":"pending"`) || !strings.Contains(rec.Body.String(), "2026-12-18") {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestAccountDelete_PasswordlessIsConfirmedByMail(t *testing.T) {
	h := newAccountDeleteHarness()
	h.fresh.byEmail = true
	rec := h.do(http.MethodPost, deletePath, `{"confirm":"dev@example.test"}`)
	if rec.Code != http.StatusAccepted || len(h.svc.started) != 1 || len(h.svc.requests) != 0 {
		t.Fatalf("status %d started %v requests %v", rec.Code, h.svc.started, h.svc.requests)
	}
	if !strings.Contains(rec.Body.String(), "confirm_by_email") {
		t.Fatalf("body %s", rec.Body)
	}
	rec = h.do(http.MethodPost, deletePath+"/confirm", `{"token":"tok-1"}`)
	if rec.Code != http.StatusAccepted || len(h.svc.confirms) != 1 || h.svc.confirms[0] != deleteTestUser+":tok-1" {
		t.Fatalf("confirm status %d %v", rec.Code, h.svc.confirms)
	}
	h.svc.confirmErr = accountdelete.ErrTokenInvalid
	if rec := h.do(http.MethodPost, deletePath+"/confirm", `{"token":"bad"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad confirm token: %d", rec.Code)
	}
}

func TestAccountDelete_RefusalsAnswerWithTheirReason(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		body string
	}{
		{"shared org", &accountdelete.SharedOrgsError{Orgs: []accountdelete.Org{{ID: "org-team", Name: "Team", OtherMembers: 1}}}, http.StatusConflict, "org-team"},
		{"protected project", &accountdelete.ProtectedProjectsError{Projects: []accountdelete.Project{{ID: "proj-9"}}}, http.StatusConflict, "proj-9"},
		{"project it cannot schedule", &accountdelete.UnscheduledProjectsError{Projects: []accountdelete.Project{{ID: "prj-empty"}}}, http.StatusConflict, "prj-empty"},
		{"suspended", accountdelete.ErrSuspended, http.StatusForbidden, "contact support"},
		{"last admin", accountdelete.ErrLastAdmin, http.StatusConflict, "last platform admin"},
		{"already pending", accountdelete.ErrAlreadyPending, http.StatusConflict, "already scheduled"},
		{"a cancel still restoring", accountdelete.ErrRestoring, http.StatusConflict, "still restoring"},
		{"no mail", accountdelete.ErrMailUnavailable, http.StatusServiceUnavailable, "outgoing mail"},
		{"store down", errors.New("pq: connection refused"), http.StatusInternalServerError, "account deletion failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newAccountDeleteHarness()
			h.svc.err = c.err
			rec := h.do(http.MethodPost, deletePath, deleteBody)
			if rec.Code != c.code || !strings.Contains(rec.Body.String(), c.body) {
				t.Fatalf("status %d body %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "pq:") {
				t.Fatal("an internal error reached the caller")
			}
		})
	}
}

func TestAccountDelete_CancelIsPublicAndUniformOnRefusal(t *testing.T) {
	h := newAccountDeleteHarness()
	rec := h.do(http.MethodPost, deletePath+"/cancel", `{"token":"tok-c"}`)
	if rec.Code != http.StatusOK || len(h.svc.cancelled) != 1 || h.svc.cancelled[0] != "tok-c" {
		t.Fatalf("status %d %v", rec.Code, h.svc.cancelled)
	}
	for _, err := range []error{accountdelete.ErrTokenInvalid, accountdelete.ErrSuspended} {
		h.svc.cancelErr = err
		rec := h.do(http.MethodPost, deletePath+"/cancel", `{"token":"tok-c"}`)
		if rec.Code != http.StatusBadRequest && !(errors.Is(err, accountdelete.ErrSuspended) && rec.Code == http.StatusForbidden) {
			t.Fatalf("%v: status %d", err, rec.Code)
		}
	}
	h.svc.cancelErr = accountdelete.ErrBusy
	if rec := h.do(http.MethodPost, deletePath+"/cancel", `{"token":"tok-c"}`); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "again in a minute") {
		t.Fatalf("busy cancel: status %d body %s", rec.Code, rec.Body)
	}
	if rec := h.do(http.MethodPost, deletePath+"/cancel", `{"token":"x","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
}

func TestTransferOwnership(t *testing.T) {
	h := newAccountDeleteHarness()
	body := `{"userId":"user-2","password":"pw-1"}`
	h.fresh.err = errors.New("wrong password")
	if rec := h.do(http.MethodPost, transferTestPath, body); rec.Code != http.StatusForbidden || len(h.ownership.calls) != 0 {
		t.Fatalf("without a fresh proof: %d %v", rec.Code, h.ownership.calls)
	}
	h.fresh.err = nil
	h.fresh.byEmail = true
	if rec := h.do(http.MethodPost, transferTestPath, body); rec.Code != http.StatusForbidden || len(h.ownership.calls) != 0 {
		t.Fatalf("an account with no password: %d", rec.Code)
	}
	h.fresh.byEmail = false
	for err, code := range map[error]int{accountdelete.ErrNotAccountableOwner: http.StatusForbidden, accountdelete.ErrTargetNotEligible: http.StatusConflict,
		accountdelete.ErrOrgNotFound: http.StatusNotFound} {
		h.ownership.err = err
		if rec := h.do(http.MethodPost, transferTestPath, body); rec.Code != code {
			t.Fatalf("%v: %d", err, rec.Code)
		}
	}
	h.ownership.err = nil
	rec := h.do(http.MethodPost, transferTestPath, body)
	if rec.Code != http.StatusOK || len(h.ownership.calls) != 1 || h.ownership.calls[0] != "org-1:user-1->user-2" {
		t.Fatalf("status %d calls %v", rec.Code, h.ownership.calls)
	}
	if len(h.mails.sent) != 1 || len(h.audit.entries) != 1 || h.audit.entries[0].Action != "org.ownership_transferred" ||
		h.audit.entries[0].ResourceID != "org-1" {
		t.Fatalf("mails %v audit %+v", h.mails.sent, h.audit.entries)
	}
	if rec := h.do(http.MethodPost, transferTestPath, `{"password":"pw-1"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("no target: %d", rec.Code)
	}
}
