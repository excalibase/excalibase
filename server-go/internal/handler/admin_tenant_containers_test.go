package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/go-chi/chi/v5"
)

// EXC-683: the admin lists tenant containers that still hold NET_RAW and asks for one to be recreated.

type fakeCaps struct {
	held      []provisioner.NetRawContainer
	listErr   error
	recreate  error
	recreated []string
}

func (f *fakeCaps) ContainersWithNetRaw(context.Context) ([]provisioner.NetRawContainer, error) {
	return f.held, f.listErr
}

func (f *fakeCaps) RecreateWithoutNetRaw(_ context.Context, name string) error {
	f.recreated = append(f.recreated, name)
	return f.recreate
}

func capsRouter(role, scopes string, caps TenantCapabilities) http.Handler {
	h := NewAdminTenantContainersHandler(caps)
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := auth.SetUser(req.Context(), &domain.User{ID: "boss", Role: role, Active: true})
			ctx = auth.SetToken(ctx, &domain.AccessToken{Scopes: scopes})
			next.ServeHTTP(w, req.WithContext(ctx))
		})
	})
	r.Route("/api/admin/tenant-containers", func(r chi.Router) { h.Routes(r) })
	return r
}

func capsCall(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

const (
	capsList     = "/api/admin/tenant-containers/net-raw"
	capsRecreate = "/api/admin/tenant-containers/net-raw/recreate"
	capsDB       = "excalibase-proj1-postgres"
)

func TestAdminTenantContainers_OnlyAPlatformAdminsSession(t *testing.T) {
	for _, role := range []string{"platform_operator", "platform_viewer", "user"} {
		caps := &fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB, Running: true}}}
		router := capsRouter(role, auth.ScopeSession, caps)
		if w := capsCall(router, http.MethodGet, capsList, ""); w.Code != http.StatusForbidden {
			t.Errorf("list as %s = %d", role, w.Code)
		}
		if w := capsCall(router, http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`); w.Code != http.StatusForbidden || len(caps.recreated) != 0 {
			t.Errorf("recreate as %s = %d, recreated %v", role, w.Code, caps.recreated)
		}
	}
	caps := &fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB}}}
	token := capsRouter("platform_admin", auth.ScopeRead, caps)
	if w := capsCall(token, http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`); w.Code != http.StatusForbidden || len(caps.recreated) != 0 {
		t.Errorf("recreate with an access token = %d, recreated %v", w.Code, caps.recreated)
	}
}

func TestAdminTenantContainers_ListNamesTheDatabases(t *testing.T) {
	caps := &fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB, Running: true}, {Name: "excalibase-proj2-postgres"}}}
	w := capsCall(capsRouter("platform_admin", auth.ScopeSession, caps), http.MethodGet, capsList, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"count":2`) || !strings.Contains(w.Body.String(), `"name":"`+capsDB+`"`) || !strings.Contains(w.Body.String(), `"running":true`) {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	none := capsCall(capsRouter("platform_admin", auth.ScopeSession, &fakeCaps{}), http.MethodGet, capsList, "")
	if !strings.Contains(none.Body.String(), `"containers":[]`) {
		t.Fatalf("an empty list is []: %s", none.Body.String())
	}
}

func TestAdminTenantContainers_RecreateOnlyWhatIsListed(t *testing.T) {
	caps := &fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB}}}
	router := capsRouter("platform_admin", auth.ScopeSession, caps)
	if w := capsCall(router, http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`); w.Code != http.StatusOK || len(caps.recreated) != 1 || caps.recreated[0] != capsDB {
		t.Fatalf("%d %s recreated %v", w.Code, "", caps.recreated)
	}
	for name, body := range map[string]string{
		"a container that does not hold it": `{"name":"excalibase-proj9-postgres"}`,
		"a platform container":              `{"name":"excalibase-provisioning"}`,
	} {
		before := len(caps.recreated)
		if w := capsCall(router, http.MethodPost, capsRecreate, body); w.Code != http.StatusNotFound && w.Code != http.StatusBadRequest || len(caps.recreated) != before {
			t.Errorf("%s: %d, recreated %v", name, w.Code, caps.recreated)
		}
	}
	for name, body := range map[string]string{
		"no name": `{}`, "a path": `{"name":"../x"}`, "not json": `x`, "an extra field": `{"name":"` + capsDB + `","all":true}`, "a space": `{"name":"excalibase-a b"}`,
	} {
		before := len(caps.recreated)
		if w := capsCall(router, http.MethodPost, capsRecreate, body); w.Code != http.StatusBadRequest || len(caps.recreated) != before {
			t.Errorf("%s: %d, recreated %v", name, w.Code, caps.recreated)
		}
	}
}

func TestAdminTenantContainers_AFailedRecreateSaysSo(t *testing.T) {
	caps := &fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB}}, recreate: errors.New("recreate failed and was undone, the containers are as they were: x")}
	w := capsCall(capsRouter("platform_admin", auth.ScopeSession, caps), http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "undone") {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	broken := &fakeCaps{listErr: errors.New("engine down")}
	if w := capsCall(capsRouter("platform_admin", auth.ScopeSession, broken), http.MethodGet, capsList, ""); w.Code == http.StatusOK {
		t.Fatalf("a failed read answered %d", w.Code)
	}
}

type blockingCaps struct {
	fakeCaps
	entered chan struct{}
	release chan struct{}
}

func (b *blockingCaps) RecreateWithoutNetRaw(ctx context.Context, name string) error {
	close(b.entered)
	<-b.release
	return b.fakeCaps.RecreateWithoutNetRaw(ctx, name)
}

func TestAdminTenantContainers_ASecondRecreateIsToldToWait(t *testing.T) {
	caps := &blockingCaps{fakeCaps: fakeCaps{held: []provisioner.NetRawContainer{{Name: capsDB}}}, entered: make(chan struct{}), release: make(chan struct{})}
	router := capsRouter("platform_admin", auth.ScopeSession, caps)
	done := make(chan int)
	go func() { done <- capsCall(router, http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`).Code }()
	<-caps.entered
	if w := capsCall(router, http.MethodPost, capsRecreate, `{"name":"`+capsDB+`"}`); w.Code != http.StatusConflict {
		t.Errorf("a recreate while another runs = %d, want 409", w.Code)
	}
	close(caps.release)
	if code := <-done; code != http.StatusOK {
		t.Errorf("the first recreate = %d", code)
	}
}
