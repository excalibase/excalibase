package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/routepolicy"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sitebuilds"
	"github.com/go-chi/chi/v5"
)

type failingDisks struct {
	*fakeAppDeployer
	err error
}

func (f failingDisks) ResizeAppDisk(context.Context, string, string, string) (*apphost.App, error) {
	return nil, f.err
}

func (f failingDisks) AppDiskStatus(context.Context, string, string) (*service.AppDiskReport, error) {
	return nil, f.err
}

// everyAppRoute mounts each app handler over dependencies that all fail with err. The git and preview routes
// run over a service with nothing wired, so they answer its own refusal.
func everyAppRoute(err error) chi.Router {
	store := newFakeAppStore()
	store.failWith = err
	deployer := newFakeAppDeployer()
	deployer.deployErr, deployer.lifecycleErr, deployer.listErr, deployer.redeployErr = err, err, err, err
	deployer.getDeployFunc = func(string, string, string) (*apphost.Deploy, error) { return nil, err }
	apps := NewAppHandler(store, newFakeSources("storefront_db"), testAppRoute)
	deploys := NewAppDeployHandler(failingDisks{deployer, err})
	canaries := NewAppCanaryHandler(&fakeCanaries{err: err})
	domains := NewAppDomainHandler(&fakeDomains{err: err})
	templates := NewAppTemplateHandler(&fakeTemplates{err: err})
	network := NewAppNetworkHandler(&fakeAppNetwork{err: err})
	creds := NewRegistryCredentialHandler(&fakeRegistryCredentials{err: err})
	git := NewAppGitHandler(sitebuilds.NewService(nil, nil, nil, nil, nil, sitebuilds.Options{Mode: sitebuilds.ModeOn}))

	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}", func(r chi.Router) {
		r.Route("/apps", func(r chi.Router) {
			r.Get("/", apps.List)
			r.Post("/", apps.Create)
			r.Route("/{appId}", func(r chi.Router) {
				r.Get("/", apps.Get)
				r.Patch("/", apps.Update)
				r.Delete("/", deploys.Delete)
				r.Post("/pause", deploys.Pause)
				r.Post("/resume", deploys.Resume)
				r.Post("/disk", deploys.ResizeDisk)
				r.Get("/disk", deploys.DiskStatus)
				r.Post("/deploy", deploys.Deploy)
				r.Get("/deploys", deploys.ListDeploys)
				r.Get("/deploys/{deployId}", deploys.GetDeploy)
				r.Post("/deploys/{deployId}/redeploy", deploys.Redeploy)
				r.Post("/switch-back", NewAppSwitchBackHandler(&fakeSwitcher{err: err}).SwitchBack)
				r.Post("/deploys/{deployId}/promote", canaries.Promote)
				r.Post("/deploys/{deployId}/abort", canaries.Abort)
				r.Put("/secrets/{name}", NewAppSecretHandler(store, newFakeVault()).Set)
				r.Get("/logs", NewAppLogHandler(&fakeAppLogs{err: err}).Logs)
				r.Get("/certificate", domains.HostCertificate)
				r.Route("/domains", domains.Routes)
				git.Routes(r, func(next http.Handler) http.Handler { return next })
				git.PreviewRoutes(r, func(next http.Handler) http.Handler { return next }, func(next http.Handler) http.Handler { return next })
			})
		})
		r.Get("/app-network/", network.Get)
		r.Put("/app-network/", network.Put)
		r.Route("/app-templates", templates.Routes)
		r.Get("/registry-credentials/", creds.List)
		r.Put("/registry-credentials/{registry}", creds.Set)
		r.Delete("/registry-credentials/{registry}", creds.Remove)
	})
	return r
}

const appRoutesPrefix = "/api/projects/{projectId}/"

