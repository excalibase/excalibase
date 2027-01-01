package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/service"
)

type fakeBansAPI struct {
	getErr, addErr, removeErr error
	bans                      []domain.DBEndpointBan
	mode                      domain.DBBanMode
	single                    bool
	removed                   []string
}

func (f *fakeBansAPI) view() service.DBBansView {
	mode := f.mode
	if mode == "" {
		mode = domain.DBBanModeEnforced
	}
	return service.DBBansView{ProjectID: "proj-a", Bans: f.bans, Mode: mode, Max: domain.MaxActiveDBBans, PublicEnabled: true, SingleHost: f.single}
}

func (f *fakeBansAPI) Bans(context.Context, string) (service.DBBansView, error) {
	if f.getErr != nil {
		return service.DBBansView{}, f.getErr
	}
	return f.view(), nil
}

func (f *fakeBansAPI) AddBan(_ context.Context, _ string, ban domain.DBEndpointBan) (service.DBBansView, error) {
	if f.addErr != nil {
		return service.DBBansView{}, f.addErr
	}
	f.bans = append(f.bans, ban)
	return f.view(), nil
}

func (f *fakeBansAPI) RemoveBan(_ context.Context, _, cidr string) (service.DBBansView, error) {
	if f.removeErr != nil {
		return service.DBBansView{}, f.removeErr
	}
	f.removed = append(f.removed, cidr)
	f.bans = nil
	return f.view(), nil
}

func bansRouter(api DBBansAPI, audit auditWriter) http.Handler {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/db-endpoint/bans", NewDBBansHandler(api, audit).Routes)
	return r
}

func callBans(router http.Handler, method, query, body, role string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/api/projects/proj-a/db-endpoint/bans/"+query, strings.NewReader(body))
	req.RemoteAddr = "198.51.100.23:51000"
	ctx := auth.SetUser(req.Context(), &domain.User{ID: "user-1", Active: true})
	ctx = custommw.WithProjectAccess(ctx, &custommw.ProjectAccess{Member: &domain.OrgMember{Role: role}})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

type bansWire struct {
	ProjectID     string `json:"projectId"`
	Mode          string `json:"mode"`
	Max           int    `json:"max"`
	PublicEnabled bool   `json:"publicEnabled"`
	SingleHost    bool   `json:"singleHost"`
	CanChange     bool   `json:"canChange"`
	Bans          []struct {
		CIDR      string    `json:"cidr"`
		Reason    string    `json:"reason"`
		Origin    string    `json:"origin"`
		Note      string    `json:"note"`
		CreatedBy string    `json:"createdBy"`
		ExpiresAt time.Time `json:"expiresAt"`
		Hits      int64     `json:"hits"`
	} `json:"bans"`
}

func decodeBans(t *testing.T, rec *httptest.ResponseRecorder) bansWire {
	t.Helper()
	var wire bansWire
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return wire
}

func TestBansGetReportsModeBansAndWhetherTheCallerMayChange(t *testing.T) {
	ban, _ := domain.NewManualDBBan("proj-a", "203.0.113.7", 2, "scanner", "user-9", time.Now())
	api := &fakeBansAPI{bans: []domain.DBEndpointBan{ban}, mode: domain.DBBanModeStored}
	for role, canChange := range map[string]bool{domain.OrgRoleDeveloper: false, domain.OrgRoleAdmin: true} {
		rec := callBans(bansRouter(api, nil), http.MethodGet, "", "", role)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", role, rec.Code, rec.Body)
		}
		wire := decodeBans(t, rec)
		if wire.Mode != "stored" || wire.CanChange != canChange || wire.Max != domain.MaxActiveDBBans || !wire.PublicEnabled {
			t.Fatalf("%s: %+v", role, wire)
		}
		if len(wire.Bans) != 1 || wire.Bans[0].CIDR != "203.0.113.7/32" || wire.Bans[0].Note != "scanner" || wire.Bans[0].Origin != "admin" || wire.Bans[0].Reason != "manual" {
			t.Fatalf("%s: bans %+v", role, wire.Bans)
		}
	}
}

func TestBansGetOfNoBansIsAnEmptyListNotNull(t *testing.T) {
	rec := callBans(bansRouter(&fakeBansAPI{}, nil), http.MethodGet, "", "", domain.OrgRoleAdmin)
	if !strings.Contains(rec.Body.String(), `"bans":[]`) {
		t.Fatalf("body %s", rec.Body)
	}
}

