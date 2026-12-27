//go:build integration

package service

import (
	"context"
	"slices"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/storage/postgres"
	"github.com/excalibase/provisioning-poc/internal/testutil/pgstore"
)

// appOriginLife drives the platform's own stores; the cluster is a stand-in.
type appOriginLife struct {
	t        *testing.T
	svc      *AppDeployService
	apps     *apphost.PostgresAppStore
	platform *postgres.Store
}

func newAppOriginLife(t *testing.T) appOriginLife {
	t.Helper()
	platform := pgstore.New(t)
	pool, err := platform.SeedDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(`INSERT INTO database_instances (project_id, org_id, owner_id, status, project_name, namespace, storage_size, no_database, created_at)
		VALUES ($1, 'org-seed', 'u-seed', 'ACTIVE', $1, $2, '1Gi', FALSE, NOW())`, deployTestProject, testDeployNamespace); err != nil {
		t.Fatal(err)
	}
	apps := apphost.NewPostgresAppStore(platform.DB())
	svc, _, _ := newDeployTestService(t, sampleDeployApp())
	svc.apps, svc.deploys = apps, apphost.NewPostgresDeployStore(platform.DB())
	svc.SetCorsOrigins(platform)
	return appOriginLife{t: t, svc: svc, apps: apps, platform: platform}
}

func (l appOriginLife) create(id, name string) *apphost.App {
	l.t.Helper()
	app := sampleDeployApp()
	app.ID, app.Name, app.Env = id, name, nil
	if err := l.apps.Create(app, 5); err != nil {
		l.t.Fatalf("create %s: %v", name, err)
	}
	return app
}

func (l appOriginLife) deploy(id string) {
	l.t.Helper()
	if _, err := l.svc.DeployApp(context.Background(), deployTestProject, id, "dev"); err != nil {
		l.t.Fatalf("deploy %s: %v", id, err)
	}
}

func (l appOriginLife) rename(id, name string) *apphost.App {
	l.t.Helper()
	app, err := l.apps.Get(deployTestProject, id)
	if err != nil {
		l.t.Fatal(err)
	}
	app.Name = name
	if err := l.apps.Update(app, app.Version); err != nil {
		l.t.Fatal(err)
	}
	return app
}

func (l appOriginLife) remove(id string) {
	l.t.Helper()
	if err := l.svc.DeleteApp(context.Background(), deployTestProject, id, true); err != nil {
		l.t.Fatal(err)
	}
}

func (l appOriginLife) want(step string, origins ...string) {
	l.t.Helper()
	got, err := l.platform.GetCorsOrigins(context.Background(), deployTestProject)
	if err != nil || !slices.Equal(got, origins) {
		l.t.Fatalf("%s: origins = %v (%v), want %v", step, got, err, origins)
	}
}

// The whole life of an app's origin: deploy, removal by hand, redeploy, rename, a second app taking the old
// name, and delete.
func TestAppOriginOnTheRealStores(t *testing.T) {
	life := newAppOriginLife(t)
	ctx := context.Background()
	const mine = "http://localhost:5173"
	if _, _, err := life.platform.AddCorsOrigin(ctx, deployTestProject, mine, ""); err != nil {
		t.Fatal(err)
	}

	first := life.create("app_first", "web")
	life.want("created, never served", mine)
	life.deploy(first.ID)
	web := appOrigin(t, life.svc, first)
	life.want("first deploy", mine, web)

	if _, _, err := life.platform.RemoveCorsOrigin(ctx, deployTestProject, web); err != nil {
		t.Fatal(err)
	}
	life.deploy(first.ID)
	life.want("redeploy after removal", mine)

	renamed := life.rename(first.ID, "shop")
	life.deploy(first.ID)
	shop := appOrigin(t, life.svc, renamed)
	life.want("renamed", mine, shop)

	second := life.create("app_second", "web")
	life.deploy(second.ID)
	life.want("old name taken", mine, shop, web)
	life.rename(first.ID, "web-old")
	life.remove(first.ID)
	life.want("first app deleted", mine, web)
	life.remove(second.ID)
	life.want("both deleted", mine)
}
