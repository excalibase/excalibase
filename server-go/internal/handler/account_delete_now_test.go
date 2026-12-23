package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/accountdelete"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/emailhash"
)

const (
	deleteNowPath   = deletePath + "/now"
	deleteNowBody   = `{"password":"pw-1","code":"123456","confirm":"dev@example.test","deleteNow":true,"confirmNow":"Delete Now"}`
	nowTokenBody    = `{"token":"tok-c","confirmNow":"delete now","password":"pw-1"}`
	nowLinkBody     = `{"confirmToken":"tok-link"}`
	deleteNowTyped  = "type the words delete now to confirm"
	deleteNowUserID = "user-1"
)

func (f *fakeAccountDeleter) PendingAccount(_ context.Context, token string) (string, error) {
	if f.pendingErr != nil {
		return "", f.pendingErr
	}
	f.nowByToken = append(f.nowByToken, "lookup:"+token)
	return deleteNowUserID, nil
}

func (f *fakeAccountDeleter) StartDeleteNowConfirm(_ context.Context, token string) error {
	f.nowMailed = append(f.nowMailed, token)
	return f.nowErr
}

func (f *fakeAccountDeleter) DeleteNowWithPassword(_ context.Context, token string) (*accountdelete.Outcome, error) {
	if f.nowErr != nil {
		return nil, f.nowErr
	}
	f.nowByToken = append(f.nowByToken, token)
	return &accountdelete.Outcome{DueAt: deleteTestDue, DeleteNow: true}, nil
}

func (f *fakeAccountDeleter) DeleteNowWithLink(_ context.Context, token string) (*accountdelete.Outcome, error) {
	if f.nowErr != nil {
		return nil, f.nowErr
	}
	f.nowByLink = append(f.nowByLink, token)
	return &accountdelete.Outcome{DueAt: deleteTestDue, DeleteNow: true}, nil
}

type fakeDeletionUsers struct {
	user *domain.User
	err  error
}

func (f fakeDeletionUsers) FindUserByID(context.Context, string) (*domain.User, error) {
	return f.user, f.err
}

func newDeleteNowHarness() *accountDeleteHarness {
	h := newAccountDeleteHarness()
	h.handler.SetUsers(fakeDeletionUsers{user: &domain.User{ID: deleteNowUserID, Email: deleteTestEmail}})
	return h
}

func TestAccountDelete_DeleteNowAtTheStartNeedsTheTypedWordsBeforeTheProof(t *testing.T) {
	h := newDeleteNowHarness()
	for _, body := range []string{
		`{"password":"pw-1","confirm":"dev@example.test","deleteNow":true}`,
		`{"password":"pw-1","confirm":"dev@example.test","deleteNow":true,"confirmNow":"delete"}`,
		`{"password":"pw-1","confirm":"dev@example.test","deleteNow":true,"confirmNow":"delete later"}`,
	} {
		rec := h.do(http.MethodPost, deletePath, body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), deleteNowTyped) {
			t.Fatalf("%s: status %d %s", body, rec.Code, rec.Body)
		}
	}
	if len(h.fresh.users) != 0 || len(h.svc.requests) != 0 {
		t.Fatalf("a typo spent a proof (%v) or deleted (%v)", h.fresh.users, h.svc.requests)
	}
}

func TestAccountDelete_DeleteNowAtTheStartIsRecordedAsTheChoice(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deletePath, deleteNowBody)
	if rec.Code != http.StatusAccepted || len(h.svc.requestedNow) != 1 || !h.svc.requestedNow[0] {
		t.Fatalf("status %d %s, choices %v", rec.Code, rec.Body, h.svc.requestedNow)
	}
	if !strings.Contains(rec.Body.String(), `"status":"deleting"`) {
		t.Fatalf("body %s", rec.Body)
	}
	if h.fresh.proofs[0].Password != "pw-1" {
		t.Fatal("the password re-check was skipped")
	}
}

func TestAccountDelete_AnEmailTypoStillStopsDeleteNowFirst(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deletePath, `{"password":"pw-1","confirm":"other@example.test","deleteNow":true,"confirmNow":"delete now"}`)
	if rec.Code != http.StatusBadRequest || len(h.fresh.users) != 0 || len(h.svc.requests) != 0 {
		t.Fatalf("status %d reauth %v", rec.Code, h.fresh.users)
	}
}