func TestBansPostParsesBlocksAndAudits(t *testing.T) {
	api := &fakeBansAPI{}
	audit := &recordedAudit{}
	rec := callBans(bansRouter(api, audit), http.MethodPost, "", `{"cidr":" 203.0.113.7 ","hours":24,"note":"scanner"}`, domain.OrgRoleAdmin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if len(api.bans) != 1 || api.bans[0].CIDR != "203.0.113.7/32" || api.bans[0].CreatedBy != "user-1" || api.bans[0].Note != "scanner" ||
		time.Until(api.bans[0].ExpiresAt) < 23*time.Hour || time.Until(api.bans[0].ExpiresAt) > 25*time.Hour {
		t.Fatalf("ban %+v", api.bans)
	}
	if rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("content type %q", rec.Header().Get("Content-Type"))
	}
	if len(audit.entries) != 1 {
		t.Fatalf("audit %+v", audit.entries)
	}
	entry := audit.entries[0]
	if entry.Action != "db_endpoint.ban.add" || entry.ProjectID != "proj-a" || entry.UserID != "user-1" || entry.IPAddress != "198.51.100.23" ||
		!strings.Contains(entry.Details, "203.0.113.7/32") || !strings.Contains(entry.Details, `"outcome":"saved"`) {
		t.Fatalf("entry %+v", entry)
	}
}

func TestBansPostRefusals(t *testing.T) {
	cases := map[string]struct {
		body   string
		addErr error
		status int
	}{
		"bad json":       {body: `{`, status: http.StatusBadRequest},
		"unknown field":  {body: `{"cidr":"203.0.113.7","hours":2,"reason":"x"}`, status: http.StatusBadRequest},
		"not an address": {body: `{"cidr":"nope","hours":2}`, status: http.StatusBadRequest},
		"every address":  {body: `{"cidr":"0.0.0.0/0","hours":2}`, status: http.StatusBadRequest},
		"too wide":       {body: `{"cidr":"10.0.0.0/8","hours":2}`, status: http.StatusBadRequest},
		"no duration":    {body: `{"cidr":"203.0.113.7"}`, status: http.StatusBadRequest},
		"too long":       {body: `{"cidr":"203.0.113.7","hours":9999}`, status: http.StatusBadRequest},
		"list is full":   {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: domain.ErrDBBanLimit, status: http.StatusConflict},
		"single host":    {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: service.ErrDBEndpointUnsupported, status: http.StatusConflict},
		"lease held":     {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: service.ErrProjectOperationRunning, status: http.StatusConflict},
		"wrong datapath": {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: service.ErrDBBanDatapath, status: http.StatusConflict},
		"not observed":   {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: service.ErrDBBanNotObserved, status: http.StatusServiceUnavailable},
		"flag off":       {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: service.ErrDBGuardOff, status: http.StatusNotFound},
		"broke":          {body: `{"cidr":"203.0.113.7","hours":2}`, addErr: errors.New("boom secret detail"), status: http.StatusInternalServerError},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) { assertBanRefusal(t, tc.body, tc.addErr, tc.status) })
	}
}

