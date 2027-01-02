package service

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const (
	ownDomain = "shop.example.com"
	oldHost   = "storefront-deploy1.apps.example.com"
	newHost   = "shopfront-deploy1.apps.example.com"
)

type renamedDomain struct {
	*servingFixture
	dom   *AppDomainService
	store *fakeDomainStore
	dns   *fakeCNAMEs
	now   time.Time
	d     *apphost.Domain
}

// newRenamedDomain is a deployed app with a verified own domain pointing at its first address.
func newRenamedDomain(t *testing.T) *renamedDomain {
	t.Helper()
	return newRenamedDomainOver(t, true)
}

func newRenamedDomainOver(t *testing.T, tls bool) *renamedDomain {
	t.Helper()
	f := &renamedDomain{servingFixture: newFixtureBeforeItsFirstDeploy(), store: newFakeDomainStore(), dns: &fakeCNAMEs{targets: map[string]string{}}, now: time.Now().UTC()}
	f.setStatus(apphost.StatusRunning)
	route := testDeployRender.Route
	route.Domain = "apps.example.com"
	if !tls {
		route.Issuer = ""
	}
	f.dom = NewAppDomainService(f.apps, f.store, f.cluster, f.svc.instances, f.dns, f.svc,
		apphost.Route{Domain: "apps.example.com", TLS: tls}, k8s.AppDomainOptions{Issuer: "letsencrypt", Route: route}, nil)
	f.dom.now = func() time.Time { return f.now }
	f.svc.render.Route = route
	f.svc.SetDomainSync(f.dom.SyncApp)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.d = f.own(t, ownDomain, oldHost)
	return f
}

func (f *renamedDomain) own(t *testing.T, host, target string) *apphost.Domain {
	t.Helper()
	view, err := f.dom.Add(context.Background(), f.app.ProjectID, f.app.ID, host)
	if err != nil {
		t.Fatal(err)
	}
	f.dns.point(host, target)
	if _, err := f.dom.Verify(context.Background(), f.app.ProjectID, f.app.ID, view.ID); err != nil {
		t.Fatalf("verify: %v", err)
	}
	return &view.Domain
}

func (f *renamedDomain) days(n int) {
	for range n {
		f.now = f.now.Add(25 * time.Hour)
		f.dom.Sweep(context.Background())
	}
}

