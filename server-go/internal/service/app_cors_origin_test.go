package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// memoryCors is the project's list as the service sees it; the claims between owners are the store's own tests.
type memoryCors struct {
	mu     sync.Mutex
	listed []string
	claims map[string][]string
	addErr error
}

func (m *memoryCors) AddCorsOrigin(_ context.Context, _, origin, owner string) (bool, []string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.addErr != nil {
		return false, nil, m.addErr
	}
	if slices.Contains(m.listed, origin) {
		return false, m.listed, nil
	}
	m.listed = append(m.listed, origin)
	if m.claims == nil {
		m.claims = map[string][]string{}
	}
	m.claims[owner] = append(m.claims[owner], origin)
	return true, m.listed, nil
}

func (m *memoryCors) ReleaseAppCorsOrigins(_ context.Context, _, owner string) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	released := m.claims[owner]
	delete(m.claims, owner)
	m.listed = slices.DeleteFunc(m.listed, func(o string) bool { return slices.Contains(released, o) })
	return released, nil
}

func (m *memoryCors) ListOwners(_ context.Context, prefix string) ([]storage.CorsOwner, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var found []storage.CorsOwner
	for owner := range m.claims {
		if strings.HasPrefix(owner, prefix) {
			found = append(found, storage.CorsOwner{ProjectID: deployTestProject, Owner: owner})
		}
	}
	return found, nil
}

func (m *memoryCors) origins() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.listed)
}

func (m *memoryCors) remove(origin string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.listed = slices.DeleteFunc(m.listed, func(o string) bool { return o == origin })
}

func corsDeployFixture(t *testing.T, app *apphost.App) (*AppDeployService, *memoryCors) {
	t.Helper()
	svc, _, _ := newDeployTestService(t, app)
	cors := &memoryCors{}
	svc.SetCorsOrigins(cors)
	return svc, cors
}

func deployOnce(t *testing.T, svc *AppDeployService) {
	t.Helper()
	if _, err := svc.DeployApp(context.Background(), deployTestProject, deployTestApp, "dev"); err != nil {
		t.Fatalf("deploy: %v", err)
	}
}

func wantOrigins(t *testing.T, cors *memoryCors, want ...string) {
	t.Helper()
	if got := cors.origins(); !slices.Equal(got, want) {
		t.Fatalf("allowed origins = %v, want %v", got, want)
	}
}

func appOrigin(t *testing.T, svc *AppDeployService, app *apphost.App) string {
	t.Helper()
	url, err := svc.publicURL(app)
	if err != nil || url == "" {
		t.Fatalf("public url %q: %v", url, err)
	}
	return url
}

func TestAppOriginIsAllowedWhenTheAppFirstServes(t *testing.T) {
	app := sampleDeployApp()
	svc, cors := corsDeployFixture(t, app)
	deployOnce(t, svc)
	wantOrigins(t, cors, appOrigin(t, svc, app))
}

func TestAQueuedDeployAllowsTheAppOrigin(t *testing.T) {
	app := sampleDeployApp()
	svc, cors := corsDeployFixture(t, app)
	if _, _, err := svc.QueueDeploy(context.Background(), deployTestProject, deployTestApp, "dev"); err != nil {
		t.Fatal(err)
	}
	wantOrigins(t, cors, appOrigin(t, svc, app))
}

func TestARemovedAppOriginStaysRemovedAtTheNextDeploy(t *testing.T) {
	app := sampleDeployApp()
	svc, cors := corsDeployFixture(t, app)
	deployOnce(t, svc)
	cors.remove(appOrigin(t, svc, app))
	deployOnce(t, svc)
	wantOrigins(t, cors)
}

func TestANewAddressIsAllowedAtTheNextDeploy(t *testing.T) {
	changes := map[string]func(*AppDeployService, *apphost.App){
		"app domain moved": func(s *AppDeployService, _ *apphost.App) { s.render.Route.Domain = "moved.example.net" },
		"app renamed":      func(_ *AppDeployService, a *apphost.App) { a.Name = "shopfront" },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			app := sampleDeployApp()
			svc, cors := corsDeployFixture(t, app)
			deployOnce(t, svc)
			old := appOrigin(t, svc, app)
			stored, err := svc.apps.Get(app.ProjectID, app.ID)
			if err != nil {
				t.Fatal(err)
			}
			change(svc, stored)
			if err := svc.apps.Update(stored, stored.Version); err != nil {
				t.Fatal(err)
			}
			deployOnce(t, svc)
			wantOrigins(t, cors, old, appOrigin(t, svc, stored))
		})
	}
}

