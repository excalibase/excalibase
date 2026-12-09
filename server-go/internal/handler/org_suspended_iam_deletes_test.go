package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
)

func iamDeleteRouter(guard *orgguard.Guard) (http.Handler, *int) {
	reached := 0
	h := NewOrgHandler(&memberLookupStore{members: map[string]bool{"member": true}}, nil)
	h.SetOrgGuard(guard)
	r := chi.NewRouter()
	r.Route("/{orgId}", func(r chi.Router) {
		r.Use(h.refuseSuspendedIAMDeletes)
		r.HandleFunc("/*", func(w http.ResponseWriter, _ *http.Request) {
			reached++
			w.WriteHeader(http.StatusNoContent)
		})
	})
	return r, &reached
}

func iamDelete(router http.Handler, path, userID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, path, nil)
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: userID}))
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

const (
	detachPath       = "/org1/iam/members/u2/policies/pol-x"
	deletePolicyPath = "/org1/iam/policies/pol-x"
)

func TestSuspendedOrgRefusesAMembersDetach(t *testing.T) {
	router, reached := iamDeleteRouter(suspendedOrgGuard("org1"))
	w := iamDelete(router, detachPath, "member")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), orgguard.Message) || *reached != 0 {
		t.Fatalf("detach = %d %s (reached %d), want 403 with the suspension message", w.Code, w.Body.String(), *reached)
	}
}

func TestSuspendedOrgLeavesAnOutsiderTheHandlers404(t *testing.T) {
	router, reached := iamDeleteRouter(suspendedOrgGuard("org1"))
	w := iamDelete(router, detachPath, "stranger")
	if *reached != 1 || strings.Contains(w.Body.String(), orgguard.Message) {
		t.Fatalf("outsider got %d (reached %d), want the request left to the handler without a word about the org", w.Code, *reached)
	}
}

func TestSuspendedOrgStillLetsAnUnheldPolicyBeDeletedAndAGoodOrgDetach(t *testing.T) {
	router, reached := iamDeleteRouter(suspendedOrgGuard("org1"))
	if w := iamDelete(router, deletePolicyPath, "member"); w.Code != http.StatusNoContent {
		t.Fatalf("policy delete in a suspended org = %d, want it let through", w.Code)
	}
	good, goodReached := iamDeleteRouter(suspendedOrgGuard())
	if w := iamDelete(good, detachPath, "member"); w.Code != http.StatusNoContent || *goodReached != 1 {
		t.Fatalf("detach in an org in good standing = %d, want it let through", w.Code)
	}
	if *reached != 1 {
		t.Fatalf("reached %d", *reached)
	}
}

const (
	accountDetachPath = "/org1/iam/service-accounts/sa-1/policies/pol-x"
	keyRevokePath     = "/org1/iam/service-accounts/sa-1/keys/EXSKabc"
	accountDeletePath = "/org1/iam/service-accounts/sa-1"
)

func TestSuspendedOrgRefusesAServiceAccountsDetachButNotItsCleanup(t *testing.T) {
	router, reached := iamDeleteRouter(suspendedOrgGuard("org1"))
	w := iamDelete(router, accountDetachPath, "member")
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), orgguard.Message) || *reached != 0 {
		t.Fatalf("account detach = %d %s (reached %d), want 403 with the suspension message", w.Code, w.Body.String(), *reached)
	}
	for _, path := range []string{keyRevokePath, accountDeletePath} {
		if w := iamDelete(router, path, "member"); w.Code != http.StatusNoContent {
			t.Fatalf("%s in a suspended org = %d, want it let through", path, w.Code)
		}
	}
}
