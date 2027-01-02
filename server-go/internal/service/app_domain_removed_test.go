package service

import (
	"context"
	"errors"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// issued gives the domain the key its certificate would have under the app's first name.
func (f *renamedDomain) issued(t *testing.T, name, host string) {
	t.Helper()
	ctx := context.Background()
	route, err := f.cluster.api.NetworkingV1().Ingresses(testDeployNamespace).Get(ctx, k8s.AppDomainObjectName(name, host), metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	key := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: route.Name + "-tls", Namespace: testDeployNamespace, Labels: route.Labels}}
	if _, err := f.cluster.api.CoreV1().Secrets(testDeployNamespace).Create(ctx, key, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

// wantNothingOf is no route, certificate or key left of the domain, under either name of the app.
func (f *renamedDomain) wantNothingOf(t *testing.T, when string) {
	t.Helper()
	ctx := context.Background()
	if routes := f.routes(t); len(routes) != 0 {
		t.Errorf("%s: still routed to %v", when, routes)
	}
	for _, name := range []string{"storefront", appNewName} {
		if _, err := f.cluster.AppDomainCertificate(ctx, testDeployNamespace, name, ownDomain); !apierrors.IsNotFound(err) {
			t.Errorf("%s: the certificate under %s: %v", when, name, err)
		}
		_, err := f.cluster.api.CoreV1().Secrets(testDeployNamespace).Get(ctx, k8s.AppDomainObjectName(name, ownDomain)+"-tls", metav1.GetOptions{})
		if !apierrors.IsNotFound(err) {
			t.Errorf("%s: the key under %s: %v", when, name, err)
		}
	}
}

func (f *renamedDomain) removeDomain() error {
	return f.dom.Remove(context.Background(), f.app.ProjectID, f.app.ID, f.d.ID)
}

// deployHeld starts a deploy and returns what ends it, so that something else can happen while it runs.
func (f *renamedDomain) deployHeld(t *testing.T) func() {
	t.Helper()
	var watch func()
	f.svc.async = func(run func()) { watch = run }
	if _, err := f.svc.DeployApp(context.Background(), f.app.ProjectID, f.app.ID, "dev-1"); err != nil {
		t.Fatal(err)
	}
	f.svc.async = func(run func()) { run() }
	if watch == nil {
		t.Fatal("the deploy is not watched")
	}
	return watch
}

func TestRemoveDomain_NothingOfItIsLeftAfterARenameAndAFailedDeploy(t *testing.T) {
	f := newRenamedDomain(t)
	f.issued(t, "storefront", ownDomain)
	f.rename(appNewName)
	f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
	if err := f.removeDomain(); err != nil {
		t.Fatal(err)
	}
	f.wantNothingOf(t, "removed")
	if err := f.removeDomain(); !errors.Is(err, apphost.ErrDomainNotFound) {
		t.Errorf("removed a second time: %v", err)
	}
	f.days(3)
	f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
	f.wantNothingOf(t, "after another failed deploy")
}

func TestRemoveDomain_NothingOfItIsLeftWhileADeployRunsAfterARename(t *testing.T) {
	f := newRenamedDomain(t)
	f.issued(t, "storefront", ownDomain)
	f.rename(appNewName)
	finish := f.deployHeld(t)
	if err := f.removeDomain(); err != nil {
		t.Fatal(err)
	}
	f.wantNothingOf(t, "removed while the deploy runs")
	finish()
	f.wantNothingOf(t, "once the deploy has ended")
}

// The cluster refuses to delete the route: the removal says so, and the next deploy clears it although it fails.
func TestRemoveDomain_ARouteTheClusterKeptGoesWithTheNextDeploy(t *testing.T) {
	f := newRenamedDomain(t)
	f.issued(t, "storefront", ownDomain)
	f.rename(appNewName)
	f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
	refuses := true
	f.cluster.api.PrependReactor("delete", "ingresses", func(k8stesting.Action) (bool, runtime.Object, error) {
		return refuses, nil, apierrors.NewServiceUnavailable("try again")
	})
	if err := f.removeDomain(); err == nil {
		t.Error("the removal says nothing of the route the cluster kept")
	}
	refuses = false
	f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
	f.wantNothingOf(t, "after the next deploy")
}

// Another domain of the app, and the domain of an app that took the free name, both stay.
func TestRemoveDomain_OtherDomainsStay(t *testing.T) {
	f := newRenamedDomain(t)
	f.own(t, "www.example.com", oldHost)
	f.rename(appNewName)
	f.deploy(t, "", nil, apphost.DeployStatusSucceeded)
	f.addApp("other", "storefront")
	f.deployApp(t, "other")
	view, err := f.dom.Add(context.Background(), f.app.ProjectID, "other", "other.example.com")
	if err != nil {
		t.Fatal(err)
	}
	f.dns.point("other.example.com", oldHost)
	if _, err := f.dom.Verify(context.Background(), f.app.ProjectID, "other", view.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.removeDomain(); err != nil {
		t.Fatal(err)
	}
	f.wantNothingOf(t, "removed")
	for host, name := range map[string]string{"www.example.com": appNewName, "other.example.com": "storefront"} {
		if _, err := f.cluster.api.NetworkingV1().Ingresses(testDeployNamespace).Get(context.Background(), k8s.AppDomainObjectName(name, host), metav1.GetOptions{}); err != nil {
			t.Errorf("the route of %s: %v", host, err)
		}
		if _, err := f.cluster.AppDomainCertificate(context.Background(), testDeployNamespace, name, host); err != nil {
			t.Errorf("the certificate of %s: %v", host, err)
		}
	}
}

// Two people remove the same domain at the same moment: one does it, the other reads that it is gone.
func TestRemoveDomain_TwiceAtTheSameMoment(t *testing.T) {
	f := newRenamedDomain(t)
	f.issued(t, "storefront", ownDomain)
	f.rename(appNewName)
	f.deploy(t, brokenImage, nil, apphost.DeployStatusFailed)
	answers := make([]error, 2)
	var both sync.WaitGroup
	for i := range answers {
		both.Add(1)
		go func() {
			defer both.Done()
			answers[i] = f.removeDomain()
		}()
	}
	both.Wait()
	first, second := answers[0], answers[1]
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, apphost.ErrDomainNotFound) {
		t.Errorf("answers %v", answers)
	}
	f.wantNothingOf(t, "removed twice at once")
}
