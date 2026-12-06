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

	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/go-chi/chi/v5"
)

type fakeTunnelSwitches struct {
	state  domain.SSHTunnelSwitchState
	getErr error
	setErr error
	sets   []domain.SSHTunnelSwitch
	by     []string
}

func (f *fakeTunnelSwitches) GetSSHTunnelSwitch(_ context.Context, projectID string) (domain.SSHTunnelSwitchState, error) {
	state := f.state
	state.ProjectID = projectID
	return state, f.getErr
}

func (f *fakeTunnelSwitches) SetSSHTunnelSwitch(_ context.Context, projectID string, want domain.SSHTunnelSwitch, updatedBy string) (domain.SSHTunnelSwitch, domain.SSHTunnelSwitchState, error) {
	if f.setErr != nil {
		return domain.SSHTunnelSwitch{}, domain.SSHTunnelSwitchState{}, f.setErr
	}
	f.sets, f.by = append(f.sets, want), append(f.by, updatedBy)
	previous := f.state.SSHTunnelSwitch
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	f.state = domain.SSHTunnelSwitchState{ProjectID: projectID, SSHTunnelSwitch: want, UpdatedBy: updatedBy, UpdatedAt: &at}
	return previous, f.state, nil
}

func tunnelSwitchCall(h *SSHTunnelSwitchHandler, method, body, role string, signedIn bool) *httptest.ResponseRecorder {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ssh-tunnel", h.Routes)
	req := httptest.NewRequest(method, "/api/projects/proj-abc/ssh-tunnel/", strings.NewReader(body))
	if role != "" {
		req = req.WithContext(custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: role}}))
	}
	if signedIn {
		req = asUser(req, "user")
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func tunnelSwitchBody(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", w.Body.String(), err)
	}
	return out
}

func TestGetSSHTunnelSwitch_ReportsOffForAProjectThatNeverChose(t *testing.T) {
	w := tunnelSwitchCall(NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{}, nil), http.MethodGet, "", domain.OrgRoleDeveloper, true)
	if w.Code != http.StatusOK {
		t.Fatalf("GET %d %s", w.Code, w.Body.String())
	}
	body := tunnelSwitchBody(t, w)
	if body["projectId"] != "proj-abc" || body["enabled"] != false || body["tunnelIgnoresAllowList"] != false || body["canChange"] != false {
		t.Fatalf("body %v", body)
	}
	if _, has := body["updatedAt"]; has {
		t.Fatalf("a switch nobody set carries a change time: %v", body)
	}
	if _, has := body["updatedBy"]; has {
		t.Fatalf("the response names who changed it: %v", body)
	}
}

func TestGetSSHTunnelSwitch_ShowsTheStateAndWhetherTheCallerMayChangeIt(t *testing.T) {
	at := time.Date(2026, 12, 1, 8, 30, 0, 0, time.UTC)
	store := &fakeTunnelSwitches{state: domain.SSHTunnelSwitchState{SSHTunnelSwitch: domain.SSHTunnelSwitch{Enabled: true, IgnoresAllowList: true}, UpdatedBy: "user-9", UpdatedAt: &at}}
	body := tunnelSwitchBody(t, tunnelSwitchCall(NewSSHTunnelSwitchHandler(store, nil), http.MethodGet, "", domain.OrgRoleAdmin, true))
	if body["enabled"] != true || body["tunnelIgnoresAllowList"] != true || body["canChange"] != true || body["updatedAt"] != "2026-12-01T08:30:00Z" {
		t.Fatalf("body %v", body)
	}
}

func TestPutSSHTunnelSwitch_SavesAsTheCallerAndAuditsBothStates(t *testing.T) {
	store := &fakeTunnelSwitches{}
	audit := &recordingAudit{}
	h := NewSSHTunnelSwitchHandler(store, audit)
	w := tunnelSwitchCall(h, http.MethodPut, `{"enabled":true,"tunnelIgnoresAllowList":false}`, domain.OrgRoleAdmin, true)
	if w.Code != http.StatusOK {
		t.Fatalf("PUT %d %s", w.Code, w.Body.String())
	}
	if body := tunnelSwitchBody(t, w); body["enabled"] != true || body["tunnelIgnoresAllowList"] != false || body["canChange"] != true {
		t.Fatalf("body %v", body)
	}
	if len(store.sets) != 1 || !store.sets[0].Enabled || store.sets[0].IgnoresAllowList || store.by[0] != "u1" {
		t.Fatalf("stored %+v by %v", store.sets, store.by)
	}
	tunnelSwitchCall(h, http.MethodPut, `{"enabled":true,"tunnelIgnoresAllowList":true}`, domain.OrgRoleOwner, true)
	if len(audit.entries) != 2 {
		t.Fatalf("audit entries: %d", len(audit.entries))
	}
	entry := audit.entries[1]
	var details map[string]any
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil {
		t.Fatalf("details %q: %v", entry.Details, err)
	}
	if entry.Action != "ssh_tunnel.switch.update" || entry.UserID != "u1" || entry.ProjectID != "proj-abc" || entry.ResourceID != "proj-abc" ||
		details["outcome"] != "saved" || details["enabled"] != true || details["tunnelIgnoresAllowList"] != true ||
		details["previousEnabled"] != true || details["previousTunnelIgnoresAllowList"] != false {
		t.Fatalf("entry %+v details %v", entry, details)
	}
}

