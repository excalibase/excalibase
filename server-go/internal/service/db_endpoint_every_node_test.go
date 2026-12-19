package service

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

func (h *endpointHarness) everyNodeSpec(t *testing.T) k8s.PublicDBServiceSpec {
	t.Helper()
	spec, ok := h.kube.PublicDBServices[endpointNamespace+"/"+domain.DBEndpointServiceName(domain.NewInfraNames(endpointProject))]
	if !ok {
		t.Fatal("no public Service")
	}
	return spec
}

func openListed(t *testing.T, h *endpointHarness, sources ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.svc.SetAllowedSources(ctx, endpointProject, mustAllowList(t, false, sources...)); err != nil {
		t.Fatalf("SetAllowedSources: %v", err)
	}
	if _, err := h.svc.SetPublic(ctx, endpointProject, true); err != nil {
		t.Fatalf("SetPublic: %v", err)
	}
}

func TestEveryNodeAnswersThePublicPortWithTheListStillOn(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	h.svc.everyNode = true

	openListed(t, h, "198.51.100.0/24")

	spec := h.everyNodeSpec(t)
	if spec.NodePort != spec.Port || spec.NoNodePorts {
		t.Errorf("node port %d (port %d), noNodePorts %v: every node must answer the public port", spec.NodePort, spec.Port, spec.NoNodePorts)
	}
	if !slices.Equal(spec.SourceRanges, []string{"198.51.100.0/24"}) {
		t.Errorf("source ranges = %v", spec.SourceRanges)
	}
}

func TestOneNodeAnswersWithoutTheSetting(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)

	openListed(t, h, "198.51.100.0/24")

	if spec := h.everyNodeSpec(t); spec.NodePort != 0 || !spec.NoNodePorts {
		t.Errorf("node port %d, noNodePorts %v: want the Service as before", spec.NodePort, spec.NoNodePorts)
	}
}

// The IPv6 Service carries the same public port; one node port cannot be two Services'.
func TestTheIPv6ServiceTakesNoNodePort(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.svc.everyNode = true
	spec := k8s.PublicDBServiceSpec{Name: "v6", Port: 30001, IPv6Address: "2001:db8::1", NoNodePorts: true}

	got := h.svc.onEveryNode(spec)

	if got.NodePort != 0 || !got.NoNodePorts {
		t.Errorf("node port %d, noNodePorts %v", got.NodePort, got.NoNodePorts)
	}
}

func TestResyncPutsOpenDatabasesOnEveryNode(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.withAllowList(true)
	openListed(t, h, "198.51.100.0/24")
	h.svc.everyNode = true

	if err := h.svc.ResyncPublicServices(context.Background()); err != nil {
		t.Fatalf("ResyncPublicServices: %v", err)
	}

	if spec := h.everyNodeSpec(t); spec.NodePort != spec.Port {
		t.Errorf("node port %d, want %d", spec.NodePort, spec.Port)
	}
}

func TestResyncOpensNothingThatIsClosed(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	h.svc.everyNode = true

	if err := h.svc.ResyncPublicServices(context.Background()); err != nil {
		t.Fatalf("ResyncPublicServices: %v", err)
	}

	if h.serviceExists(t) {
		t.Fatal("a project that never opened its port got a Service")
	}
}

type finderOnly struct{ DBEndpointProjectFinder }

type failingLister struct{ *stubInstanceLookup }

func (failingLister) FindAll() ([]*domain.DatabaseInstance, error) {
	return nil, errors.New("database down")
}

type resyncBusy struct{ err error }

func (b resyncBusy) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	return nil, false, b.err
}

func TestResyncSaysWhyItCouldNot(t *testing.T) {
	cases := map[string]func(*DBEndpointService){
		"cannot list":   func(s *DBEndpointService) { s.instances = finderOnly{s.instances} },
		"list fails":    func(s *DBEndpointService) { s.instances = failingLister{&stubInstanceLookup{}} },
		"busy":          func(s *DBEndpointService) { s.claimer = resyncBusy{} },
		"claim failing": func(s *DBEndpointService) { s.claimer = resyncBusy{err: errors.New("lock lost")} },
	}
	for name, breakIt := range cases {
		h := newEndpointHarness(t, "ACTIVE")
		breakIt(h.svc)
		if err := h.svc.ResyncPublicServices(context.Background()); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// refusesOnce refuses the first pass, so the loop has to come round again.
type refusesOnce struct {
	calls atomic.Int32
}

func (c *refusesOnce) Claim(context.Context, string, ProjectOperation) (func(), bool, error) {
	return func() {}, c.calls.Add(1) > 1, nil
}

func TestTheResyncRetriesOnTheLeaderUntilOnePassSucceeds(t *testing.T) {
	h := newEndpointHarness(t, "ACTIVE")
	claimer := &refusesOnce{}
	h.svc.claimer = claimer

	stop := h.svc.StartEveryNodeResync(context.Background(), banLeader{leading: true}, 5*time.Millisecond)
	defer stop()

	deadline := time.Now().Add(2 * time.Second)
	for claimer.calls.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := claimer.calls.Load(); got != 2 {
		t.Fatalf("claims = %d, want the refused pass and the one that worked", got)
	}
}

func TestOnlyTheLeaderResyncs(t *testing.T) {
	for name, leader := range map[string]banLeader{"follower": {}, "unknown": {err: errors.New("lock unreachable")}} {
		h := newEndpointHarness(t, "ACTIVE")
		claimer := &refusesOnce{}
		h.svc.claimer = claimer

		stop := h.svc.StartEveryNodeResync(context.Background(), leader, 5*time.Millisecond)
		time.Sleep(30 * time.Millisecond)
		stop()

		if got := claimer.calls.Load(); got != 0 {
			t.Errorf("%s: claims = %d, want none", name, got)
		}
	}
}
