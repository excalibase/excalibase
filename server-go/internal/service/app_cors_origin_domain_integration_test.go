//go:build integration

package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// releaseFailsOnce is the platform's list with one release that does not reach the database.
type releaseFailsOnce struct {
	CorsOrigins
	failed bool
}

func (r *releaseFailsOnce) ReleaseAppCorsOrigins(ctx context.Context, projectID, owner string) ([]string, error) {
	if !r.failed {
		r.failed = true
		return nil, errors.New("database down")
	}
	return r.CorsOrigins.ReleaseAppCorsOrigins(ctx, projectID, owner)
}

const shopHost, shopOrigin = "shop.example.org", "https://shop.example.org"

// domainLife is a custom domain on the platform's own stores, with its CNAME already pointing at the app.
type domainLife struct {
	appOriginLife
	domains *AppDomainService
	store   *apphost.PostgresDomainStore
	kube    *k8s.MockClient
	dns     *fakeCNAMEs
}

func newDomainLife(t *testing.T) domainLife {
	t.Helper()
	life := newAppOriginLife(t)
	store := apphost.NewPostgresDomainStore(life.platform.DB())
	kube, dns := k8s.NewMockClient(), &fakeCNAMEs{targets: map[string]string{}}
	domains := NewAppDomainService(life.apps, store, kube, life.svc.instances, dns, life.svc,
		apphost.Route{Domain: "apps.example.com", TLS: true}, k8s.AppDomainOptions{Issuer: "letsencrypt"}, nil)
	return domainLife{appOriginLife: life, domains: domains, store: store, kube: kube, dns: dns}
}

// add claims shopHost for a new app and points its CNAME there.
func (l domainLife) add(appID, name string) (*apphost.App, string) {
	l.t.Helper()
	app := l.create(appID, name)
	view, err := l.domains.Add(context.Background(), deployTestProject, app.ID, shopHost)
	if err != nil {
		l.t.Fatal(err)
	}
	l.dns.targets[shopHost] = view.CNAMETarget
	return app, view.ID
}

func (l domainLife) verify(app *apphost.App, id string) error {
	_, err := l.domains.Verify(context.Background(), deployTestProject, app.ID, id)
	return err
}

func (l domainLife) status(app *apphost.App, id string) string {
	l.t.Helper()
	got, err := l.store.Get(deployTestProject, app.ID, id)
	if err != nil || got == nil {
		l.t.Fatalf("read domain: %v", err)
	}
	return got.Status
}

// sweepDaily moves the CNAME elsewhere and sweeps with the clock two days later each time, so every sweep checks.
func (l domainLife) sweepDaily(days int) {
	l.dns.targets[shopHost] = "elsewhere.example.org"
	at := l.domains.now()
	for day := 1; day <= days; day++ {
		now := at.Add(apphost.DomainRecheckInterval * time.Duration(2*day))
		l.domains.now = func() time.Time { return now }
		l.domains.Sweep(context.Background())
	}
}

func TestADetachThatCouldNotReleaseTheOriginIsTriedAgain(t *testing.T) {
	life := newDomainLife(t)
	app, id := life.add("app_first", "web")
	if err := life.verify(app, id); err != nil {
		t.Fatal(err)
	}
	life.svc.SetCorsOrigins(&releaseFailsOnce{CorsOrigins: life.platform})
	life.sweepDaily(apphost.DomainDetachAfter + 1)
	if status := life.status(app, id); status != apphost.DomainDetached {
		t.Fatalf("status = %s", status)
	}
	life.want("detached after one failed release")
}

func TestADomainWhoseRouteWasNotWrittenHoldsNoOrigin(t *testing.T) {
	life := newDomainLife(t)
	app, id := life.add("app_first", "web")
	life.kube.DomainSyncErr = errors.New("cluster down")
	if err := life.verify(app, id); err == nil {
		t.Fatal("want the error")
	}
	if status := life.status(app, id); status != apphost.DomainPending {
		t.Fatalf("status = %s", status)
	}
	life.want("route not written")

	life.kube.DomainSyncErr = nil
	if err := life.verify(app, id); err != nil {
		t.Fatal(err)
	}
	life.want("verified again", shopOrigin)
}

// The sweep visits only routable domains, so one that keeps its origin must stay routable.
func TestADomainThatCannotReleaseItsOriginStaysWhereTheSweepSeesIt(t *testing.T) {
	life := newDomainLife(t)
	app, id := life.add("app_first", "web")
	life.svc.SetCorsOrigins(&releaseFailsOnce{CorsOrigins: life.platform})
	life.kube.DomainSyncErr = errors.New("cluster down")
	if err := life.verify(app, id); err == nil {
		t.Fatal("want the error")
	}
	life.kube.DomainSyncErr = nil
	life.sweepDaily(apphost.DomainDetachAfter)
	life.want("CNAME moved away")
}

func TestAHostnameAnotherAppHoldsAddsNoOrigin(t *testing.T) {
	life := newDomainLife(t)
	ctx := context.Background()
	holder, held := life.add("app_first", "web")
	other, claim := life.add("app_second", "shop")
	view, err := life.domains.view(holder, &apphost.Domain{Hostname: shopHost})
	if err != nil {
		t.Fatal(err)
	}
	life.dns.targets[shopHost] = view.CNAMETarget
	if err := life.verify(holder, held); err != nil {
		t.Fatal(err)
	}
	if _, _, err := life.platform.RemoveCorsOrigin(ctx, deployTestProject, shopOrigin); err != nil {
		t.Fatal(err)
	}
	view, err = life.domains.view(other, &apphost.Domain{Hostname: shopHost})
	if err != nil {
		t.Fatal(err)
	}
	life.dns.targets[shopHost] = view.CNAMETarget
	if err := life.verify(other, claim); !errors.Is(err, apphost.ErrDomainClaimed) {
		t.Fatalf("verify = %v", err)
	}
	life.want("claim refused")
}
