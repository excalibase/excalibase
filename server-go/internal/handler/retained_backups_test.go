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

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// fakeHeldBackups holds backups per org the way the store does: a read only ever sees its own org's.
type fakeHeldBackups struct {
	byOrg map[string][]storage.RetainedServiceBackup
	err   error
	asked []string
}

func (f *fakeHeldBackups) ListRetainedServiceBackups(_ context.Context, orgID string) ([]storage.RetainedServiceBackup, error) {
	f.asked = append(f.asked, orgID)
	return f.byOrg[orgID], f.err
}

func (f *fakeHeldBackups) GetRetainedServiceBackup(_ context.Context, orgID, id string) (*storage.RetainedServiceBackup, error) {
	f.asked = append(f.asked, orgID)
	if f.err != nil {
		return nil, f.err
	}
	for _, b := range f.byOrg[orgID] {
		if b.ID == id {
			return &b, nil
		}
	}
	return nil, storage.ErrRetainedBackupNotFound
}

func heldRecord(id, orgID string) storage.RetainedServiceBackup {
	return storage.RetainedServiceBackup{
		ID: id, ContainerID: "prj-1", OrgID: orgID, ContainerName: "shop", Kind: "valkey", ServiceID: "vk-1", Type: "full",
		Status: "COMPLETED", SizeBytes: 42, Location: "s3://secret-bucket/valkey/prj-1/key", Attempts: 3, LastError: "dial tcp 10.0.0.9: refused",
		TakenAt: time.Unix(1000, 0).UTC(), DeletedAt: time.Unix(2000, 0).UTC(), RetainedUntil: time.Unix(3000, 0).UTC(),
	}
}

func heldRouter(h *RetainedBackupsHandler) http.Handler {
	r := chi.NewRouter()
	r.Route("/orgs/{orgId}", func(r chi.Router) { h.OrgRoutes(r, func(next http.Handler) http.Handler { return next }) })
	return r
}

func getHeld(h http.Handler, path, userID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if userID != "" {
		req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: userID}))
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// roleMember is one user holding one role in one org; everyone else is outside it.
type roleMember struct{ orgID, userID, role string }

func (m roleMember) GetOrgMember(_ context.Context, orgID, userID string) (*domain.OrgMember, error) {
	if orgID == m.orgID && userID == m.userID {
		return &domain.OrgMember{OrgID: orgID, UserID: userID, Role: m.role}, nil
	}
	return nil, errors.New("not a member")
}

func twoOrgs() (*fakeHeldBackups, http.Handler) {
	source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{
		"o1": {heldRecord("bk-a", "o1")},
		"o2": {heldRecord("bk-b", "o2")},
	}}
	return source, heldRouter(NewRetainedBackupsHandler(source, roleMember{"o1", "u1", "admin"}))
}

