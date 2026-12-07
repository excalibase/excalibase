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

	"github.com/excalibase/provisioning-poc/internal/auth"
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
		req = req.WithContext(auth.SetToken(req.Context(), &domain.AccessToken{Scopes: auth.ScopeSession}))
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

// The switch opens a network path to a database, so only the session Studio
// signs in with may flip it: a leaked token or key must not. The handler asks
// for itself, whatever the route's middleware did.
func TestPutSSHTunnelSwitch_AcceptsOnlyASignedInSession(t *testing.T) {
	const on = `{"enabled":true,"tunnelIgnoresAllowList":false}`
	service := &domain.User{ID: "svc-1", Role: "user", Active: true, Kind: domain.UserKindService}
	admin := &domain.User{ID: "u1", Role: "user", Active: true}
	cases := map[string]struct {
		user  *domain.User
		token *domain.AccessToken
		want  int
	}{
		"a session":                             {admin, &domain.AccessToken{Scopes: auth.ScopeSession}, http.StatusOK},
		"an access token with every scope":      {admin, &domain.AccessToken{Scopes: "projects:read,projects:write,admin"}, http.StatusForbidden},
		"a legacy access token with no scopes":  {admin, &domain.AccessToken{}, http.StatusForbidden},
		"an access token bound to this project": {admin, &domain.AccessToken{Scopes: "projects:write", ProjectID: "proj-abc"}, http.StatusForbidden},
		"a scope that only looks like session":  {admin, &domain.AccessToken{Scopes: "sessions,session:read"}, http.StatusForbidden},
		"a service key":                         {service, &domain.AccessToken{Scopes: "service"}, http.StatusForbidden},
		"a service principal with a session":    {service, &domain.AccessToken{Scopes: auth.ScopeSession}, http.StatusForbidden},
		"no credential on the request":          {admin, nil, http.StatusForbidden},
		"a session whose account has no id":     {&domain.User{Role: "user", Active: true}, &domain.AccessToken{Scopes: auth.ScopeSession}, http.StatusUnauthorized},
	}
	for name, tc := range cases {
		store := &fakeTunnelSwitches{}
		audit := &recordingAudit{}
		r := chi.NewRouter()
		r.Route("/api/projects/{projectId}/ssh-tunnel", NewSSHTunnelSwitchHandler(store, audit).Routes)
		req := httptest.NewRequest(http.MethodPut, "/api/projects/proj-abc/ssh-tunnel/", strings.NewReader(on))
		ctx := custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleOwner}})
		ctx = auth.SetUser(ctx, tc.user)
		if tc.token != nil {
			ctx = auth.SetToken(ctx, tc.token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(ctx))
		if w.Code != tc.want || (len(store.sets) == 1) != (tc.want == http.StatusOK) {
			t.Errorf("%s: %d %s, stored %v", name, w.Code, w.Body.String(), store.sets)
		}
		if tc.want == http.StatusForbidden && !strings.Contains(w.Body.String(), "signed-in session") {
			t.Errorf("%s: the refusal does not say a session is needed: %s", name, w.Body.String())
		}
	}
}

// Reading the switch stays open to a developer's access token.
func TestGetSSHTunnelSwitch_DoesNotNeedASession(t *testing.T) {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/ssh-tunnel", NewSSHTunnelSwitchHandler(&fakeTunnelSwitches{}, nil).Routes)
	req := httptest.NewRequest(http.MethodGet, "/api/projects/proj-abc/ssh-tunnel/", nil)
	ctx := custommw.WithProjectAccess(req.Context(), &custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleDeveloper}})
	ctx = auth.SetToken(auth.SetUser(ctx, &domain.User{ID: "u1", Active: true}), &domain.AccessToken{Scopes: "projects:read"})
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req.WithContext(ctx))
	if w.Code != http.StatusOK {
		t.Fatalf("GET with an access token: %d %s", w.Code, w.Body.String())
	}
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
	tunnelSwitchCall(h, http.MethodPut, `{"enabled":false,"tunnelIgnoresAllowList":false}`, domain.OrgRoleOwner, true)
	if len(audit.entries) != 2 {
		t.Fatalf("audit entries: %d", len(audit.entries))
	}
	entry := audit.entries[1]
	var details map[string]any
	if err := json.Unmarshal([]byte(entry.Details), &details); err != nil {
		t.Fatalf("details %q: %v", entry.Details, err)
	}
	if entry.Action != "ssh_tunnel.switch.update" || entry.UserID != "u1" || entry.ProjectID != "proj-abc" || entry.ResourceID != "proj-abc" ||
		details["outcome"] != "saved" || details["enabled"] != false || details["tunnelIgnoresAllowList"] != false ||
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
		"over the size bound":              `{"enabled":true,` + strings.Repeat(" ", 5000) + `"tunnelIgnoresAllowList":false}`,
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
		"admin, no account": {domain.OrgRoleAdmin, false, http.StatusForbidden},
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

