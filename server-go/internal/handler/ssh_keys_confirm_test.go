package handler

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/sshkeys"
	"github.com/go-chi/chi/v5"
)

const (
	sshKeyTestToken   = "feedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedface"
	sshKeyConfirmPath = "/confirm"
)

func TestSSHKeysList_SaysHowAnAddIsConfirmed(t *testing.T) {
	for byEmail, want := range map[bool]string{false: "password", true: "email"} {
		h := newSSHKeysHarness()
		h.fresh.byEmail = byEmail
		var body map[string]any
		if err := json.Unmarshal(h.do(http.MethodGet, "/").Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["addConfirmation"] != want {
			t.Errorf("byEmail %v: addConfirmation = %v, want %q", byEmail, body["addConfirmation"], want)
		}
	}
	h := newSSHKeysHarness()
	h.fresh.byEmail, h.fresh.emailErr = true, errors.New("db down")
	rec := h.do(http.MethodGet, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"addConfirmation":"password"`) {
		t.Fatalf("an unreadable mark must read as the stricter way: %d %s", rec.Code, rec.Body)
	}
}

// An account with no password gets no key from the add itself: the proven key
// waits, and the link goes to the account's mailbox only.
func TestSSHKeyAdd_AnAccountWithNoPasswordGetsALinkNotAKey(t *testing.T) {
	h := newSSHKeysHarness()
	h.fresh.byEmail = true
	rec := h.post("/", addBody(""))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if len(h.keys.added) != 0 || len(h.keys.pendingAdds) != 1 || h.keys.pendingAdds[0].UserID != "user-1" || h.keys.pendingAdds[0].Challenge != sshKeyTestChallenge {
		t.Fatalf("adds %d, pending %+v", len(h.keys.added), h.keys.pendingAdds)
	}
	if len(h.notices.confirmed) != 1 || h.notices.confirmed[0] != sshKeyTestToken || h.notices.confirms[0].user.ID != "user-1" || h.notices.confirms[0].key.ID != sshKeyTestID {
		t.Fatalf("link mails = %+v", h.notices.confirmed)
	}
	if strings.Contains(rec.Body.String(), sshKeyTestToken) || strings.Contains(rec.Body.String(), sshKeyTestID) || !strings.Contains(rec.Body.String(), `"status":"confirm_by_email"`) {
		t.Fatalf("answer = %s", rec.Body)
	}
	if len(h.notices.sent) != 0 || len(h.audit.entries) != 0 {
		t.Fatal("a key that is not active yet was mailed or audited as added")
	}
}

// With no way to mail the link the add is refused before the challenge is
// spent; a link that could not be sent says so.
func TestSSHKeyAdd_ByEmailFailsClosedWhenTheLinkCannotBeMailed(t *testing.T) {
	h := newSSHKeysHarness()
	h.fresh.byEmail, h.notices.noMail = true, true
	rec := h.post("/", addBody(""))
	if rec.Code != http.StatusServiceUnavailable || len(h.keys.pendingAdds) != 0 || len(h.keys.added) != 0 {
		t.Fatalf("no mailer: %d %s, pending %d", rec.Code, rec.Body, len(h.keys.pendingAdds))
	}
	h = newSSHKeysHarness()
	h.fresh.byEmail, h.notices.sendErr = true, errors.New("smtp: 10.0.0.5 refused")
	rec = h.post("/", addBody(""))
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "10.0.0.5") || len(h.keys.added) != 0 {
		t.Fatalf("send failed: %d %s", rec.Code, rec.Body)
	}
}

func TestSSHKeyAdd_ByEmailRefusalsAreTheSameUniformAnswer(t *testing.T) {
	h := newSSHKeysHarness()
	h.fresh.byEmail, h.keys.addErr = true, sshkeys.ErrCannotAdd
	rec := h.post("/", addBody(""))
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), sshKeyCannotAdd) || len(h.notices.confirmed) != 0 {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(h.audit.entries) != 1 || h.audit.entries[0].Action != "ssh_key.add_refused" {
		t.Fatalf("audit = %+v", h.audit.entries)
	}
}

func TestSSHKeyConfirm_ActivatesTheKeyForTheSignedInUser(t *testing.T) {
	h := newSSHKeysHarness()
	rec := h.post(sshKeyConfirmPath, `{"token":"`+sshKeyTestToken+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d %s", rec.Code, rec.Body)
	}
	if len(h.keys.confirmed) != 1 || h.keys.confirmed[0] != [2]string{"user-1", sshKeyTestToken} {
		t.Fatalf("confirmed = %v", h.keys.confirmed)
	}
	if !strings.Contains(rec.Body.String(), sshKeyTestID) || strings.Contains(rec.Body.String(), "AAAAsecretblob") || strings.Contains(rec.Body.String(), sshKeyTestToken) {
		t.Fatalf("answer = %s", rec.Body)
	}
	if len(h.audit.entries) != 1 || h.audit.entries[0].Action != "ssh_key.add" || len(h.notices.sent) != 1 || !h.notices.sent[0].added {
		t.Fatalf("audit %+v, notices %+v", h.audit.entries, h.notices.sent)
	}
}

func TestSSHKeyConfirm_Refusals(t *testing.T) {
	cases := map[string]struct {
		body   string
		err    error
		status int
		audits int
	}{
		"the uniform refusal": {`{"token":"x"}`, sshkeys.ErrCannotAdd, http.StatusBadRequest, 1},
		"a store failure":     {`{"token":"x"}`, errors.New("pq: 10.0.0.5"), http.StatusInternalServerError, 0},
		"not json":            {`token=x`, nil, http.StatusBadRequest, 0},
		"an unknown field":    {`{"token":"x","userId":"user-2"}`, nil, http.StatusBadRequest, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newSSHKeysHarness()
			h.keys.addErr = tc.err
			rec := h.post(sshKeyConfirmPath, tc.body)
			if rec.Code != tc.status || strings.Contains(rec.Body.String(), "10.0.0.5") {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
			if len(h.audit.entries) != tc.audits || len(h.notices.sent) != 0 {
				t.Fatalf("audit %+v, notices %d", h.audit.entries, len(h.notices.sent))
			}
			if wantCalls := map[bool]int{true: 1, false: 0}[tc.err != nil]; len(h.keys.confirmed) != wantCalls {
				t.Fatalf("the service was called %d times, want %d", len(h.keys.confirmed), wantCalls)
			}
		})
	}
}

func TestSSHKeyConfirm_TheRefusalIsTheUniformAnswer(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.addErr = sshkeys.ErrCannotAdd
	if rec := h.post(sshKeyConfirmPath, `{"token":"x"}`); !strings.Contains(rec.Body.String(), sshKeyCannotAdd) {
		t.Fatalf("not the uniform answer: %s", rec.Body)
	}
}

func TestSSHKeyConfirm_RefusesAnUnauthenticatedCaller(t *testing.T) {
	h := newSSHKeysHarness()
	h.user = nil
	if rec := h.post(sshKeyConfirmPath, `{"token":"x"}`); rec.Code != http.StatusUnauthorized || len(h.keys.confirmed) != 0 {
		t.Fatalf("unauthenticated = %d", rec.Code)
	}
}

// Garbage tokens must not fill the audit log; a real link that was refused is still recorded.
func TestSSHKeyConfirm_AnUnknownTokenIsNotAudited(t *testing.T) {
	h := newSSHKeysHarness()
	h.keys.addErr = sshkeys.ErrUnknownLink
	rec := h.post(sshKeyConfirmPath, `{"token":"x"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), sshKeyCannotAdd) {
		t.Fatalf("got %d %s", rec.Code, rec.Body)
	}
	if len(h.audit.entries) != 0 {
		t.Fatalf("an unknown token was audited: %+v", h.audit.entries)
	}
}

func TestSSHKeyConfirm_RunsBehindItsOwnLimit(t *testing.T) {
	h := newSSHKeysHarness()
	limited := 0
	h.handler.SetConfirmLimit(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			limited++
			httpError(w, "slow down", http.StatusTooManyRequests)
		})
	})
	router := chi.NewRouter()
	router.Route("/api/auth/ssh-keys", h.handler.Routes)
	h.router = router
	if rec := h.post(sshKeyConfirmPath, `{"token":"x"}`); rec.Code != http.StatusTooManyRequests || limited != 1 || len(h.keys.confirmed) != 0 {
		t.Fatalf("confirm = %d, limited %d", rec.Code, limited)
	}
	if rec := h.post(sshKeyChallengePath, `{"publicKey":"x"}`); rec.Code == http.StatusTooManyRequests || limited != 1 {
		t.Fatalf("the confirm limit reached another route: %d", rec.Code)
	}
}