// routes lists which Service each route of the own domain leads to, and fails for one that is not there.
func (f *renamedDomain) routes(t *testing.T) []string {
	t.Helper()
	ctx := context.Background()
	list, err := f.cluster.api.NetworkingV1().Ingresses(testDeployNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, ingress := range list.Items {
		if ingress.Spec.Rules[0].Host != ownDomain {
			continue
		}
		backend := ingress.Spec.Rules[0].HTTP.Paths[0].Backend.Service.Name
		if _, err := f.cluster.api.CoreV1().Services(testDeployNamespace).Get(ctx, backend, metav1.GetOptions{}); err != nil {
			t.Errorf("the route of %s leads to %s, which is not there", ownDomain, backend)
		}
		out = append(out, backend)
	}
	return out
}

func (f *renamedDomain) wantServed(t *testing.T, name string) {
	t.Helper()
	got := f.store.status(f.d.ID)
	if !apphost.DomainRoutable(got.Status) || got.ConsecutiveFailures != 0 || strings.Contains(got.FailureReason, "CNAME") {
		t.Errorf("the domain is %s, %d failures, %q", got.Status, got.ConsecutiveFailures, got.FailureReason)
	}
	if routes := f.routes(t); !slices.Equal(routes, []string{k8s.AppServiceName(name)}) {
		t.Errorf("routes %v, want only the one of %s", routes, name)
	}
}

func TestRename_KeepsTheOwnDomain(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.days(4)
	f.wantServed(t, "storefront")
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.days(4)
	f.wantServed(t, appNewName)
}

func TestRename_ThreeTimesAndTheFirstAddressStillCounts(t *testing.T) {
	f := newRenamedDomain(t)
	for _, name := range []string{"second", "third", appNewName} {
		f.rename(name)
		f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	}
	f.days(4)
	f.wantServed(t, appNewName)
}

// Another domain verified, one removed, between the rename and the next deploy: the routes lead to the copies there are.
func TestRename_AVerifyBeforeTheDeployRoutesToTheCopiesThereAre(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	other := f.own(t, "www.example.com", oldHost)
	f.wantServed(t, "storefront")
	if err := f.dom.Remove(context.Background(), f.app.ProjectID, f.app.ID, other.ID); err != nil {
		t.Fatal(err)
	}
	f.wantServed(t, "storefront")
}

func TestRename_TheTargetShownIsWhereTheAppAnswers(t *testing.T) {
	f := newRenamedDomain(t)
	target := func() string {
		views, err := f.dom.List(context.Background(), f.app.ProjectID, f.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		return views[0].CNAMETarget
	}
	f.rename(appNewName)
	if got := target(); got != oldHost {
		t.Errorf("after the rename: %s", got)
	}
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	if got := target(); got != newHost {
		t.Errorf("after the deploy: %s", got)
	}
}

func (f *renamedDomain) wantTakenOff(t *testing.T) {
	t.Helper()
	if got := f.store.status(f.d.ID); got.Status != apphost.DomainDetached {
		t.Errorf("the domain is %s, want it taken off", got.Status)
	}
	if routes := f.routes(t); len(routes) != 0 {
		t.Errorf("still routed: %v", routes)
	}
}

// Honest: a domain that really moved away is still taken off, renamed or not, deployed since or not.
func TestSweep_ADomainThatMovedAwayIsTakenOffAlsoAfterARename(t *testing.T) {
	for name, before := range map[string]func(*renamedDomain){
		"never renamed":        func(*renamedDomain) {},
		"renamed":              func(f *renamedDomain) { f.rename(appNewName) },
		"renamed and deployed": func(f *renamedDomain) { f.rename(appNewName); f.deploy(t, "", nil, apphost.DeployStatusSucceeded) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRenamedDomain(t)
			before(f)
			f.dns.point(ownDomain, "elsewhere.example.net")
			f.days(3)
			f.wantTakenOff(t)
		})
	}
}

// The old name belongs to another app now: its address is not this app's any more.
func TestRename_TheOldNameTakenByANewAppNeverCounts(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.addApp("other", "storefront")
	f.days(3)
	f.wantTakenOff(t)
}

// The other app was renamed too and still answers at the address.
func TestRename_AnAddressARenamedOtherAppAnswersAtNeverCounts(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.addApp("other", "storefront")
	f.deployApp(t, "other")
	f.renameApp("other", "third")
	f.days(3)
	f.wantTakenOff(t)
}

// A cluster that does not say where the app runs is no failure of the domain.
func TestRename_AClusterThatDoesNotAnswerCountsNothing(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.svc.runtime = failsOnName{f.cluster}
	f.days(5)
	if got := f.store.status(f.d.ID); !apphost.DomainRoutable(got.Status) || got.ConsecutiveFailures != 0 {
		t.Errorf("the domain is %s after %d failures", got.Status, got.ConsecutiveFailures)
	}
}

type failsOnName struct{ *fakeCluster }

func (failsOnName) AppWorkloadName(context.Context, string, string, string) (string, error) {
	return "", errors.New("the cluster does not answer")
}

func (f *renamedDomain) addApp(id, name string) {
	other := sampleDeployApp()
	other.ID, other.Name, other.Status = id, name, apphost.StatusRunning
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	f.apps.apps[other.ProjectID+"/"+id] = other
}

func (f *renamedDomain) deployApp(t *testing.T, id string) {
	t.Helper()
	deploy, err := f.svc.DeployApp(context.Background(), f.app.ProjectID, id, "dev-1")
	if err != nil {
		t.Fatal(err)
	}
	waitForDeployStatus(t, f.deploys, deploy.ID, apphost.DeployStatusSucceeded)
}

func (f *renamedDomain) renameApp(id, name string) {
	f.apps.mu.Lock()
	defer f.apps.mu.Unlock()
	renamed := *f.apps.apps[f.app.ProjectID+"/"+id]
	renamed.Name = name
	f.apps.apps[f.app.ProjectID+"/"+id] = &renamed
}

func (f *renamedDomain) wantKept(t *testing.T) {
	t.Helper()
	if got := f.store.status(f.d.ID); !apphost.DomainRoutable(got.Status) || got.ConsecutiveFailures != 0 {
		t.Errorf("the domain is %s, %d failures, %q", got.Status, got.ConsecutiveFailures, got.FailureReason)
	}
}

// The record is moved to the new name at once, which is what the page asked for until now, and the deploy comes later.
func TestRename_ARecordMovedToTheNewNameBeforeTheDeployCounts(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.dns.point(ownDomain, newHost)
	f.days(4)
	f.wantServed(t, "storefront")
	f.store.domains[f.d.ID].Status = apphost.DomainDetached
	if _, err := f.dom.Verify(context.Background(), f.app.ProjectID, f.app.ID, f.d.ID); err != nil {
		t.Errorf("verify: %v", err)
	}
}

func TestRename_TheNewNameDoesNotCountWhileAnotherAppAnswersAtIt(t *testing.T) {
	f := newRenamedDomain(t)
	f.addApp("other", appNewName)
	f.deployApp(t, "other")
	f.renameApp("other", "elsewhere")
	f.rename(appNewName)
	f.dns.point(ownDomain, newHost)
	f.days(3)
	f.wantTakenOff(t)
}

func TestRename_ThereAndBackKeepsTheOwnDomain(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.days(3)
	f.rename("storefront")
	f.days(3)
	f.dns.point(ownDomain, newHost)
	f.days(3)
	f.wantServed(t, appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.days(3)
	f.wantServed(t, "storefront")
}

func TestRename_TwoAppsThatSwapNamesKeepTheDomain(t *testing.T) {
	f := newRenamedDomain(t)
	f.addApp("other", appNewName)
	f.deployApp(t, "other")
	f.renameApp("other", "storefront")
	f.rename(appNewName)
	f.days(3)
	f.wantServed(t, "storefront")
}

func TestRename_WithoutTLSTheEarlierAddressCountsToo(t *testing.T) {
	f := newRenamedDomainOver(t, false)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	if url := f.deploys.deploys[0].Spec.URL; url != "http://"+oldHost {
		t.Fatalf("the first deploy is recorded at %s", url)
	}
	f.days(4)
	f.wantKept(t)
}

func TestSweep_AnotherProjectsAddressNeverCounts(t *testing.T) {
	for _, host := range []string{"storefront-deploy2.apps.example.com", "shopfront-deploy2.apps.example.com", "storefront-deploy1.apps.example.net"} {
		f := newRenamedDomain(t)
		f.rename(appNewName)
		f.dns.point(ownDomain, host)
		f.days(3)
		f.wantTakenOff(t)
	}
}

// A domain taken off by an earlier version: the page says that Verify is enough, and it is.
func TestRename_ADomainTakenOffEarlierComesBackWithOneClick(t *testing.T) {
	const next = ". The domain was disconnected. If its record names an address this app has or had, for example before a rename, click Verify: the record can stay as it is. Otherwise change the record first, then click Verify"
	for name, deployed := range map[string]bool{"renamed only": false, "renamed and deployed": true} {
		t.Run(name, func(t *testing.T) {
			f := newRenamedDomain(t)
			f.rename(appNewName)
			if deployed {
				f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
			}
			stored := `the CNAME of ` + ownDomain + ` points at "` + oldHost + `", not ` + newHost
			f.store.domains[f.d.ID].Status, f.store.domains[f.d.ID].FailureReason = apphost.DomainDetached, stored
			views, err := f.dom.List(context.Background(), f.app.ProjectID, f.app.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got := views[0].FailureReason; got != stored+next {
				t.Errorf("the page reads %q", got)
			}
			if _, err := f.dom.Verify(context.Background(), f.app.ProjectID, f.app.ID, f.d.ID); err != nil {
				t.Errorf("one click is not enough: %v", err)
			}
		})
	}
}

const otherAnswers = "another app of this project was renamed and still answers at " + newHost + "; deploy that app, then verify this domain again"

// newAppOnAnAnsweringName is an app that took the free name of one that was renamed and still runs under it.
func newAppOnAnAnsweringName(t *testing.T) (*renamedDomain, string) {
	t.Helper()
	f := newRenamedDomain(t)
	f.addApp("other", appNewName)
	f.deployApp(t, "other")
	f.renameApp("other", "elsewhere")
	f.addApp("new", appNewName)
	view, err := f.dom.Add(context.Background(), f.app.ProjectID, "new", "www.example.com")
	if err != nil {
		t.Fatal(err)
	}
	f.dns.point("www.example.com", newHost)
	return f, view.ID
}

func TestVerifyDomain_RefusedAtAnAddressARenamedAppStillAnswersAt(t *testing.T) {
	f, id := newAppOnAnAnsweringName(t)
	_, err := f.dom.Verify(context.Background(), f.app.ProjectID, "new", id)
	if !errors.Is(err, ErrDomainNotPointed) || !strings.Contains(err.Error(), otherAnswers) {
		t.Errorf("verify: %v", err)
	}
	if got := f.store.status(id); got.Status != apphost.DomainPending || shownReason(got.FailureReason, got.Status, newHost) != otherAnswers {
		t.Errorf("%s, %q", got.Status, got.FailureReason)
	}
	f.deployApp(t, "other") // as the sentence says
	if _, err := f.dom.Verify(context.Background(), f.app.ProjectID, "new", id); err != nil {
		t.Errorf("after the other app's deploy: %v", err)
	}
}

func TestSweep_NotKeptAtAnAddressARenamedAppStillAnswersAt(t *testing.T) {
	f, id := newAppOnAnAnsweringName(t)
	f.store.domains[id].Status = apphost.DomainActive
	f.days(3)
	if got := f.store.status(id); got.Status != apphost.DomainDetached || got.FailureReason != otherAnswers {
		t.Errorf("%s, %q", got.Status, got.FailureReason)
	}
	f.wantKept(t)
}

// An app that only carries the name proves nothing: the one that answers keeps its domain.
func TestSweep_ANewAppThatNeverRanTakesNoDomainFromTheOneThatAnswers(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.addApp("new", "storefront")
	f.days(4)
	f.wantServed(t, "storefront")
}

func TestRename_ADatabaseThatDoesNotAnswerCountsNothing(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.svc.deploys = addressesUnread{f.svc.deploys}
	f.days(5)
	f.wantKept(t)
}

type addressesUnread struct{ apphost.DeployStore }

func (addressesUnread) HasDeployedURL(string, string, string) (bool, error) {
	return false, errors.New("the database does not answer")
}

type neverNames struct{ *fakeCluster }

func (neverNames) AppWorkloadName(ctx context.Context, _, _, _ string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// The page waits two seconds at most, and then shows the domains without an address to point at.
func TestListDomains_ARuntimeThatHangsDoesNotHoldThePage(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.store.domains[f.d.ID].Status, f.store.domains[f.d.ID].FailureReason = apphost.DomainDetached, "a text of an old version"
	f.svc.runtime = neverNames{f.cluster}
	began := time.Now()
	f.wantNoAddress(t)
	if took := time.Since(began); took > 3*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestListDomains_ARuntimeThatCannotBeAskedShowsThemWithoutAnAddress(t *testing.T) {
	f := newRenamedDomain(t)
	f.rename(appNewName)
	f.store.domains[f.d.ID].Status, f.store.domains[f.d.ID].FailureReason = apphost.DomainDetached, "a text of an old version"
	f.svc.runtime = failsOnName{f.cluster}
	f.wantNoAddress(t)
}

func (f *renamedDomain) wantNoAddress(t *testing.T) {
	t.Helper()
	views, err := f.dom.List(context.Background(), f.app.ProjectID, f.app.ID)
	if err != nil || len(views) != 1 || views[0].Hostname != ownDomain || views[0].CNAMETarget != "" {
		t.Fatalf("%+v %v", views, err)
	}
	if got := views[0].FailureReason; !strings.Contains(got, "points at the app's own address, then verify it again") {
		t.Errorf("the page reads %q", got)
	}
}