// A platform admin who is not an admin member of the project may turn tunnels
// off (incident response) and nothing else: turning them on, or setting the
// allow-list exception, stays with the project's own admins.
func TestPutSSHTunnelSwitch_APlatformAdminOutsideTheProjectMayOnlyTurnItOff(t *testing.T) {
	on := domain.SSHTunnelSwitchState{SSHTunnelSwitch: domain.SSHTunnelSwitch{Enabled: true, IgnoresAllowList: true}}
	outsider := &custommw.ProjectAccess{PlatformAdmin: true}
	cases := map[string]struct {
		access *custommw.ProjectAccess
		body   string
		want   int
	}{
		"outsider turns it off":                    {outsider, `{"enabled":false,"tunnelIgnoresAllowList":false}`, http.StatusOK},
		"outsider turns it on":                     {outsider, `{"enabled":true,"tunnelIgnoresAllowList":false}`, http.StatusForbidden},
		"outsider sets the exception":              {outsider, `{"enabled":true,"tunnelIgnoresAllowList":true}`, http.StatusForbidden},
		"outsider sends the exception while off":   {outsider, `{"enabled":false,"tunnelIgnoresAllowList":true}`, http.StatusBadRequest},
		"platform admin who is a developer member": {&custommw.ProjectAccess{PlatformAdmin: true, Member: &domain.OrgMember{Role: domain.OrgRoleDeveloper}}, `{"enabled":true,"tunnelIgnoresAllowList":false}`, http.StatusForbidden},
		"platform admin who is an admin member":    {&custommw.ProjectAccess{PlatformAdmin: true, Member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, `{"enabled":true,"tunnelIgnoresAllowList":true}`, http.StatusOK},
		"a member admin turns it on":               {&custommw.ProjectAccess{Member: &domain.OrgMember{Role: domain.OrgRoleAdmin}}, `{"enabled":true,"tunnelIgnoresAllowList":true}`, http.StatusOK},
	}
	for name, tc := range cases {
		store := &fakeTunnelSwitches{state: on}
		audit := &recordingAudit{}
		r := chi.NewRouter()
		r.Route("/api/projects/{projectId}/ssh-tunnel", NewSSHTunnelSwitchHandler(store, audit).Routes)
		req := httptest.NewRequest(http.MethodPut, "/api/projects/proj-abc/ssh-tunnel/", strings.NewReader(tc.body))
		ctx := custommw.WithProjectAccess(req.Context(), tc.access)
		ctx = auth.SetToken(auth.SetUser(ctx, &domain.User{ID: "staff-1", Role: "platform_admin", Active: true}), &domain.AccessToken{Scopes: auth.ScopeSession})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req.WithContext(ctx))
		if w.Code != tc.want || (len(store.sets) == 1) != (tc.want == http.StatusOK) {
			t.Errorf("%s: %d %s, stored %v", name, w.Code, w.Body.String(), store.sets)
		}
		if tc.want != http.StatusForbidden {
			continue
		}
		if len(audit.entries) != 1 || audit.entries[0].UserID != "staff-1" || audit.entries[0].Action != "ssh_tunnel.switch.update" ||
			!strings.Contains(audit.entries[0].Details, `"outcome":"refused"`) || !strings.Contains(audit.entries[0].Details, `"enabled":true`) {
			t.Errorf("%s: the refusal is not audited with what was asked: %+v", name, audit.entries)
		}
	}
}