func TestAnAdminListsTheirOrgsHeldBackupsWithoutInternals(t *testing.T) {
	_, h := twoOrgs()
	w := getHeld(h, "/orgs/o1/retained-backups", "u1")
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	body := w.Body.String()
	for _, leaked := range []string{"secret-bucket", "s3://", "10.0.0.9", "attempts", "lastError", "last_error", "location", "o1"} {
		if strings.Contains(body, leaked) {
			t.Errorf("the list leaks %q: %s", leaked, body)
		}
	}
	var got struct {
		Backups       []map[string]any `json:"backups"`
		RetentionDays int              `json:"retentionDays"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Backups) != 1 || got.RetentionDays != 14 {
		t.Fatalf("%v %s", err, body)
	}
	b := got.Backups[0]
	if b["id"] != "bk-a" || b["projectName"] != "shop" || b["kind"] != "valkey" || b["serviceId"] != "vk-1" || b["status"] != "COMPLETED" || b["sizeBytes"] != float64(42) {
		t.Errorf("view = %v", b)
	}
	if b["retainedUntil"] == nil || b["deletedAt"] == nil || b["takenAt"] == nil {
		t.Errorf("view lacks its times: %v", b)
	}
}

func TestAnOrgWithNothingHeldGetsAnEmptyList(t *testing.T) {
	h := heldRouter(NewRetainedBackupsHandler(&fakeHeldBackups{}, roleMember{"o1", "u1", "owner"}))
	w := getHeld(h, "/orgs/o1/retained-backups", "u1")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"backups":[]`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestOneHeldBackupIsReadByItsOrgOnly(t *testing.T) {
	_, h := twoOrgs()
	if w := getHeld(h, "/orgs/o1/retained-backups/bk-a", "u1"); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"bk-a"`) {
		t.Fatalf("own backup: %d %s", w.Code, w.Body)
	}
	// Org o2's backup asked for through o1: o1's read cannot see it.
	if w := getHeld(h, "/orgs/o1/retained-backups/bk-b", "u1"); w.Code != http.StatusNotFound {
		t.Fatalf("another org's backup through my org: %d", w.Code)
	}
}

func TestANonMemberOrAnonymousCallerReadsNoHeldBackups(t *testing.T) {
	source, h := twoOrgs()
	for _, path := range []string{"/orgs/o2/retained-backups", "/orgs/o2/retained-backups/bk-b"} {
		if w := getHeld(h, path, "u1"); w.Code != http.StatusNotFound {
			t.Errorf("a member of o1 reading o2 (%s): %d", path, w.Code)
		}
		if w := getHeld(h, path, ""); w.Code != http.StatusUnauthorized {
			t.Errorf("anonymous (%s): %d", path, w.Code)
		}
	}
	if len(source.asked) != 0 {
		t.Fatalf("the store was asked for %v", source.asked)
	}
}

func TestAFailedReadIsAServerErrorWithoutDetailForHeldBackups(t *testing.T) {
	source := &fakeHeldBackups{err: errors.New("pq: connection refused at 10.0.0.1")}
	h := heldRouter(NewRetainedBackupsHandler(source, roleMember{"o1", "u1", "admin"}))
	for _, path := range []string{"/orgs/o1/retained-backups", "/orgs/o1/retained-backups/bk-a"} {
		w := getHeld(h, path, "u1")
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.0.0.1") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
}

func TestHeldBackupsHaveNoWriteRoutes(t *testing.T) {
	_, h := twoOrgs()
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		for _, path := range []string{"/orgs/o1/retained-backups", "/orgs/o1/retained-backups/bk-a", "/orgs/o1/retained-backups/bk-a/restore"} {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
			if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
				t.Errorf("%s %s: %d, want no such route", method, path, w.Code)
			}
		}
	}
}

func TestAClosedGateAnswersNotFoundWithoutReadingTheStore(t *testing.T) {
	source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{"o1": {heldRecord("bk-a", "o1")}}}
	r := chi.NewRouter()
	r.Route("/orgs/{orgId}", func(r chi.Router) {
		NewRetainedBackupsHandler(source, roleMember{"o1", "u1", "admin"}).OrgRoutes(r, func(http.Handler) http.Handler { return http.NotFoundHandler() })
	})
	for _, path := range []string{"/orgs/o1/retained-backups", "/orgs/o1/retained-backups/bk-a"} {
		if w := getHeld(r, path, "u1"); w.Code != http.StatusNotFound || len(source.asked) != 0 {
			t.Errorf("%s: %d, store asked %v", path, w.Code, source.asked)
		}
	}
}

func TestOnlyAnOwnerOrAdminReadsHeldBackups(t *testing.T) {
	for role, want := range map[string]int{"owner": http.StatusOK, "admin": http.StatusOK, "developer": http.StatusForbidden, "viewer": http.StatusForbidden, "": http.StatusForbidden} {
		source := &fakeHeldBackups{byOrg: map[string][]storage.RetainedServiceBackup{"o1": {heldRecord("bk-a", "o1")}}}
		h := heldRouter(NewRetainedBackupsHandler(source, roleMember{"o1", "u1", role}))
		for _, path := range []string{"/orgs/o1/retained-backups", "/orgs/o1/retained-backups/bk-a"} {
			if w := getHeld(h, path, "u1"); w.Code != want {
				t.Errorf("role %q %s: %d, want %d", role, path, w.Code, want)
			}
		}
		if want == http.StatusForbidden && len(source.asked) != 0 {
			t.Errorf("role %q: the store was read for a refused caller", role)
		}
	}
}
