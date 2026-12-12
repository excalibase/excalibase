package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

type fakeEnrolment struct {
	enrolled map[string]bool
	err      error
	asked    int
}

func (f *fakeEnrolment) SecondStepEnrolled(_ context.Context, userID string) (bool, error) {
	f.asked++
	return f.enrolled[userID], f.err
}

const staffAdminsPath = "/api/admin/users"

// staffCall runs one request as user through the gate and answers the status and whether the handler ran.
func staffCall(gate func(http.Handler) http.Handler, user *domain.User, method, path string) (*httptest.ResponseRecorder, bool, bool) {
	ran, pending := false, false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ran = true
		pending = SecondStepEnrolmentPending(r.Context())
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(method, path, nil)
	if user != nil {
		req = req.WithContext(SetUser(req.Context(), user))
	}
	w := httptest.NewRecorder()
	gate(next).ServeHTTP(w, req)
	return w, ran, pending
}

func TestStaffSecondStepHoldsAnUnenrolledAdminAtEnrolment(t *testing.T) {
	reader := &fakeEnrolment{enrolled: map[string]bool{}}
	gate := RequireStaffSecondStep(true, reader, nil)
	for _, role := range []string{"platform_admin", "platform_operator", "platform_viewer"} {
		staff := &domain.User{ID: "u-" + role, Role: role, Active: true}
		for _, path := range []string{staffAdminsPath, "/api/auth/users", "/api/orgs", "/api/projects/p1/backups", "/api/capacity"} {
			w, ran, _ := staffCall(gate, staff, http.MethodGet, path)
			if ran || w.Code != http.StatusForbidden {
				t.Fatalf("%s on %s: want 403 before the handler, got %d ran=%v", role, path, w.Code, ran)
			}
			var body map[string]string
			_ = json.Unmarshal(w.Body.Bytes(), &body)
			if body["code"] != ErrCodeSecondStepEnrolmentRequired {
				t.Fatalf("the refusal says why: %s", w.Body.String())
			}
		}
	}
}

func TestStaffSecondStepLeavesTheEnrolmentPathOpen(t *testing.T) {
	gate := RequireStaffSecondStep(true, &fakeEnrolment{enrolled: map[string]bool{}}, nil)
	admin := &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}
	open := [][2]string{
		{http.MethodGet, "/api/config"}, {http.MethodGet, "/api/auth/me"}, {http.MethodPost, "/api/auth/logout"},
		{http.MethodGet, "/api/auth/mfa"}, {http.MethodGet, "/api/auth/mfa/"}, {http.MethodPost, "/api/auth/mfa/enroll"},
		{http.MethodPost, "/api/auth/mfa/enroll/confirm"}, {http.MethodPost, "/api/auth/login"}, {http.MethodGet, "/api/auth/oauth/github/callback"},
	}
	for _, call := range open {
		w, ran, pending := staffCall(gate, admin, call[0], call[1])
		if !ran || w.Code != http.StatusOK || !pending {
			t.Fatalf("%s %s must stay open and say enrolment is pending: %d ran=%v pending=%v", call[0], call[1], w.Code, ran, pending)
		}
	}
	for _, call := range [][2]string{{http.MethodPost, "/api/auth/mfa/disable"}, {http.MethodPost, "/api/auth/mfa/recovery-codes"}, {http.MethodGet, "/api/auth/me/extra"}, {http.MethodPost, "/api/auth/me"}} {
		if _, ran, _ := staffCall(gate, admin, call[0], call[1]); ran {
			t.Fatalf("%s %s is not part of enrolment", call[0], call[1])
		}
	}
}

func TestStaffSecondStepLetsAnEnrolledAdminThrough(t *testing.T) {
	gate := RequireStaffSecondStep(true, &fakeEnrolment{enrolled: map[string]bool{"u-admin": true}}, nil)
	w, ran, pending := staffCall(gate, &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}, http.MethodGet, staffAdminsPath)
	if !ran || w.Code != http.StatusOK || pending {
		t.Fatalf("an enrolled admin passes: %d ran=%v pending=%v", w.Code, ran, pending)
	}
}