func TestPutSSHTunnelSwitch_RefusesWhatItCannotReadExactly(t *testing.T) {
	bodies := map[string]string{
		"not json":                         `not json`,
		"empty object":                     `{}`,
		"enabled missing":                  `{"tunnelIgnoresAllowList":false}`,
		"the exception missing":            `{"enabled":true}`,
		"an unknown field":                 `{"enabled":true,"tunnelIgnoresAllowList":false,"force":true}`,
		"a string for a boolean":           `{"enabled":"true","tunnelIgnoresAllowList":false}`,
		"null":                             `{"enabled":null,"tunnelIgnoresAllowList":false}`,
		"the exception on a switch at off": `{"enabled":false,"tunnelIgnoresAllowList":true}`,
		"two documents":                    `{"enabled":true,"tunnelIgnoresAllowList":false}{"enabled":false,"tunnelIgnoresAllowList":false}`,
		"over the size bound":              `{"enabled":true,"tunnelIgnoresAllowList":false,"pad":"` + strings.Repeat("a", 5000) + `"}`,
	}
	for name, body := range bodies {
		store := &fakeTunnelSwitches{}
		w := tunnelSwitchCall(NewSSHTunnelSwitchHandler(store, nil), http.MethodPut, body, domain.OrgRoleAdmin, true)
		if w.Code != http.StatusBadRequest || len(store.sets) != 0 {
			t.Errorf("%s: %d %s, stored %v", name, w.Code, w.Body.String(), store.sets)
		}
	}
}

// The route's middleware asks for Admin; the handler asks again, so a wiring
// slip cannot hand the switch to a developer or to nobody.
func TestPutSSHTunnelSwitch_RefusesBelowAdminAndWithoutAnAccount(t *testing.T) {
	const on = `{"enabled":true,"tunnelIgnoresAllowList":false}`
	cases := map[string]struct {
		role     string
		signedIn bool
		want     int
	}{
		"developer":         {domain.OrgRoleDeveloper, true, http.StatusForbidden},
		"viewer":            {domain.OrgRoleViewer, true, http.StatusForbidden},
		"no membership":     {"", true, http.StatusForbidden},
		"admin, no account": {domain.OrgRoleAdmin, false, http.StatusUnauthorized},
		"admin, signed in":  {domain.OrgRoleAdmin, true, http.StatusOK},
		"owner, signed in":  {domain.OrgRoleOwner, true, http.StatusOK},
		"an unknown role":   {"platform_admin", true, http.StatusForbidden},
		"developer, nobody": {domain.OrgRoleDeveloper, false, http.StatusForbidden},
		"admin, wrong case": {"Admin", true, http.StatusForbidden},
	}
	for name, tc := range cases {
		store := &fakeTunnelSwitches{}
		audit := &recordingAudit{}
		w := tunnelSwitchCall(NewSSHTunnelSwitchHandler(store, audit), http.MethodPut, on, tc.role, tc.signedIn)
		if w.Code != tc.want || (len(store.sets) == 1) != (tc.want == http.StatusOK) {
			t.Errorf("%s: %d, stored %v", name, w.Code, store.sets)
		}
	}
}

func TestSSHTunnelSwitch_FailsClosed(t *testing.T) {
	const on = `{"enabled":true,"tunnelIgnoresAllowList":false}`
	audit := &recordingAudit{}
	broken := NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{getErr: errors.New("pq: connection refused at 10.0.0.5"), setErr: errors.New("pq: connection refused at 10.0.0.5")}, audit)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		w := tunnelSwitchCall(broken, method, on, domain.OrgRoleAdmin, true)
		if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "10.0.0.5") || strings.Contains(w.Body.String(), "pq:") {
			t.Errorf("%s with a broken store: %d %s", method, w.Code, w.Body.String())
		}
	}
	if len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"refused"`) || strings.Contains(audit.entries[0].Details, "previous") {
		t.Fatalf("a failed change is audited as refused, once: %+v", audit.entries)
	}
	unwired := NewSSHTunnelSwitchHandler(nil, nil)
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if w := tunnelSwitchCall(unwired, method, on, domain.OrgRoleAdmin, true); w.Code != http.StatusServiceUnavailable {
			t.Errorf("%s with no store: %d", method, w.Code)
		}
	}
}

func TestSSHTunnelSwitch_RefusesAMalformedProjectID(t *testing.T) {
	h := NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{}, nil)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ssh-tunnel", h.Routes)
	req := asUser(httptest.NewRequest(http.MethodGet, "/api/projects/proj%20abc;x/ssh-tunnel/", nil), "user")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("got %d", w.Code)
	}
}