func assertBanRefusal(t *testing.T, body string, addErr error, status int) {
	t.Helper()
	audit := &recordedAudit{}
	rec := callBans(bansRouter(&fakeBansAPI{addErr: addErr}, audit), http.MethodPost, "", body, domain.OrgRoleAdmin)
	if rec.Code != status {
		t.Fatalf("status %d, want %d: %s", rec.Code, status, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret detail") {
		t.Fatalf("internal detail leaked: %s", rec.Body)
	}
	if addErr == nil && len(audit.entries) != 0 {
		t.Fatal("a request refused before the service is not audited")
	}
	if addErr != nil && (len(audit.entries) != 1 || !strings.Contains(audit.entries[0].Details, `"outcome":"refused"`)) {
		t.Fatalf("a refused change is audited with its outcome: %+v", audit.entries)
	}
}

func TestBansDeleteLiftsTheAddressGivenInTheQueryAndAudits(t *testing.T) {
	api := &fakeBansAPI{}
	audit := &recordedAudit{}
	query := "?cidr=" + url.QueryEscape("203.0.113.0/24")
	rec := callBans(bansRouter(api, audit), http.MethodDelete, query, "", domain.OrgRoleAdmin)
	if rec.Code != http.StatusOK || len(api.removed) != 1 || api.removed[0] != "203.0.113.0/24" {
		t.Fatalf("status %d %s, removed %v", rec.Code, rec.Body, api.removed)
	}
	if len(audit.entries) != 1 || audit.entries[0].Action != "db_endpoint.ban.remove" || audit.entries[0].IPAddress != "198.51.100.23" ||
		!strings.Contains(audit.entries[0].Details, "203.0.113.0/24") {
		t.Fatalf("audit %+v", audit.entries)
	}
}

func TestBansDeleteRefusals(t *testing.T) {
	cases := map[string]struct {
		query     string
		removeErr error
		status    int
	}{
		"no address":     {query: "", status: http.StatusBadRequest},
		"not an address": {query: "?cidr=nope", status: http.StatusBadRequest},
		"not blocked":    {query: "?cidr=203.0.113.7", removeErr: service.ErrDBBanNotFound, status: http.StatusNotFound},
		"single host":    {query: "?cidr=203.0.113.7", removeErr: service.ErrDBEndpointUnsupported, status: http.StatusConflict},
		"not observed":   {query: "?cidr=203.0.113.7", removeErr: service.ErrDBBanNotObserved, status: http.StatusServiceUnavailable},
		"flag off":       {query: "?cidr=203.0.113.7", removeErr: service.ErrDBGuardOff, status: http.StatusNotFound},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rec := callBans(bansRouter(&fakeBansAPI{removeErr: tc.removeErr}, &recordedAudit{}), http.MethodDelete, tc.query, "", domain.OrgRoleAdmin)
			if rec.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.status, rec.Body)
			}
		})
	}
}

func TestBansGetErrorsMapLikeTheRest(t *testing.T) {
	for err, status := range map[error]int{service.ErrDBGuardOff: http.StatusNotFound, errors.New("boom"): http.StatusInternalServerError} {
		rec := callBans(bansRouter(&fakeBansAPI{getErr: err}, nil), http.MethodGet, "", "", domain.OrgRoleAdmin)
		if rec.Code != status {
			t.Fatalf("%v: status %d, want %d", err, rec.Code, status)
		}
	}
}

func TestBansAnswer503WhileNoServiceIsWiredAndRefuseABadProjectID(t *testing.T) {
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/db-endpoint/bans", NewDBBansHandler(nil, nil).Routes)
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		rec := callBans(r, method, "?cidr=203.0.113.7", `{"cidr":"203.0.113.7","hours":2}`, domain.OrgRoleAdmin)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s: status %d", method, rec.Code)
		}
	}
	bad := httptest.NewRequest(http.MethodGet, "/api/projects/bad$id/db-endpoint/bans/", nil)
	rec := httptest.NewRecorder()
	bansRouter(&fakeBansAPI{}, nil).ServeHTTP(rec, bad)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad id: status %d", rec.Code)
	}
}

func TestBansSucceedWhenTheAuditCannotBeWritten(t *testing.T) {
	rec := callBans(bansRouter(&fakeBansAPI{}, failingAudit{}), http.MethodPost, "", `{"cidr":"203.0.113.7","hours":2}`, domain.OrgRoleAdmin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestTheEndpointErrorMapKnowsTheDatapathRefusal(t *testing.T) {
	rec := httptest.NewRecorder()
	writeDBEndpointError(rec, service.ErrDBBanDatapath)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status %d", rec.Code)
	}
}

func TestBansPostRefusesABodyOverTheLimit(t *testing.T) {
	api := &fakeBansAPI{}
	body := `{"cidr":"203.0.113.7",` + strings.Repeat(" ", 9*1024) + `"hours":2}`
	rec := callBans(bansRouter(api, nil), http.MethodPost, "", body, domain.OrgRoleAdmin)
	if rec.Code != http.StatusBadRequest || len(api.bans) != 0 {
		t.Fatalf("status %d, bans %+v", rec.Code, api.bans)
	}
}

func TestBansOfASingleHostCannotBeChangedEvenByAnAdministrator(t *testing.T) {
	rec := callBans(bansRouter(&fakeBansAPI{single: true}, nil), http.MethodGet, "", "", domain.OrgRoleAdmin)
	if wire := decodeBans(t, rec); !wire.SingleHost || wire.CanChange {
		t.Fatalf("%+v", wire)
	}
}