func TestStaffSecondStepIgnoresCustomersServicesAndAnonymousCalls(t *testing.T) {
	reader := &fakeEnrolment{enrolled: map[string]bool{}}
	gate := RequireStaffSecondStep(true, reader, nil)
	for _, user := range []*domain.User{
		nil,
		{ID: "u-dev", Role: "user", Active: true},
		{ID: "svc", Role: "platform_admin", Kind: domain.UserKindService, Active: true},
	} {
		if _, ran, _ := staffCall(gate, user, http.MethodGet, "/api/orgs"); !ran {
			t.Fatalf("not held: %+v", user)
		}
	}
	if reader.asked != 0 {
		t.Fatalf("only platform staff cost a lookup, asked %d", reader.asked)
	}
}

func TestStaffSecondStepOffChangesNothing(t *testing.T) {
	gate := RequireStaffSecondStep(false, &fakeEnrolment{enrolled: map[string]bool{}}, nil)
	if _, ran, pending := staffCall(gate, &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}, http.MethodGet, staffAdminsPath); !ran || pending {
		t.Fatal("self-host without the switch keeps today's behaviour")
	}
}

func TestStaffSecondStepFailsClosed(t *testing.T) {
	admin := &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}
	if w, ran, _ := staffCall(RequireStaffSecondStep(true, &fakeEnrolment{err: errors.New("db down")}, nil), admin, http.MethodGet, staffAdminsPath); ran || w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a lookup that fails must not let the admin through: %d ran=%v", w.Code, ran)
	}
	if w, ran, _ := staffCall(RequireStaffSecondStep(true, nil, nil), admin, http.MethodGet, staffAdminsPath); ran || w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no reader wired must not let the admin through: %d ran=%v", w.Code, ran)
	}
}

// A vault that starts sealed (manual unseal) must not lock out staff who have not enrolled yet: enrolment
// writes its secret to the vault, so the only way out is unsealing (or initialising) it first.
func TestStaffSecondStepLetsAHeldAdminOpenTheVault(t *testing.T) {
	gate := RequireStaffSecondStep(true, &fakeEnrolment{enrolled: map[string]bool{}}, nil)
	admin := &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}
	for _, path := range []string{"/api/vault/unseal", "/api/vault/init"} {
		if w, ran, _ := staffCall(gate, admin, http.MethodPost, path); !ran || w.Code != http.StatusOK {
			t.Fatalf("POST %s must reach the vault for a held admin: %d ran=%v", path, w.Code, ran)
		}
	}
	held := [][2]string{
		{http.MethodPost, "/api/vault/seal"}, {http.MethodPost, "/api/vault/rekey"}, {http.MethodGet, "/api/vault/secrets-list"},
		{http.MethodGet, "/api/vault/unseal"}, {http.MethodPost, "/api/vault/unseal/"}, {http.MethodPut, "/api/vault/secrets/projects/p1/x"},
	}
	for _, call := range held {
		if _, ran, _ := staffCall(gate, admin, call[0], call[1]); ran {
			t.Fatalf("%s %s is not opening the vault and stays held", call[0], call[1])
		}
	}
}

// A public route takes no credential, so a held account's leftover cookie must not break it.
func TestStaffSecondStepServesPublicRoutesToAHeldAdmin(t *testing.T) {
	public := map[string]bool{"/api/vault/status": true, "/api/setup/status": true, "/readyz": true}
	isPublic := func(r *http.Request) bool { return r.Method == http.MethodGet && public[r.URL.Path] }
	gate := RequireStaffSecondStep(true, &fakeEnrolment{enrolled: map[string]bool{}}, isPublic)
	admin := &domain.User{ID: "u-admin", Role: "platform_admin", Active: true}
	for path := range public {
		if w, ran, _ := staffCall(gate, admin, http.MethodGet, path); !ran || w.Code != http.StatusOK {
			t.Fatalf("public %s must answer a held admin: %d ran=%v", path, w.Code, ran)
		}
	}
	if _, ran, _ := staffCall(gate, admin, http.MethodGet, staffAdminsPath); ran {
		t.Fatal("a route that is not public stays held")
	}
}
