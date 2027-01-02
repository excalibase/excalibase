//go:build integration

package service_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/adminconsole"
	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	pgstore "github.com/excalibase/provisioning-poc/internal/storage/postgres"
)

const orgPath, orgWhy = "/orgs/" + service.DeleteOrgID + "?cascade=true", `{"reason":"abuse confirmed by logs"}`

// ask sends one request and answers with its status and body.
func ask(r http.Handler, method, path, body string, async bool) string {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if async {
		req.Header.Set("Prefer", "respond-async")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	var compact map[string]any
	if json.Unmarshal(rec.Body.Bytes(), &compact) != nil {
		return rec.Result().Status + " " + rec.Body.String()
	}
	text, _ := json.Marshal(compact)
	return rec.Result().Status + " " + string(text)
}

type noApps struct{}

func (noApps) StopApp(context.Context, string, string) (*apphost.App, error) { return nil, nil }
func (noApps) ResumeApp(context.Context, string, string, string) (*apphost.App, error) {
	return nil, nil
}

// suspender is the real suspension on the real database, with a hook before and after the closure mail.
type suspender struct {
	*adminconsole.SuspensionService
	before, after func()
	mailFails     error
}

func (s suspender) NotifyOrgClosed(ctx context.Context, user, org string) error {
	if s.before != nil {
		s.before()
	}
	err := s.SuspensionService.NotifyOrgClosed(ctx, user, org)
	if s.after != nil {
		s.after()
	}
	if s.mailFails != nil {
		return s.mailFails
	}
	return err
}

func admin(svc *service.ProvisioningService, pg *pgstore.Store, s suspender) *handler.AdminHandler {
	h := handler.NewAdminHandler(svc, pg, pg, pg, nil, "", nil)
	if s.SuspensionService == nil {
		s.SuspensionService = adminconsole.NewSuspensionService(pgstore.NewAdminConsole(pg.DB()), noApps{}, pg)
	}
	h.SetOwnerSuspender(s)
	h.SetOrgDeleteOrders(pgstore.NewAdminConsole(pg.DB()).OrgDeletesOrdered, pg.LeaderLock)
	return h
}

func routes(h *handler.AdminHandler) http.Handler {
	r := chi.NewRouter()
	r.Delete("/orgs/{orgId}", h.RevokeOrg)
	return r
}

// staff is the staff route of one server; ended hears when a run that was answered 202 is over.
func staff(svc *service.ProvisioningService, pg *pgstore.Store, s suspender, ended chan<- struct{}) http.Handler {
	h := admin(svc, pg, s)
	if ended != nil {
		h.SetDetachedRunner(func(f func()) { go func() { f(); ended <- struct{}{} }() })
	}
	return routes(h)
}

// secondPass makes the second server's pass the one of the world.
func secondPass(w *service.DeleteWorld) {
	w.OrgDeletes = admin(w.Second, w.SecondPG, suspender{}).FinishOrgDeletes
}

func orgRows(w *service.DeleteWorld, id string) int {
	return w.Count(`SELECT count(*) FROM orgs WHERE id = '` + id + `'`)
}

// gone says whether the organisation and its three projects are no more.
func gone(w *service.DeleteWorld, ids []string) bool {
	return w.State(ids) == "GONE GONE GONE" && orgRows(w, service.DeleteOrgID) == 0
}

// untouched fails unless the passes leave the organisation and its three projects as they are.
func untouched(t *testing.T, w *service.DeleteWorld, ids []string) {
	t.Helper()
	w.Pass()
	if got := w.State(ids); got != "ACTIVE ACTIVE ACTIVE" || orgRows(w, service.DeleteOrgID) != 1 {
		t.Errorf("deleted: projects %s, organisation rows %d", got, orgRows(w, service.DeleteOrgID))
	}
}

// cutBetween is a delete whose server stopped with the order written and no project begun.
func cutBetween(t *testing.T) (*service.DeleteWorld, []string) {
	t.Helper()
	w, ids := service.NewDeleteWorld(t, 3)
	w.CutAt = 0
	ended := make(chan struct{}, 1)
	ask(staff(w.First, w.FirstPG, suspender{}, ended), "DELETE", orgPath, orgWhy, true)
	<-ended
	if !w.Dead() {
		t.Fatal("was not cut")
	}
	secondPass(w)
	return w, ids
}