// A preview's API access is an Admin's choice, made on the preview.
func TestAPreviewDeployAllowsNoOrigin(t *testing.T) {
	app := sampleDeployApp()
	app.PreviewOf = "app_parent"
	svc, cors := corsDeployFixture(t, app)
	deployOnce(t, svc)
	wantOrigins(t, cors)
}

func TestAnInternalServiceAllowsNoOrigin(t *testing.T) {
	app := sampleDeployApp()
	app.Internal, app.Port = true, 0
	svc, cors := corsDeployFixture(t, app)
	deployOnce(t, svc)
	wantOrigins(t, cors)
}

func TestAFullOriginListDoesNotStopTheDeploy(t *testing.T) {
	svc, cors := corsDeployFixture(t, sampleDeployApp())
	cors.addErr = fmt.Errorf("%w: at most %d origins are allowed", domain.ErrInvalidCorsOrigin, domain.MaxCorsOrigins)
	deployOnce(t, svc)
}

// A failed write refuses the deploy before it is recorded, so the next one adds the origin.
func TestAnOriginThatCouldNotBeWrittenIsAddedByTheNextDeploy(t *testing.T) {
	app := sampleDeployApp()
	svc, cors := corsDeployFixture(t, app)
	cors.addErr = errors.New("database down")
	if _, err := svc.DeployApp(context.Background(), deployTestProject, deployTestApp, "dev"); err == nil {
		t.Fatal("the deploy went on without the origin")
	}
	cors.addErr = nil
	deployOnce(t, svc)
	wantOrigins(t, cors, appOrigin(t, svc, app))
}

func TestDeletingAnAppRemovesItsOriginsAndKeepsTheOthers(t *testing.T) {
	app := sampleDeployApp()
	svc, cors := corsDeployFixture(t, app)
	cors.listed = []string{"http://localhost:5173"}
	ctx := context.Background()
	for _, owner := range []string{appDomainOwner(app.ID, "d1"), appDomainOwner("another-app", "d2")} {
		if _, _, err := cors.AddCorsOrigin(ctx, app.ProjectID, "https://"+owner+".example.org", owner); err != nil {
			t.Fatal(err)
		}
	}
	deployOnce(t, svc)
	if err := svc.DeleteApp(ctx, app.ProjectID, app.ID, true); err != nil {
		t.Fatal(err)
	}
	wantOrigins(t, cors, "http://localhost:5173", "https://"+appDomainOwner("another-app", "d2")+".example.org")
}

func corsDomainFixture(t *testing.T) (*domainFixture, *memoryCors, string) {
	t.Helper()
	f := newDomainFixture(t)
	cors := &memoryCors{}
	f.deploys.SetCorsOrigins(cors)
	added := f.add(t, "shop.example.org")
	target, err := f.svc.route.Hostname(f.app.Name, f.app.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	f.dns.targets["shop.example.org"] = target
	return f, cors, added.ID
}

func TestAVerifiedCustomDomainIsAllowedAndReleasedWithTheDomain(t *testing.T) {
	f, cors, id := corsDomainFixture(t)
	ctx := context.Background()
	wantOrigins(t, cors)
	if _, err := f.svc.Verify(ctx, f.app.ProjectID, f.app.ID, id); err != nil {
		t.Fatal(err)
	}
	wantOrigins(t, cors, "https://shop.example.org")
	cors.remove("https://shop.example.org")
	if _, err := f.svc.Verify(ctx, f.app.ProjectID, f.app.ID, id); err != nil {
		t.Fatal(err)
	}
	wantOrigins(t, cors)
	cors.listed, cors.claims = []string{"https://shop.example.org"}, map[string][]string{appDomainOwner(f.app.ID, id): {"https://shop.example.org"}}
	if err := f.svc.Remove(ctx, f.app.ProjectID, f.app.ID, id); err != nil {
		t.Fatal(err)
	}
	wantOrigins(t, cors)
}

// A domain that stopped pointing at the app may be someone else's now.
func TestADetachedCustomDomainLosesItsOrigin(t *testing.T) {
	f, cors, id := corsDomainFixture(t)
	ctx := context.Background()
	if _, err := f.svc.Verify(ctx, f.app.ProjectID, f.app.ID, id); err != nil {
		t.Fatal(err)
	}
	f.dns.targets["shop.example.org"] = "elsewhere.example.org"
	for range apphost.DomainDetachAfter {
		f.now = f.now.Add(apphost.DomainRecheckInterval)
		f.svc.Sweep(ctx)
	}
	if status := f.store.status(id).Status; status != apphost.DomainDetached {
		t.Fatalf("status = %s", status)
	}
	wantOrigins(t, cors)
}
