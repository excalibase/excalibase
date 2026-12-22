//go:build integration

package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/apptemplate"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil"
	pgtest "github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
	"github.com/go-chi/chi/v5"
)

// EXC-1063: the New app form and a template are the two ways a person makes an app. Both read the plan's
// app count from the same row and are held to it by the same locked count.

const pathsProject = "proj-apppaths"

type pathsDeployer struct{}

func (pathsDeployer) QueueDeploy(_ context.Context, projectID, appID, _ string) (*apphost.Deploy, func(), error) {
	return &apphost.Deploy{ID: "dep-" + appID, AppID: appID, ProjectID: projectID, Status: apphost.DeployStatusPending}, func() {}, nil
}
func (pathsDeployer) DeleteApp(context.Context, string, string, bool) error { return nil }
func (pathsDeployer) AdmitNewApps(context.Context, string, []int) error     { return nil }

type pathsNetwork struct{}

func (pathsNetwork) Describe(context.Context, string) (service.AppNetworkView, error) {
	return service.AppNetworkView{ProjectID: pathsProject, PrivateNetwork: true, Applied: true}, nil
}
func (pathsNetwork) Set(context.Context, string, bool) (service.AppNetworkView, error) {
	return service.AppNetworkView{PrivateNetwork: true, Applied: true}, nil
}

type pathsVault struct{}

func (pathsVault) Put(string, map[string]string) error { return nil }
func (pathsVault) DeletePrefix(string) (int, error)    { return 0, nil }

type appPaths struct {
	store     *postgres.Store
	apps      *apphost.PostgresAppStore
	router    chi.Router
	templates *service.AppTemplateService
}

func newAppPaths(t *testing.T) *appPaths {
	t.Helper()
	store := pgtest.New(t)
	ctx := context.Background()
	const org, owner = "org-apppaths", "owner-apppaths"
	user := &domain.User{ID: owner, Username: testutil.FixtureToken("apppaths"), Email: "apppaths@test.com",
		PasswordHash: testutil.FixturePasswordHash(), Role: "user", Active: true}
	if err := store.CreateUser(ctx, user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := store.CreateOrg(ctx, &domain.Org{ID: org, Name: org, Slug: org, Tier: domain.Free, OwnerID: owner}); err != nil {
		t.Fatalf("CreateOrg: %v", err)
	}
	if err := store.Create(&domain.DatabaseInstance{ProjectID: pathsProject, OrgID: org, DBType: domain.PostgreSQL, Tier: domain.Free,
		Namespace: org + "-" + pathsProject, DatabaseName: "app", DeploymentMode: domain.ModeK8s, Status: "ACTIVE"}); err != nil {
		t.Fatalf("Create project: %v", err)
	}
	prov := service.NewProvisioningService(store, provisioner.NewFactory(), nil)
	prov.SetTierStore(store)
	plans := service.NewOrgPlanTiers(store, store)
	limits := service.NewAppLimits(plans, prov)
	apps := apphost.NewPostgresAppStore(store.DB())
	h := NewAppHandler(apps, newFakeSources(), testAppRoute)
	h.SetAppLimits(limits)
	r := chi.NewRouter()
	r.Route("/api/projects/{projectId}/apps", func(r chi.Router) { h.Routes(r) })
	catalog, err := apptemplate.Builtins()
	if err != nil {
		t.Fatal(err)
	}
	templates := service.NewAppTemplateService(catalog, service.AppTemplateDeps{
		Apps: apps, Deployer: pathsDeployer{}, Projects: store, Plans: plans, Limits: limits,
		Disks: service.NewAppDiskLimits(plans, prov), Network: pathsNetwork{}, Secrets: pathsVault{},
	})
	return &appPaths{store: store, apps: apps, router: r, templates: templates}
}

func (p *appPaths) form(t *testing.T, name string) (int, string) {
	body := validAppBody()
	body["name"] = name
	delete(body, "env")
	rec := doAppRequest(t, p.router, http.MethodPost, "/api/projects/"+pathsProject+"/apps/", body)
	return rec.Code, rec.Body.String()
}

func (p *appPaths) template(ctx context.Context, id string) error {
	_, err := p.templates.Deploy(ctx, pathsProject, id, "dev",
		service.TemplateDeployOptions{ConfirmPrivateNetwork: true, MayChangePrivateNetwork: true})
	return err
}

func (p *appPaths) held(t *testing.T) int {
	t.Helper()
	apps, err := p.apps.ListOwn(pathsProject)
	if err != nil {
		t.Fatal(err)
	}
	return len(apps)
}

func (p *appPaths) setFreeApps(t *testing.T, maxApps int) {
	t.Helper()
	free, _, err := p.store.GetTierConfig(context.Background(), domain.Free)
	if err != nil {
		t.Fatal(err)
	}
	free.MaxApps = maxApps
	if _, err := p.store.UpsertTierConfig(context.Background(), domain.Free, free, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAppFormAndTemplateReadTheSameLimit(t *testing.T) {
	p := newAppPaths(t)
	ctx := context.Background()
	p.setFreeApps(t, 3)

	view, err := p.templates.Get(ctx, pathsProject, "redis", true)
	if err != nil {
		t.Fatal(err)
	}
	if view.Fit.AppsAllowed != 3 {
		t.Fatalf("the template page reads %d apps, want the row's 3", view.Fit.AppsAllowed)
	}
	for _, name := range []string{"one", "two"} {
		if code, body := p.form(t, name); code != http.StatusCreated {
			t.Fatalf("form %s: %d %s", name, code, body)
		}
	}
	if err := p.template(ctx, "redis"); err != nil {
		t.Fatalf("the template takes the third slot: %v", err)
	}
	if held := p.held(t); held != view.Fit.AppsAllowed {
		t.Fatalf("held %d, want %d", held, view.Fit.AppsAllowed)
	}

	code, body := p.form(t, "four")
	if code != http.StatusConflict || !strings.Contains(body, apphost.AppsCountedNote) {
		t.Fatalf("the form past the limit: %d %s", code, body)
	}
	err = p.template(ctx, "valkey")
	var refused *service.TemplateRefusedError
	if !errors.As(err, &refused) || !strings.Contains(err.Error(), "3 of the 3") || !strings.Contains(err.Error(), apphost.AppsCountedNote) {
		t.Fatalf("the template past the limit: %v", err)
	}
	if held := p.held(t); held != 3 {
		t.Fatalf("held %d after two refusals, want 3", held)
	}
}

func TestAppCreatesInParallelByBothPathsStopAtTheLimit(t *testing.T) {
	p := newAppPaths(t)
	const limit, rounds, writers = 2, 8, 8
	p.setFreeApps(t, limit)
	for round := range rounds {
		var wg sync.WaitGroup
		start := make(chan struct{})
		wg.Add(writers + 1)
		for i := range writers {
			go func() {
				defer wg.Done()
				<-start
				p.form(t, fmt.Sprintf("app-%d-%d", round, i))
			}()
		}
		go func() {
			defer wg.Done()
			<-start
			_ = p.template(context.Background(), "redis")
		}()
		close(start)
		wg.Wait()
		if held := p.held(t); held != limit {
			t.Fatalf("round %d: %d apps, want %d", round, held, limit)
		}
		if _, err := p.store.DB().Exec(`DELETE FROM apps WHERE project_id = $1`, pathsProject); err != nil {
			t.Fatal(err)
		}
	}
}
