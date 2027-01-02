package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/sites"
	"github.com/excalibase/provisioning-poc/internal/testutil/fakestore"
	"github.com/excalibase/provisioning-poc/internal/testutil/sitestest"
	"github.com/go-chi/chi/v5"
)

// While the pass over domains waits for the staff's yes, the customer's own check of a domain works and the domain goes live.
func TestACustomersCheckOfADomainWorksWhileThePassWaits(t *testing.T) {
	synctest.Test(t, customersCheckBesideTheWaitingPass)
}

func customersCheckBesideTheWaitingPass(t *testing.T) {
	older := func(context.Context) (bool, error) { return true, nil }
	no := func(context.Context, string) (bool, error) { return false, nil }
	gate := projectGate{instances: fakestore.NewInstances(), claimer: &service.OpenJobClaimer{Inner: &fakeClaimer{}, Open: no, RefusesDelete: no, Older: older}}
	store, publisher, zone, resolver := sitestest.NewMemoryStore(), &hostWatch{Publisher: sitestest.NewPublisher()}, sitestest.NewZone(), sitestest.NewResolver()
	hostnames := sitestest.NewMemoryHostnames()
	sitesSvc, err := sites.NewService(store, publisher, sitestest.NewOrigins(), sites.Options{
		BaseDomain: "excalibase.app", SpoolDir: t.TempDir(), Hostnames: hostnames, Projects: gate,
		CustomDomains: &sites.CustomDomainOptions{Zone: zone, Target: "cname.excalibase.app", Resolver: resolver},
	})
	if err != nil {
		t.Fatal(err)
	}
	const siteID = "6f1c9a52-7f0e-4c1b-9f0a-0d5a3f6b7c11"
	if err := store.Create(t.Context(), &sites.Site{ID: siteID, ProjectID: "p1", Name: "shop", Hostname: "shop.excalibase.app", LiveDeployID: "d1"}, 5, 0); err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.Route("/api/projects/{projectId}/sites", func(r chi.Router) {
		handler.NewSiteHandler(sitesSvc).Routes(r, func(next http.Handler) http.Handler { return next })
	})
	ask := func(path, body string) sites.CustomHostname {
		t.Helper()
		return domainAnswer(t, router, "/api/projects/p1/sites/"+siteID+"/domains"+path, body)
	}
	checkedLongAgo := func(id string) { t.Helper(); notCheckedYet(t, hostnames, siteID, id) }
	routed := publisher.live.Load

	domain := ask("", `{"hostname":"www.example.com"}`)
	for _, record := range domain.Records {
		if record.Purpose == sites.PurposeVerification {
			resolver.Add(record.Name, record.Value)
		}
	}
	checkedLongAgo(domain.ID)
	ask("/"+domain.ID+"/refresh", "")
	zone.SetState("www.example.com", "active", "active")
	checkedLongAgo(domain.ID)

	var asked atomic.Int32
	startHostnameSweep(t.Context(), sitesSvc, leaderOf(hostnameSweepLockID), func(context.Context) error {
		asked.Add(1)
		return service.ErrPlatformDatabaseOlder
	})
	time.Sleep(3*hostnameSweepInterval + hostnameSweepInterval/2)
	synctest.Wait()
	if asked.Load() != 3 {
		t.Errorf("the pass had its turn %d times, not 3", asked.Load())
	}
	if routed() {
		t.Error("the pass did not wait")
	}
	if got := ask("/"+domain.ID+"/refresh", ""); got.Status != sites.HostnameActive || !routed() {
		t.Errorf("after the customer's check the domain is %s, routed %v", got.Status, routed())
	}
}

// hostWatch says whether www.example.com is live, also while a pass works in the background.
type hostWatch struct {
	*sitestest.Publisher
	live atomic.Bool
}

func (w *hostWatch) PutKV(ctx context.Context, key, value string) error {
	err := w.Publisher.PutKV(ctx, key, value)
	if err == nil && key == "www.example.com" {
		w.live.Store(true)
	}
	return err
}

func domainAnswer(t *testing.T, router http.Handler, path, body string) (answer sites.CustomHostname) {
	t.Helper()
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	if w.Code >= http.StatusMultipleChoices {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// notCheckedYet: a domain is checked at most every 10 seconds, and the test does not wait for that.
func notCheckedYet(t *testing.T, hostnames *sitestest.MemoryHostnames, siteID, id string) {
	t.Helper()
	stored, err := hostnames.GetHostname(t.Context(), "p1", siteID, id)
	if err != nil || stored == nil {
		t.Fatal(stored, err)
	}
	stored.CheckedAt = time.Time{}
	if err := hostnames.UpdateHostname(t.Context(), stored); err != nil {
		t.Fatal(err)
	}
}