// appRouteBodies holds a request body for every app route of the policy table that reaches its handler's
// dependency. A new app route is missing here and fails the walk until it is mounted above and listed.
var appRouteBodies = map[string]string{
	"GET apps/": "", "POST apps/": `{"name":"web","image":"nginx:1","port":80,"replicas":1,"tier":"small","env":[]}`,
	"GET apps/{appId}/": "", "PATCH apps/{appId}/": `{"replicas":2}`, "DELETE apps/{appId}/": "",
	"POST apps/{appId}/pause": "", "POST apps/{appId}/resume": "",
	"POST apps/{appId}/disk": `{"size":"2Gi"}`, "GET apps/{appId}/disk": "",
	"POST apps/{appId}/deploy": "", "GET apps/{appId}/logs": "",
	"GET apps/{appId}/deploys": "", "GET apps/{appId}/deploys/{deployId}": "",
	"POST apps/{appId}/deploys/{deployId}/redeploy": "", "POST apps/{appId}/switch-back": `{"deployId":"dep-1"}`,
	"POST apps/{appId}/deploys/{deployId}/promote": "", "POST apps/{appId}/deploys/{deployId}/abort": "",
	"PUT apps/{appId}/secrets/{name}": `{"value":"v"}`,
	"GET app-network/":                "", "PUT app-network/": `{"enabled":true}`,
	"GET app-templates/": "", "GET app-templates/{templateId}": "", "POST app-templates/{templateId}/deploy": `{}`,
	"GET registry-credentials/": "", "PUT registry-credentials/{registry}": `{"username":"u","password":"p"}`,
	"DELETE registry-credentials/{registry}": "",
	"GET apps/{appId}/certificate":           "", "GET apps/{appId}/domains/": "",
	"POST apps/{appId}/domains/": `{"hostname":"www.example.com"}`, "POST apps/{appId}/domains/{domainId}/verify": "",
	"DELETE apps/{appId}/domains/{domainId}": "",
	"GET apps/{appId}/git":                   "", "PUT apps/{appId}/git": `{}`, "DELETE apps/{appId}/git": "",
	"POST apps/{appId}/git/sign-in": `{}`, "GET apps/{appId}/git/repositories": "",
	"GET apps/{appId}/builds": "", "POST apps/{appId}/builds": `{}`, "GET apps/{appId}/builds/{buildId}": "",
	"GET apps/{appId}/previews": "", "PUT apps/{appId}/previews/mode": `{}`, "PUT apps/{appId}/previews/access": `{}`,
	"PUT apps/{appId}/previews/database": `{}`, "PUT apps/{appId}/previews/variables": `{}`,
	"DELETE apps/{appId}/previews/{previewId}": "",
}

func isAppRoute(pattern string) bool {
	rest, ok := strings.CutPrefix(pattern, appRoutesPrefix)
	return ok && (strings.HasPrefix(rest, "app") || strings.HasPrefix(rest, "registry-credentials"))
}

func callAppRoute(router http.Handler, method, pattern, body string) *httptest.ResponseRecorder {
	path := strings.NewReplacer("{projectId}", deployHandlerProject, "{appId}", "app-1", "{deployId}", "dep-1",
		"{name}", "TOKEN", "{templateId}", "t1", "{registry}", "ghcr.io", "{domainId}", "d1",
		"{buildId}", "b1", "{previewId}", "v1").Replace(pattern)
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("If-Match", "1")
	req = req.WithContext(auth.SetUser(req.Context(), &domain.User{ID: "dev-1", Active: true}))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// walkFailures calls one route with each kind of failure behind it.
func walkFailures(t *testing.T, method, pattern, key, body string) {
	t.Helper()
	for name, err := range map[string]error{
		"one unknown error":           errors.New(appInnerText),
		"a refusal joined to another": errors.Join(apphost.ErrAppBusy, errors.New(appInnerText)),
	} {
		// The routes of the app record get a store's refusal bare; only their unknown errors are walked.
		if name != "one unknown error" && !slices.Contains(joinedRoutes, key) {
			continue
		}
		rec := callAppRoute(everyAppRoute(err), method, pattern, body)
		if rec.Code < 400 || rec.Code == http.StatusMethodNotAllowed || strings.HasPrefix(rec.Body.String(), "404 page") {
			t.Errorf("%s, %s: not reached: %d %s", key, name, rec.Code, rec.Body)
		}
		assertNoInnerNames(t, key+", "+name, rec)
	}
}

func TestNoAppRouteAnswersWithInnerNames(t *testing.T) {
	walked := map[string]bool{}
	for _, row := range routepolicy.Table() {
		if !isAppRoute(row.Pattern) {
			continue
		}
		for _, method := range row.Methods {
			key := method + " " + strings.TrimPrefix(row.Pattern, appRoutesPrefix)
			body, listed := appRouteBodies[key]
			if !listed {
				t.Errorf("app route %q is not walked: mount it in everyAppRoute and give it a body", key)
				continue
			}
			walked[key] = true
			walkFailures(t, method, row.Pattern, key, body)
		}
	}
	for key := range appRouteBodies {
		if !walked[key] {
			t.Errorf("%q is listed and is no app route of the policy table", key)
		}
	}
}

// joinedRoutes are the routes whose service joins two failures into one error.
var joinedRoutes = []string{
	"DELETE apps/{appId}/", "POST apps/{appId}/pause", "POST apps/{appId}/resume", "POST apps/{appId}/disk",
	"GET apps/{appId}/disk", "POST apps/{appId}/deploy", "POST apps/{appId}/deploys/{deployId}/redeploy",
	"POST apps/{appId}/switch-back", "POST apps/{appId}/deploys/{deployId}/promote",
	"POST apps/{appId}/deploys/{deployId}/abort",
}