func TestAccountDelete_DefaultRequestStaysSevenDays(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deletePath, deleteBody)
	if rec.Code != http.StatusAccepted || h.svc.requestedNow[0] || !strings.Contains(rec.Body.String(), `"status":"pending"`) {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func TestAccountDelete_PasswordlessDeleteNowCarriesTheChoiceToTheMailedLink(t *testing.T) {
	h := newDeleteNowHarness()
	h.fresh.byEmail = true
	rec := h.do(http.MethodPost, deletePath, `{"confirm":"dev@example.test","deleteNow":true,"confirmNow":"delete now"}`)
	if rec.Code != http.StatusAccepted || len(h.svc.startedNow) != 1 || !h.svc.startedNow[0] {
		t.Fatalf("status %d %s choices %v", rec.Code, rec.Body, h.svc.startedNow)
	}
}

func TestAccountDelete_DeleteNowRouteIsPublicAndChecksTheWordsFirst(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deleteNowPath, `{"token":"tok-c","password":"pw-1"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), deleteNowTyped) {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if len(h.fresh.users) != 0 || len(h.svc.nowByToken) != 0 {
		t.Fatal("a typo reached the token lookup or the proof")
	}
}

func TestAccountDelete_DeleteNowRouteChecksThePasswordOfTheTokensAccount(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deleteNowPath, nowTokenBody)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"deleting"`) {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if len(h.fresh.users) != 1 || h.fresh.users[0] != deleteNowUserID || h.fresh.proofs[0].Password != "pw-1" {
		t.Fatalf("proof %v %+v: the token's own account must be re-checked", h.fresh.users, h.fresh.proofs)
	}
	if got := h.svc.nowByToken; len(got) != 2 || got[1] != "tok-c" {
		t.Fatalf("deleted with %v", got)
	}
}

func TestAccountDelete_DeleteNowRouteWithAWrongPasswordDeletesNothing(t *testing.T) {
	h := newDeleteNowHarness()
	h.fresh.err = errors.New("wrong password")
	rec := h.do(http.MethodPost, deleteNowPath, nowTokenBody)
	if rec.Code != http.StatusForbidden || len(h.svc.nowByToken) != 1 {
		t.Fatalf("status %d, calls %v", rec.Code, h.svc.nowByToken)
	}
}

func TestAccountDelete_DeleteNowRouteAnswersAWrongTokenLikeTheCancelRoute(t *testing.T) {
	h := newDeleteNowHarness()
	h.svc.pendingErr = accountdelete.ErrTokenInvalid
	rec := h.do(http.MethodPost, deleteNowPath, nowTokenBody)
	h.svc.cancelErr = accountdelete.ErrTokenInvalid
	cancel := h.do(http.MethodPost, deletePath+"/cancel", `{"token":"wrong"}`)
	if rec.Code != http.StatusBadRequest || rec.Body.String() != cancel.Body.String() {
		t.Fatalf("delete now %d %s, cancel %d %s", rec.Code, rec.Body, cancel.Code, cancel.Body)
	}
	if len(h.fresh.users) != 0 {
		t.Fatal("a password was checked for an unknown token")
	}
}

func TestAccountDelete_DeleteNowRouteForAnAccountWithNoPasswordMailsTheSecondLink(t *testing.T) {
	h := newDeleteNowHarness()
	h.fresh.byEmail = true
	rec := h.do(http.MethodPost, deleteNowPath, `{"token":"tok-c","confirmNow":"delete now"}`)
	if rec.Code != http.StatusAccepted || !strings.Contains(rec.Body.String(), "confirm_by_email") {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if len(h.svc.nowMailed) != 1 || h.svc.nowMailed[0] != "tok-c" || len(h.svc.nowByToken) != 1 {
		t.Fatalf("mailed %v, deleted %v: the cancel token alone must delete nothing", h.svc.nowMailed, h.svc.nowByToken)
	}
}

// After day 9 the address is unreadable, so no second link can be mailed: the holder's own link is enough.
func TestAccountDelete_DeleteNowRouteWithAnUnreadableAddressDeletesWithoutASecondLink(t *testing.T) {
	h := newDeleteNowHarness()
	h.handler.SetUsers(fakeDeletionUsers{user: &domain.User{ID: deleteNowUserID, Email: emailhash.Prefix + "abc"}})
	h.fresh.byEmail = true
	rec := h.do(http.MethodPost, deleteNowPath, `{"token":"tok-c","confirmNow":"delete now"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "deleting") || len(h.svc.nowMailed) != 0 {
		t.Fatalf("status %d %s, mailed %v", rec.Code, rec.Body, h.svc.nowMailed)
	}
}

// The page asks before the button, so it can say what will happen; asking deletes and mails nothing.
func TestAccountDelete_DeleteNowRouteCheckSaysWhetherTheAccountCanBeMailed(t *testing.T) {
	for email, want := range map[string]string{deleteTestEmail: `"noMail":false`, emailhash.Prefix + "abc": `"noMail":true`} {
		h := newDeleteNowHarness()
		h.handler.SetUsers(fakeDeletionUsers{user: &domain.User{ID: deleteNowUserID, Email: email}})
		rec := h.do(http.MethodPost, deleteNowPath, `{"token":"tok-c","check":true}`)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), want) {
			t.Fatalf("status %d %s, want %s", rec.Code, rec.Body, want)
		}
		if len(h.svc.nowMailed) != 0 || len(h.svc.nowByToken) != 1 {
			t.Fatalf("mailed %v, calls %v: a check only looks the account up", h.svc.nowMailed, h.svc.nowByToken)
		}
	}
}

func TestAccountDelete_DeleteNowRouteCheckWinsOverAConfirmToken(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deleteNowPath, `{"token":"tok-c","confirmToken":"tok-link","check":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "noMail") || len(h.svc.nowByLink) != 0 {
		t.Fatalf("status %d %s, deleted by link %v", rec.Code, rec.Body, h.svc.nowByLink)
	}
}

func TestAccountDelete_DeleteNowRouteWithTheMailedLinkDeletes(t *testing.T) {
	h := newDeleteNowHarness()
	rec := h.do(http.MethodPost, deleteNowPath, nowLinkBody)
	if rec.Code != http.StatusOK || len(h.svc.nowByLink) != 1 || h.svc.nowByLink[0] != "tok-link" {
		t.Fatalf("status %d %s %v", rec.Code, rec.Body, h.svc.nowByLink)
	}
	h.svc.nowErr = accountdelete.ErrTokenInvalid
	if rec := h.do(http.MethodPost, deleteNowPath, nowLinkBody); rec.Code != http.StatusBadRequest {
		t.Fatalf("a bad link: %d", rec.Code)
	}
}

func TestAccountDelete_DeleteNowRouteRefusals(t *testing.T) {
	cases := map[string]struct {
		err  error
		code int
	}{
		"busy":      {accountdelete.ErrBusy, http.StatusConflict},
		"suspended": {accountdelete.ErrSuspended, http.StatusForbidden},
		"protected": {&accountdelete.ProtectedProjectsError{Projects: []accountdelete.Project{{ID: "proj-9"}}}, http.StatusConflict},
		"store":     {errors.New("pq: connection refused"), http.StatusInternalServerError},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newDeleteNowHarness()
			h.svc.nowErr = c.err
			rec := h.do(http.MethodPost, deleteNowPath, nowTokenBody)
			if rec.Code != c.code || strings.Contains(rec.Body.String(), "pq:") {
				t.Fatalf("status %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestAccountDelete_DeleteNowRouteBodyIsClosed(t *testing.T) {
	h := newDeleteNowHarness()
	if rec := h.do(http.MethodPost, deleteNowPath, `{"token":"t","confirmNow":"delete now","extra":1}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d", rec.Code)
	}
	big := `{"token":"` + strings.Repeat("a", 9*1024) + `"}`
	req := httptest.NewRequest(http.MethodPost, deleteNowPath, strings.NewReader(big))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a body over the limit: %d", rec.Code)
	}
}

func TestAccountDelete_DeleteNowRouteIsRateLimitedLikeCancel(t *testing.T) {
	h := newDeleteNowHarness()
	limited := 0
	h.handler.SetTokenLimit(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limited++
			httpError(w, "slow down", http.StatusTooManyRequests)
		})
	})
	h.rebuild()
	for _, path := range []string{deletePath + "/cancel", deleteNowPath} {
		if rec := h.do(http.MethodPost, path, nowTokenBody); rec.Code != http.StatusTooManyRequests {
			t.Fatalf("%s: %d", path, rec.Code)
		}
	}
	if limited != 2 || len(h.svc.nowByToken) != 0 {
		t.Fatalf("limiter ran %d times, deleted %v", limited, h.svc.nowByToken)
	}
}
